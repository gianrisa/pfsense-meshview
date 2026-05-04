// Package api exposes the meshview REST endpoints consumed by the
// pfSense dashboard widget.
//
// All endpoints return JSON. CORS is intentionally not enabled — the
// widget runs on the same host as the collector, fronted by pfSense's
// nginx, so requests are same-origin.
package api

import (
	"encoding/json"
	"net/http"
	"runtime"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/store"
)

// NewMux wires up the HTTP routes.
func NewMux(st *store.Store, version string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "ok",
			"version":    version,
			"go_version": runtime.Version(),
			"time":       time.Now().UTC(),
			"stats":      st.Stats(),
		})
	})

	mux.HandleFunc("/api/devices", func(w http.ResponseWriter, r *http.Request) {
		all := st.All()
		writeJSON(w, http.StatusOK, map[string]any{
			"count":   len(all),
			"devices": all,
		})
	})

	mux.HandleFunc("/api/devices/", func(w http.ResponseWriter, r *http.Request) {
		ip := r.URL.Path[len("/api/devices/"):]
		if ip == "" {
			http.NotFound(w, r)
			return
		}
		d := st.Get(ip)
		if d == nil {
			http.NotFound(w, r)
			return
		}
		// Detail response includes evidence (the list endpoint hides it
		// for size; here it's the whole point).
		writeJSON(w, http.StatusOK, map[string]any{
			"device":   d,
			"evidence": d.Evidence,
		})
	})

	// Topology endpoint: return a hierarchical view that the widget can
	// render as SVG. Phase 1 is dumb — gateway at root, everything else
	// flat under it. Phase 3 (TR-064) gives us proper parent links.
	mux.HandleFunc("/api/topology", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, buildTopology(st.All()))
	})

	return mux
}

type topoNode struct {
	IP       string      `json:"ip"`
	Label    string      `json:"label"`
	Role     string      `json:"role,omitempty"`
	Vendor   string      `json:"vendor,omitempty"`
	Model    string      `json:"model,omitempty"`
	Firmware string      `json:"firmware,omitempty"`
	Children []*topoNode `json:"children,omitempty"`
}

// buildTopology assembles a single tree. v0.1: gateway → flat list.
// (Phase 3 will respect actual parent/child relationships from TR-064.)
func buildTopology(devices []*store.Device) *topoNode {
	root := &topoNode{IP: "0.0.0.0", Label: "Network"}

	// First pass: find a device flagged as gateway.
	var gw *store.Device
	for _, d := range devices {
		if d.Role == "gateway" {
			gw = d
			break
		}
	}

	addDevice := func(parent *topoNode, d *store.Device) {
		label := d.Hostname
		if label == "" {
			label = d.IP
		}
		parent.Children = append(parent.Children, &topoNode{
			IP:       d.IP,
			Label:    label,
			Role:     d.Role,
			Vendor:   d.Vendor,
			Model:    d.Model,
			Firmware: d.Firmware,
		})
	}

	if gw != nil {
		gwNode := &topoNode{
			IP:       gw.IP,
			Label:    gw.Hostname,
			Role:     gw.Role,
			Vendor:   gw.Vendor,
			Model:    gw.Model,
			Firmware: gw.Firmware,
		}
		if gwNode.Label == "" {
			gwNode.Label = gw.IP
		}
		root.Children = append(root.Children, gwNode)
		for _, d := range devices {
			if d.IP != gw.IP {
				addDevice(gwNode, d)
			}
		}
	} else {
		for _, d := range devices {
			addDevice(root, d)
		}
	}
	return root
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
