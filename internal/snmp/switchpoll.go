// Package switchpoll queries managed switches via SNMP to discover which
// device is connected to which physical port.
//
// It walks three MIB tables per switch, per VLAN:
//   1. IF-MIB::ifDescr           — ifIndex → interface name (e.g. "GigabitEthernet0/4")
//   2. BRIDGE-MIB::dot1dBasePortIfIndex — bridge-port → ifIndex
//   3. BRIDGE-MIB::dot1dTpFdbPort       — MAC → bridge-port
//
// Cross-referencing these gives us MAC → physical port name. We then look
// up the MAC in the device store to annotate each device with its switch
// port location.
//
// Cisco per-VLAN context: Cisco IOS exposes the bridge forwarding table
// per-VLAN using community string indexing. The community "meshview@110"
// returns the table for VLAN 110. We walk each configured VLAN separately
// and merge the results.
package snmp

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/store"
)

// Standard OIDs.
var (
	// IF-MIB::ifDescr — maps ifIndex to interface name string.
	oidIfDescr = mustOID("1.3.6.1.2.1.2.2.1.2")
	// BRIDGE-MIB::dot1dBasePortIfIndex — maps bridge-port to ifIndex.
	oidBridgePortIfIndex = mustOID("1.3.6.1.2.1.17.1.4.1.2")
	// BRIDGE-MIB::dot1dTpFdbPort — maps MAC to bridge-port number.
	oidFdbPort = mustOID("1.3.6.1.2.1.17.4.3.1.2")
	// BRIDGE-MIB::dot1dTpFdbAddress — maps MAC index to actual MAC bytes.
	oidFdbAddress = mustOID("1.3.6.1.2.1.17.4.3.1.1")
)

func mustOID(s string) OID {
	o, err := ParseOID(s)
	if err != nil {
		panic(err)
	}
	return o
}

// SwitchConfig describes one managed switch to poll.
type SwitchConfig struct {
	Name      string   `json:"name"`
	Host      string   `json:"host"`
	Community string   `json:"community"`
	VLANs     []int    `json:"vlans"` // empty = just default community (no @N suffix)
}

// Options configures the poller.
type Options struct {
	Switches     []SwitchConfig
	PollInterval time.Duration
	Verbose      bool
}

// PortEntry is one MAC→port mapping discovered on a switch.
type PortEntry struct {
	SwitchName string
	SwitchIP   string
	PortName   string // e.g. "GigabitEthernet0/4" or "Gi0/4"
	MAC        string // lowercase colon-separated
	VLAN       int    // 0 = default/untagged
}

// Poller periodically queries switches and annotates the device store.
type Poller struct {
	opts Options
	st   *store.Store
}

// New constructs a Poller.
func New(o Options, st *store.Store) *Poller {
	if o.PollInterval <= 0 {
		o.PollInterval = 60 * time.Second
	}
	return &Poller{opts: o, st: st}
}

// Run blocks until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) error {
	if len(p.opts.Switches) == 0 {
		log.Printf("snmp: no switches configured; disabled")
		return nil
	}
	for _, sw := range p.opts.Switches {
		log.Printf("snmp[%s]: polling %s (community=%q vlans=%v) every %s",
			sw.Name, sw.Host, sw.Community, sw.VLANs, p.opts.PollInterval)
	}

	// Immediate first poll.
	p.pollAll()

	t := time.NewTicker(p.opts.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			p.pollAll()
		}
	}
}

func (p *Poller) pollAll() {
	for _, sw := range p.opts.Switches {
		entries, err := p.pollSwitch(sw)
		if err != nil {
			log.Printf("snmp[%s]: poll error: %v", sw.Name, err)
			continue
		}
		p.applyToStore(sw, entries)
		if p.opts.Verbose {
			log.Printf("snmp[%s]: %d MAC→port mappings", sw.Name, len(entries))
		}
	}
}

func (p *Poller) pollSwitch(sw SwitchConfig) ([]PortEntry, error) {
	// 1. Walk interface names (once, not per-VLAN).
	c := NewClient(sw.Host, sw.Community)
	ifNames, err := walkIfDescr(c)
	if err != nil {
		return nil, fmt.Errorf("ifDescr: %w", err)
	}

	// 2. Walk bridge-port→ifIndex mapping (once, not per-VLAN on most
	//    platforms; Cisco does per-VLAN but the mapping is usually the
	//    same across VLANs).
	bridgeToIf, err := walkBridgePortIfIndex(c)
	if err != nil {
		return nil, fmt.Errorf("bridgePortIfIndex: %w", err)
	}

	// 3. Walk MAC table — per VLAN if configured.
	communities := []struct {
		community string
		vlan      int
	}{{sw.Community, 0}}
	for _, v := range sw.VLANs {
		communities = append(communities, struct {
			community string
			vlan      int
		}{fmt.Sprintf("%s@%d", sw.Community, v), v})
	}

	var allEntries []PortEntry
	seen := make(map[string]bool) // MAC dedup across VLANs

	for _, cv := range communities {
		vc := NewClient(sw.Host, cv.community)

		// Also walk the bridge-port mapping for this VLAN context,
		// because Cisco may report different port mappings per VLAN.
		vlanBridgeToIf, err := walkBridgePortIfIndex(vc)
		if err != nil {
			// Non-fatal: fall back to the base mapping.
			vlanBridgeToIf = bridgeToIf
		}

		fdb, err := walkFdbPort(vc)
		if err != nil {
			if p.opts.Verbose {
				log.Printf("snmp[%s]: fdb@%d: %v", sw.Name, cv.vlan, err)
			}
			continue
		}

		for mac, bridgePort := range fdb {
			if seen[mac] {
				continue
			}
			seen[mac] = true

			ifIdx := vlanBridgeToIf[bridgePort]
			if ifIdx == 0 {
				ifIdx = bridgeToIf[bridgePort]
			}
			portName := ifNames[ifIdx]
			if portName == "" {
				portName = fmt.Sprintf("port-%d", bridgePort)
			}

			allEntries = append(allEntries, PortEntry{
				SwitchName: sw.Name,
				SwitchIP:   sw.Host,
				PortName:   shortenPortName(portName),
				MAC:        mac,
				VLAN:       cv.vlan,
			})
		}
	}
	return allEntries, nil
}

// applyToStore annotates devices in the store with their switch port info.
func (p *Poller) applyToStore(sw SwitchConfig, entries []PortEntry) {
	now := time.Now()
	for _, e := range entries {
		// Find device by MAC in the store.
		dev := p.st.FindByMAC(e.MAC)
		if dev == nil {
			continue
		}
		// Update the device with switch port info.
		p.st.Upsert(store.Update{
			IP:         dev.IP,
			SwitchPort: fmt.Sprintf("%s:%s", e.SwitchName, e.PortName),
			Source:     store.SourceSNMP,
			Evidence: []store.Evidence{{
				Source: store.SourceSNMP,
				Field:  "snmp.fdb",
				Value:  fmt.Sprintf("switch=%s port=%s mac=%s vlan=%d", e.SwitchName, e.PortName, e.MAC, e.VLAN),
				SeenAt: now,
			}},
		})
	}
}

// ---- MIB walkers ----------------------------------------------------------

// walkIfDescr returns ifIndex → interface name.
func walkIfDescr(c *Client) (map[int]string, error) {
	vbs, err := c.Walk(oidIfDescr)
	if err != nil {
		return nil, err
	}
	m := make(map[int]string, len(vbs))
	for _, vb := range vbs {
		if len(vb.OID) > len(oidIfDescr) {
			idx := int(vb.OID[len(oidIfDescr)])
			m[idx] = vb.StrV
		}
	}
	return m, nil
}

// walkBridgePortIfIndex returns bridge-port → ifIndex.
func walkBridgePortIfIndex(c *Client) (map[int]int, error) {
	vbs, err := c.Walk(oidBridgePortIfIndex)
	if err != nil {
		return nil, err
	}
	m := make(map[int]int, len(vbs))
	for _, vb := range vbs {
		if len(vb.OID) > len(oidBridgePortIfIndex) {
			bp := int(vb.OID[len(oidBridgePortIfIndex)])
			m[bp] = int(vb.IntV)
		}
	}
	return m, nil
}

// walkFdbPort returns MAC (lowercase colon-separated) → bridge port number.
// The OID suffix of dot1dTpFdbPort encodes the MAC as 6 decimal octets.
func walkFdbPort(c *Client) (map[string]int, error) {
	vbs, err := c.Walk(oidFdbPort)
	if err != nil {
		return nil, err
	}
	m := make(map[string]int, len(vbs))
	for _, vb := range vbs {
		if len(vb.OID) >= len(oidFdbPort)+6 {
			// Last 6 OID components are the MAC address bytes.
			mac := fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
				vb.OID[len(vb.OID)-6],
				vb.OID[len(vb.OID)-5],
				vb.OID[len(vb.OID)-4],
				vb.OID[len(vb.OID)-3],
				vb.OID[len(vb.OID)-2],
				vb.OID[len(vb.OID)-1])
			m[mac] = int(vb.IntV)
		}
	}
	return m, nil
}

// shortenPortName converts "GigabitEthernet0/4" → "Gi0/4".
func shortenPortName(s string) string {
	s = strings.Replace(s, "GigabitEthernet", "Gi", 1)
	s = strings.Replace(s, "FastEthernet", "Fa", 1)
	s = strings.Replace(s, "TenGigabitEthernet", "Te", 1)
	return s
}
