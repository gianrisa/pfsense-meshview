// Package store keeps in-memory state for discovered devices.
//
// A Device is keyed by a stable identity (IP for now; later we'll
// promote MAC or USN once we cross-correlate sources). Each protocol
// listener calls Upsert with whatever it learned, and the store merges
// the evidence.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Source identifies which protocol observed an attribute. Used so the UI
// can show "I learned IP from SSDP, MAC from LLDP, model from TR-064".
type Source string

const (
	SourceSSDP  Source = "ssdp"
	SourceLLDP  Source = "lldp"
	SourceMDNS  Source = "mdns"
	SourceTR064 Source = "tr064"
	SourceDHCP  Source = "dhcp"
	SourceSNMP  Source = "snmp"
)

// Evidence is one observation: a fact learned at a moment in time.
type Evidence struct {
	Source  Source    `json:"source"`
	Field   string    `json:"field"`
	Value   string    `json:"value"`
	SeenAt  time.Time `json:"seen_at"`
}

// Device aggregates everything we know about one network endpoint.
//
// Fields are populated opportunistically — any of them may be empty
// depending on which protocols spoke about the device.
type Device struct {
	IP          string            `json:"ip"`
	MAC         string            `json:"mac,omitempty"`
	Hostname    string            `json:"hostname,omitempty"`
	Vendor      string            `json:"vendor,omitempty"`
	Model       string            `json:"model,omitempty"`
	Firmware    string            `json:"firmware,omitempty"`
	Server      string            `json:"server,omitempty"` // SSDP SERVER:
	UPnPDevType string            `json:"upnp_device_type,omitempty"`
	Location    string            `json:"location,omitempty"` // TR-064 desc URL
	UUID        string            `json:"uuid,omitempty"`
	Role        string            `json:"role,omitempty"` // gateway/repeater/client
	SwitchPort  string            `json:"switch_port,omitempty"` // "S2960L:Gi0/4"
	FirstSeen   time.Time         `json:"first_seen"`
	LastSeen    time.Time         `json:"last_seen"`
	Sources     map[Source]bool   `json:"sources"`
	Tags        map[string]string `json:"tags,omitempty"`
	Evidence    []Evidence        `json:"-"` // not in main JSON to keep it small
}

// Update is what listeners pass to Upsert. Empty fields are ignored
// (i.e. nothing-overwrites-something).
type Update struct {
	IP          string
	MAC         string
	Hostname    string
	Vendor      string
	Model       string
	Firmware    string
	Server      string
	UPnPDevType string
	Location    string
	UUID        string
	Role        string
	SwitchPort  string
	Source      Source
	Evidence    []Evidence
}

// Options controls store behaviour.
type Options struct {
	StaleAfter time.Duration
	MaxDevices int

	// PersistPath, if non-empty, enables periodic snapshots to this
	// JSON file. The store loads from it on construction. Without
	// this, first_seen resets on every daemon restart and the "NEW"
	// flag in the UI becomes meaningless.
	PersistPath string

	// PersistInterval is how often the snapshot is written. 0 = 60s default.
	PersistInterval time.Duration
}

// Store is the concurrent device registry. Use New to construct.
type Store struct {
	opts    Options
	mu      sync.RWMutex
	byIP    map[string]*Device
	maxEv   int // per-device evidence cap
}

// New returns an empty Store with the given options. If PersistPath is
// set and the file exists, devices are loaded from it.
func New(o Options) *Store {
	if o.MaxDevices <= 0 {
		o.MaxDevices = 4096
	}
	if o.StaleAfter <= 0 {
		o.StaleAfter = 30 * time.Minute
	}
	if o.PersistInterval <= 0 {
		o.PersistInterval = 60 * time.Second
	}
	s := &Store{
		opts:  o,
		byIP:  make(map[string]*Device),
		maxEv: 50,
	}
	if o.PersistPath != "" {
		if err := s.loadFromDisk(o.PersistPath); err != nil &&
			!errors.Is(err, fs.ErrNotExist) {
			log.Printf("store: load %s: %v (starting empty)", o.PersistPath, err)
		}
	}
	return s
}

// Run starts the periodic snapshot writer if persistence is enabled.
// Blocks until ctx is cancelled. Safe to skip calling if persistence
// isn't desired.
func (s *Store) Run(ctx context.Context) error {
	if s.opts.PersistPath == "" {
		<-ctx.Done()
		return nil
	}
	t := time.NewTicker(s.opts.PersistInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			// Final snapshot on shutdown so we don't lose recent state.
			if err := s.snapshotToDisk(s.opts.PersistPath); err != nil {
				log.Printf("store: shutdown snapshot: %v", err)
			}
			return nil
		case <-t.C:
			if err := s.snapshotToDisk(s.opts.PersistPath); err != nil {
				log.Printf("store: snapshot: %v", err)
			}
		}
	}
}

// snapshotToDisk writes the current device set atomically.
func (s *Store) snapshotToDisk(path string) error {
	s.mu.RLock()
	devices := make([]*Device, 0, len(s.byIP))
	for _, d := range s.byIP {
		devices = append(devices, d)
	}
	s.mu.RUnlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{
		"version":  1,
		"saved_at": time.Now(),
		"devices":  devices,
	}); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// loadFromDisk reads a snapshot back into the store. The store is
// expected to be empty at this point (called from New).
func (s *Store) loadFromDisk(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var snap struct {
		Version int       `json:"version"`
		Devices []*Device `json:"devices"`
	}
	if err := json.NewDecoder(f).Decode(&snap); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	for _, d := range snap.Devices {
		if d == nil || d.IP == "" {
			continue
		}
		if d.Sources == nil {
			d.Sources = make(map[Source]bool)
		}
		s.byIP[d.IP] = d
	}
	log.Printf("store: loaded %d devices from %s", len(s.byIP), path)
	return nil
}

// Upsert merges u into the device record keyed by u.IP, creating one
// if none exists. Empty fields in u do not overwrite existing values.
func (s *Store) Upsert(u Update) *Device {
	if u.IP == "" {
		return nil
	}
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()

	d, ok := s.byIP[u.IP]
	if !ok {
		// Evict if we're at capacity. Simple policy: drop the oldest LastSeen.
		if len(s.byIP) >= s.opts.MaxDevices {
			s.evictOldestLocked()
		}
		d = &Device{
			IP:        u.IP,
			FirstSeen: now,
			Sources:   make(map[Source]bool),
		}
		s.byIP[u.IP] = d
	}
	d.LastSeen = now
	if u.Source != "" {
		d.Sources[u.Source] = true
	}

	// Field merge: update if non-empty.
	mergeStr(&d.MAC, u.MAC)
	mergeStr(&d.Hostname, u.Hostname)
	mergeStr(&d.Vendor, u.Vendor)
	mergeStr(&d.Model, u.Model)
	mergeStr(&d.Firmware, u.Firmware)
	mergeStr(&d.Server, u.Server)
	mergeStr(&d.UPnPDevType, u.UPnPDevType)
	mergeStr(&d.Location, u.Location)
	mergeStr(&d.UUID, u.UUID)
	mergeStr(&d.Role, u.Role)
	// SwitchPort is special: always overwrite (not merge) because it
	// reflects the *current* physical location, not a historical one.
	if u.SwitchPort != "" {
		d.SwitchPort = u.SwitchPort
	}

	// Evidence ring buffer.
	d.Evidence = append(d.Evidence, u.Evidence...)
	if len(d.Evidence) > s.maxEv {
		d.Evidence = d.Evidence[len(d.Evidence)-s.maxEv:]
	}
	return d
}

func (s *Store) evictOldestLocked() {
	var oldestIP string
	var oldestT time.Time
	for ip, d := range s.byIP {
		if oldestIP == "" || d.LastSeen.Before(oldestT) {
			oldestIP = ip
			oldestT = d.LastSeen
		}
	}
	if oldestIP != "" {
		delete(s.byIP, oldestIP)
	}
}

func mergeStr(dst *string, src string) {
	if src != "" {
		*dst = src
	}
}

// All returns a snapshot copy of every device, sorted by IP. Safe to
// hand to JSON encoders.
func (s *Store) All() []*Device {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]*Device, 0, len(s.byIP))
	for _, d := range s.byIP {
		dc := *d
		// shallow-copy maps so the JSON encoder doesn't race with writers
		dc.Sources = copyBoolMap(d.Sources)
		out = append(out, &dc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

// Get returns one device by IP, or nil.
func (s *Store) Get(ip string) *Device {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if d, ok := s.byIP[ip]; ok {
		dc := *d
		dc.Sources = copyBoolMap(d.Sources)
		dc.Evidence = append([]Evidence(nil), d.Evidence...)
		return &dc
	}
	return nil
}

// FindByMAC returns the first device with the given MAC, or nil.
// MAC must be lowercase colon-separated (e.g. "5c:aa:fd:c4:e6:74").
func (s *Store) FindByMAC(mac string) *Device {
	if mac == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.byIP {
		if d.MAC == mac {
			return d
		}
	}
	return nil
}

// Stats returns a tiny summary for the API health endpoint.
type Stats struct {
	Devices    int       `json:"devices"`
	Stale      int       `json:"stale"`
	OldestSeen time.Time `json:"oldest_seen,omitempty"`
	NewestSeen time.Time `json:"newest_seen,omitempty"`
}

// Stats computes a snapshot of store-level metrics.
func (s *Store) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := Stats{Devices: len(s.byIP)}
	cutoff := time.Now().Add(-s.opts.StaleAfter)
	for _, d := range s.byIP {
		if d.LastSeen.Before(cutoff) {
			st.Stale++
		}
		if st.OldestSeen.IsZero() || d.FirstSeen.Before(st.OldestSeen) {
			st.OldestSeen = d.FirstSeen
		}
		if d.LastSeen.After(st.NewestSeen) {
			st.NewestSeen = d.LastSeen
		}
	}
	return st
}

func copyBoolMap(m map[Source]bool) map[Source]bool {
	out := make(map[Source]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
