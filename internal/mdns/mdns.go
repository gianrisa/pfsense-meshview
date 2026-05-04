// Package mdns listens for multicast DNS / Bonjour traffic on UDP 5353.
//
// We don't run a full responder — just a passive listener that decodes
// queries and answers and pulls out (a) hostnames, (b) service types
// (_airplay._tcp, _googlecast._tcp, etc.) which are useful vendor hints,
// and (c) A/AAAA records that map hostnames to IPs.
package mdns

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/store"
)

const (
	multicastAddr = "224.0.0.251:5353"
	readBufSize   = 65536
)

// Options configures the listener.
type Options struct {
	Interface string
	DedupSecs int
	Verbose   bool
}

// Listener is the running mDNS receiver.
type Listener struct {
	opts  Options
	st    *store.Store
	mu    sync.Mutex
	dedup map[string]time.Time
}

// New constructs a Listener.
func New(o Options, st *store.Store) *Listener {
	return &Listener{opts: o, st: st, dedup: make(map[string]time.Time)}
}

// Run blocks until ctx is cancelled.
func (l *Listener) Run(ctx context.Context) error {
	addr, err := net.ResolveUDPAddr("udp4", multicastAddr)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", multicastAddr, err)
	}
	var iface *net.Interface
	if l.opts.Interface != "" {
		iface, err = net.InterfaceByName(l.opts.Interface)
		if err != nil {
			return fmt.Errorf("interface %q: %w", l.opts.Interface, err)
		}
	}
	conn, err := net.ListenMulticastUDP("udp4", iface, addr)
	if err != nil {
		return fmt.Errorf("listen multicast: %w", err)
	}
	if err := conn.SetReadBuffer(readBufSize); err != nil {
		log.Printf("mdns: SetReadBuffer: %v (continuing)", err)
	}
	defer conn.Close()
	log.Printf("mdns: listening on %s (iface=%q)", multicastAddr, l.opts.Interface)

	go func() { <-ctx.Done(); conn.Close() }()
	go l.gcDedup(ctx)

	buf := make([]byte, readBufSize)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read: %w", err)
		}
		l.handle(buf[:n], src)
	}
}

func (l *Listener) gcDedup(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cutoff := time.Now().Add(-time.Duration(l.opts.DedupSecs) * time.Second * 4)
			l.mu.Lock()
			for k, v := range l.dedup {
				if v.Before(cutoff) {
					delete(l.dedup, k)
				}
			}
			l.mu.Unlock()
		}
	}
}

// ---- DNS message decoding (just enough for our needs) -------------------

const (
	typeA    = 1
	typeNS   = 2
	typeCNAME = 5
	typePTR  = 12
	typeTXT  = 16
	typeAAAA = 28
	typeSRV  = 33
)

type record struct {
	name  string
	rtype uint16
	rdata []byte
}

// readName decodes a DNS-encoded name with compression. Returns the name
// and the offset just past it. Limits recursion to avoid infinite loops on
// malformed packets.
func readName(buf []byte, offset int) (string, int, error) {
	var labels []string
	original := offset
	jumped := false
	jumps := 0
	for offset < len(buf) {
		if jumps > 16 {
			return "", original, fmt.Errorf("name pointer loop")
		}
		ln := int(buf[offset])
		if ln == 0 {
			offset++
			break
		}
		if ln&0xc0 == 0xc0 {
			if offset+1 >= len(buf) {
				return "", original, fmt.Errorf("truncated pointer")
			}
			ptr := int(binary.BigEndian.Uint16(buf[offset:offset+2])) & 0x3fff
			if !jumped {
				original = offset + 2
			}
			offset = ptr
			jumped = true
			jumps++
			continue
		}
		if offset+1+ln > len(buf) {
			return "", original, fmt.Errorf("truncated label")
		}
		labels = append(labels, string(buf[offset+1:offset+1+ln]))
		offset += 1 + ln
	}
	if !jumped {
		original = offset
	}
	return strings.Join(labels, "."), original, nil
}

// parseMessage walks a DNS message and yields the resource records.
// We don't care about questions much — answers are where the data lives.
func parseMessage(buf []byte) (answers []record, err error) {
	if len(buf) < 12 {
		return nil, fmt.Errorf("short")
	}
	qdcount := int(binary.BigEndian.Uint16(buf[4:6]))
	ancount := int(binary.BigEndian.Uint16(buf[6:8]))
	nscount := int(binary.BigEndian.Uint16(buf[8:10]))
	arcount := int(binary.BigEndian.Uint16(buf[10:12]))
	off := 12

	// Skip questions.
	for i := 0; i < qdcount && off < len(buf); i++ {
		_, noff, err := readName(buf, off)
		if err != nil {
			return nil, err
		}
		off = noff + 4 // qtype + qclass
	}

	total := ancount + nscount + arcount
	for i := 0; i < total && off+10 <= len(buf); i++ {
		name, noff, err := readName(buf, off)
		if err != nil {
			return answers, nil // best-effort: return what we got
		}
		off = noff
		if off+10 > len(buf) {
			break
		}
		rtype := binary.BigEndian.Uint16(buf[off : off+2])
		// off+2..4 = class (with cache-flush bit)
		// off+4..8 = TTL
		rdlen := int(binary.BigEndian.Uint16(buf[off+8 : off+10]))
		off += 10
		if off+rdlen > len(buf) {
			break
		}
		answers = append(answers, record{
			name:  name,
			rtype: rtype,
			rdata: buf[off : off+rdlen],
		})
		off += rdlen
	}
	return answers, nil
}

// hostnameFromFQDN strips trailing ".local." (or ".local") from mDNS names.
func hostnameFromFQDN(s string) string {
	s = strings.TrimSuffix(s, ".")
	s = strings.TrimSuffix(s, ".local")
	return s
}

// vendorHintFromService maps a Bonjour service name to a vendor/role guess.
// Far from exhaustive — covers the common cases we'll see on a home LAN.
var serviceHints = []struct {
	contains string
	vendor   string
	role     string
}{
	{"_airplay._tcp", "Apple", "media"},
	{"_raop._tcp", "Apple", "media"},
	{"_apple-mobdev2", "Apple", "client"},
	{"_companion-link", "Apple", "client"},
	{"_googlecast._tcp", "Google", "media"},
	{"_googlerpc._tcp", "Google", "media"},
	{"_spotify-connect._tcp", "Spotify", "media"},
	{"_sonos._tcp", "Sonos", "speaker"},
	{"_hap._tcp", "HomeKit", "iot"},
	{"_homekit._tcp", "HomeKit", "iot"},
	{"_ipp._tcp", "", "printer"},
	{"_pdl-datastream._tcp", "", "printer"},
	{"_printer._tcp", "", "printer"},
	{"_smb._tcp", "", "fileshare"},
	{"_afpovertcp._tcp", "Apple", "fileshare"},
	{"_workstation._tcp", "", "client"},
	{"_ssh._tcp", "", "shell"},
	{"_hue._tcp", "Philips", "iot"},
	{"_amzn-wplay._tcp", "Amazon", "media"},
}

func vendorHintFromService(svc string) (vendor, role string) {
	low := strings.ToLower(svc)
	for _, h := range serviceHints {
		if strings.Contains(low, h.contains) {
			return h.vendor, h.role
		}
	}
	return "", ""
}

// handle processes one received mDNS packet.
func (l *Listener) handle(raw []byte, src *net.UDPAddr) {
	answers, err := parseMessage(raw)
	if err != nil || len(answers) == 0 {
		return
	}

	// Build a per-source-IP picture: gather hostnames, service types, A
	// records, then push one Upsert.
	srcIP := src.IP.String()
	var hostname string
	var firstService string
	var aIP string

	for _, r := range answers {
		switch r.rtype {
		case typeA:
			if len(r.rdata) == 4 {
				aIP = net.IPv4(r.rdata[0], r.rdata[1], r.rdata[2], r.rdata[3]).String()
				if hostname == "" && strings.HasSuffix(r.name, ".local") {
					hostname = hostnameFromFQDN(r.name)
				}
			}
		case typePTR:
			// PTR records are usually "service-type → instance"
			if firstService == "" && strings.HasPrefix(r.name, "_") {
				firstService = r.name
			}
		case typeSRV:
			// instance.service.local → port + target
			if firstService == "" && strings.Contains(r.name, "._tcp") {
				firstService = r.name
			}
		}
	}

	// Use the A-record IP if we got one; otherwise the source IP.
	devIP := aIP
	if devIP == "" {
		devIP = srcIP
	}

	// Dedup on (ip, hostname, service).
	key := fmt.Sprintf("%s|%s|%s", devIP, hostname, firstService)
	now := time.Now()
	l.mu.Lock()
	last, seen := l.dedup[key]
	l.dedup[key] = now
	l.mu.Unlock()
	if seen && l.opts.DedupSecs > 0 &&
		now.Sub(last) < time.Duration(l.opts.DedupSecs)*time.Second {
		return
	}

	vendor, role := vendorHintFromService(firstService)

	u := store.Update{
		IP:       devIP,
		Hostname: hostname,
		Vendor:   vendor,
		Role:     role,
		Source:   store.SourceMDNS,
		Evidence: []store.Evidence{{
			Source: store.SourceMDNS,
			Field:  "mdns",
			Value:  fmt.Sprintf("host=%q svc=%q", hostname, firstService),
			SeenAt: now,
		}},
	}
	d := l.st.Upsert(u)
	if l.opts.Verbose && d != nil {
		log.Printf("mdns %s host=%q svc=%q", devIP, hostname, firstService)
	}
}
