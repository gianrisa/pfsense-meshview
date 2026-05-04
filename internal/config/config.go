// Package config loads the meshview daemon configuration from a small
// JSON file. Defaults are sensible for a LAN-side install on pfSense.
package config

import (
	"encoding/json"
	"fmt"
	"os"
)

// TR064Endpoint is one FRITZ control point.
type TR064Endpoint struct {
	// Name is a human-readable label used in logs and (eventually)
	// in the topology view to disambiguate multiple gateways.
	// Optional — falls back to the host portion of BaseURL.
	Name string `json:"name,omitempty"`

	BaseURL  string `json:"base_url"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// SNMPSwitchConf describes one managed switch to poll via SNMP.
type SNMPSwitchConf struct {
	Name      string `json:"name"`
	Host      string `json:"host"`
	Community string `json:"community"`
	VLANs     []int  `json:"vlans,omitempty"` // Cisco per-VLAN community indexing
}

// Config is the on-disk format. Hand-edited or written by the pfSense
// settings page (later phase).
type Config struct {
	Verbose bool `json:"verbose"`

	API struct {
		// Listen is the host:port the REST API binds on. Default 127.0.0.1
		// so the widget (same host, via nginx proxy) can reach it but the
		// API isn't exposed to the LAN.
		Listen string `json:"listen"`
	} `json:"api"`

	Capture struct {
		// Interface is the BPF/socket capture interface, e.g. "igb1".
		// Empty = let the OS pick (Scapy-style).
		Interface string `json:"interface"`
	} `json:"capture"`

	SSDP struct {
		// DedupSecs collapses repeated NOTIFY bursts within this window.
		DedupSecs int `json:"dedup_secs"`

		// Optional regex filters; empty disables.
		IncludeST     string `json:"include_st"`
		ExcludeST     string `json:"exclude_st"`
		IncludeServer string `json:"include_server"`
	} `json:"ssdp"`

	MDNS struct {
		Enabled   bool `json:"enabled"`
		DedupSecs int  `json:"dedup_secs"`
	} `json:"mdns"`

	LLDP struct {
		Enabled   bool   `json:"enabled"`
		Interface string `json:"interface"` // e.g. "igb1"; empty = use Capture.Interface
		DedupSecs int    `json:"dedup_secs"`
	} `json:"lldp"`

	DHCP struct {
		Enabled      bool   `json:"enabled"`
		Path         string `json:"path"`           // empty = autodetect
		IntervalSecs int    `json:"interval_secs"`
	} `json:"dhcp"`

	TR064 struct {
		Enabled      bool   `json:"enabled"`
		IntervalSecs int    `json:"interval_secs"`

		// Legacy singleton fields — still honoured. If both these and
		// `endpoints` are set, the singleton becomes the implicit first
		// endpoint.
		BaseURL  string `json:"base_url,omitempty"`
		Username string `json:"username,omitempty"`
		Password string `json:"password,omitempty"`

		// Additional endpoints. Each is polled independently and feeds
		// the same store, so the topology view shows them as peer
		// gateways with their own subnet trees underneath.
		Endpoints []TR064Endpoint `json:"endpoints,omitempty"`
	} `json:"tr064"`

	SNMP struct {
		Enabled      bool             `json:"enabled"`
		IntervalSecs int              `json:"interval_secs"`
		Switches     []SNMPSwitchConf `json:"switches"`
	} `json:"snmp"`

	Store struct {
		// StaleAfterSecs marks devices stale after this many seconds
		// without a refresh; they're not deleted, just flagged.
		StaleAfterSecs int `json:"stale_after_secs"`

		// MaxDevices caps memory use; oldest evictable when full.
		MaxDevices int `json:"max_devices"`

		// PersistPath enables on-disk snapshots so first_seen and the
		// device set survive daemon restarts. Empty = in-memory only.
		PersistPath string `json:"persist_path"`

		// PersistIntervalSecs — how often to snapshot. Default 60.
		PersistIntervalSecs int `json:"persist_interval_secs"`
	} `json:"store"`
}

// Defaults returns a Config tuned for a typical home/SOHO pfSense LAN.
func Defaults() *Config {
	c := &Config{}
	c.API.Listen = "127.0.0.1:8088"
	c.Capture.Interface = ""
	c.SSDP.DedupSecs = 60
	c.MDNS.Enabled = true
	c.MDNS.DedupSecs = 60
	c.LLDP.Enabled = true
	c.LLDP.DedupSecs = 60
	c.DHCP.Enabled = true
	c.DHCP.IntervalSecs = 30
	c.TR064.Enabled = false // off by default — needs explicit credentials
	c.TR064.IntervalSecs = 60
	c.SNMP.Enabled = false
	c.SNMP.IntervalSecs = 60
	c.Store.StaleAfterSecs = 1800 // 30 min
	c.Store.MaxDevices = 4096
	c.Store.PersistPath = "/var/db/meshview/state.json"
	c.Store.PersistIntervalSecs = 60
	return c
}

// Load reads JSON config from path. Missing file is not an error — caller
// can fall back to Defaults().
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	c := Defaults()
	if err := json.NewDecoder(f).Decode(c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return c, nil
}

// ResolveTR064Endpoints flattens the singleton fields + the endpoints
// list into one slice. Returns the canonical list of FRITZ control
// points to poll. Empty if TR-064 is disabled or nothing's configured.
func (c *Config) ResolveTR064Endpoints() []TR064Endpoint {
	if !c.TR064.Enabled {
		return nil
	}
	var out []TR064Endpoint
	if c.TR064.BaseURL != "" {
		out = append(out, TR064Endpoint{
			Name:     "primary",
			BaseURL:  c.TR064.BaseURL,
			Username: c.TR064.Username,
			Password: c.TR064.Password,
		})
	}
	out = append(out, c.TR064.Endpoints...)
	return out
}
