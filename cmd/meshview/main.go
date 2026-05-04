// Command meshview is the pfsense-meshview collector daemon.
//
// It listens on the LAN for passive discovery traffic (currently SSDP;
// LLDP/mDNS/TR-064 in later phases) and exposes a small REST API that
// the pfSense dashboard widget polls for device data.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/api"
	"github.com/gianrisa/pfsense-meshview/internal/config"
	"github.com/gianrisa/pfsense-meshview/internal/dhcp"
	"github.com/gianrisa/pfsense-meshview/internal/lldp"
	"github.com/gianrisa/pfsense-meshview/internal/mdns"
	"github.com/gianrisa/pfsense-meshview/internal/snmp"
	"github.com/gianrisa/pfsense-meshview/internal/ssdp"
	"github.com/gianrisa/pfsense-meshview/internal/store"
	"github.com/gianrisa/pfsense-meshview/internal/tr064"
)

// Version is set at build time via -ldflags.
var Version = "0.1.0-dev"

func main() {
	var (
		cfgPath = flag.String("config", "/usr/local/etc/meshview/meshview.conf",
			"path to configuration file")
		listen = flag.String("listen", "",
			"override API listen address (e.g. 127.0.0.1:8088)")
		iface = flag.String("iface", "",
			"override capture interface (e.g. igb1)")
		showVersion = flag.Bool("version", false, "print version and exit")
		verbose     = flag.Bool("v", false, "verbose logging")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("meshview %s\n", Version)
		return
	}

	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Printf("meshview %s starting", Version)

	// ----- Configuration -------------------------------------------------
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Printf("config: %v (using defaults)", err)
		cfg = config.Defaults()
	}
	if *listen != "" {
		cfg.API.Listen = *listen
	}
	if *iface != "" {
		cfg.Capture.Interface = *iface
	}
	if *verbose {
		cfg.Verbose = true
	}
	log.Printf("config: API=%s iface=%q dedup=%ds",
		cfg.API.Listen, cfg.Capture.Interface, cfg.SSDP.DedupSecs)

	// ----- State store ---------------------------------------------------
	st := store.New(store.Options{
		StaleAfter:      time.Duration(cfg.Store.StaleAfterSecs) * time.Second,
		MaxDevices:      cfg.Store.MaxDevices,
		PersistPath:     cfg.Store.PersistPath,
		PersistInterval: time.Duration(cfg.Store.PersistIntervalSecs) * time.Second,
	})

	// ----- Lifecycle context --------------------------------------------
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Periodic snapshot writer (no-op if PersistPath is empty).
	go func() { _ = st.Run(ctx) }()

	// ----- SSDP listener -------------------------------------------------
	ssdpL := ssdp.New(ssdp.Options{
		Interface:  cfg.Capture.Interface,
		DedupSecs:  cfg.SSDP.DedupSecs,
		Verbose:    cfg.Verbose,
		IncludeST:  cfg.SSDP.IncludeST,
		ExcludeST:  cfg.SSDP.ExcludeST,
		IncludeSrv: cfg.SSDP.IncludeServer,
	}, st)
	go func() {
		if err := ssdpL.Run(ctx); err != nil && ctx.Err() == nil {
			log.Printf("ssdp: %v", err)
		}
	}()

	// ----- mDNS listener -------------------------------------------------
	if cfg.MDNS.Enabled {
		mdnsL := mdns.New(mdns.Options{
			Interface: cfg.Capture.Interface,
			DedupSecs: cfg.MDNS.DedupSecs,
			Verbose:   cfg.Verbose,
		}, st)
		go func() {
			if err := mdnsL.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("mdns: %v", err)
			}
		}()
	}

	// ----- LLDP listener -------------------------------------------------
	if cfg.LLDP.Enabled {
		iface := cfg.LLDP.Interface
		if iface == "" {
			iface = cfg.Capture.Interface
		}
		lldpL := lldp.New(lldp.Options{
			Interface: iface,
			DedupSecs: cfg.LLDP.DedupSecs,
			Verbose:   cfg.Verbose,
		}, st)
		go func() {
			if err := lldpL.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("lldp: %v", err)
			}
		}()
	}

	// ----- DHCP poller ---------------------------------------------------
	if cfg.DHCP.Enabled {
		interval := time.Duration(cfg.DHCP.IntervalSecs) * time.Second
		dhcpP := dhcp.New(dhcp.Options{
			Path:     cfg.DHCP.Path,
			Interval: interval,
			Verbose:  cfg.Verbose,
		}, st)
		go func() {
			if err := dhcpP.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("dhcp: %v", err)
			}
		}()
	}

	// ----- TR-064 active poller(s) ---------------------------------------
	// One poller goroutine per FRITZ control point. The legacy singleton
	// fields and the new endpoints[] list are flattened together by
	// ResolveTR064Endpoints.
	tr064Endpoints := cfg.ResolveTR064Endpoints()
	if len(tr064Endpoints) == 0 && cfg.TR064.Enabled {
		log.Printf("tr064: enabled but no endpoints configured")
	}
	for _, ep := range tr064Endpoints {
		ep := ep // capture for the closure
		tr := tr064.New(tr064.Options{
			Name:         ep.Name,
			BaseURL:      ep.BaseURL,
			Username:     ep.Username,
			Password:     ep.Password,
			PollInterval: time.Duration(cfg.TR064.IntervalSecs) * time.Second,
			Verbose:      cfg.Verbose,
		}, st)
		go func() {
			if err := tr.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("tr064[%s]: %v", ep.Name, err)
			}
		}()
	}

	// ----- SNMP switch poller -------------------------------------------
	if cfg.SNMP.Enabled && len(cfg.SNMP.Switches) > 0 {
		var switches []snmp.SwitchConfig
		for _, sc := range cfg.SNMP.Switches {
			switches = append(switches, snmp.SwitchConfig{
				Name:      sc.Name,
				Host:      sc.Host,
				Community: sc.Community,
				VLANs:     sc.VLANs,
			})
		}
		sp := snmp.New(snmp.Options{
			Switches:     switches,
			PollInterval: time.Duration(cfg.SNMP.IntervalSecs) * time.Second,
			Verbose:      cfg.Verbose,
		}, st)
		go func() {
			if err := sp.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("snmp: %v", err)
			}
		}()
	}

	// ----- HTTP API ------------------------------------------------------
	srv := &http.Server{
		Addr:         cfg.API.Listen,
		Handler:      api.NewMux(st, Version),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	go func() {
		log.Printf("api: listening on %s", cfg.API.Listen)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("api: %v", err)
		}
	}()

	// ----- Signal handling ----------------------------------------------
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigc
	log.Printf("got signal %s, shutting down", sig)

	cancel()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Printf("api shutdown: %v", err)
	}
	log.Print("bye")
}
