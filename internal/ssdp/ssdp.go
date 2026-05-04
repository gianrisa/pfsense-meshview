// Package ssdp listens for SSDP/UPnP discovery traffic on UDP 1900,
// parses the HTTPU-style messages, and feeds the device store.
//
// Implementation notes:
//   - We use a plain UDP socket joined to the SSDP multicast group
//     (239.255.255.250). This is portable across FreeBSD and Linux
//     and avoids the BPF/pcap dependency for v0.1.
//   - We don't *send* M-SEARCH yet — passive only. Active probing is
//     a phase-2 feature gated behind config.
package ssdp

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/store"
)

const (
	multicastAddr = "239.255.255.250:1900"
	readBufSize   = 65536
)

// Options configures the listener.
type Options struct {
	// Interface name to bind multicast on (e.g. "igb1"). Empty = default.
	Interface string

	// DedupSecs collapses duplicate (src, USN, kind) within this window.
	DedupSecs int

	// Optional regex filters; empty disables.
	IncludeST  string
	ExcludeST  string
	IncludeSrv string

	Verbose bool
}

// Listener is the running SSDP receiver.
type Listener struct {
	opts  Options
	st    *store.Store
	conn  *net.UDPConn

	incST  *regexp.Regexp
	excST  *regexp.Regexp
	incSrv *regexp.Regexp

	mu     sync.Mutex
	dedup  map[string]time.Time
}

// New constructs a Listener. Run starts the receive loop.
func New(o Options, st *store.Store) *Listener {
	l := &Listener{
		opts:  o,
		st:    st,
		dedup: make(map[string]time.Time),
	}
	if o.IncludeST != "" {
		l.incST = regexp.MustCompile("(?i)" + o.IncludeST)
	}
	if o.ExcludeST != "" {
		l.excST = regexp.MustCompile("(?i)" + o.ExcludeST)
	}
	if o.IncludeSrv != "" {
		l.incSrv = regexp.MustCompile("(?i)" + o.IncludeSrv)
	}
	return l
}

// Run blocks until ctx is cancelled or a fatal listener error occurs.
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
		log.Printf("ssdp: SetReadBuffer: %v (continuing)", err)
	}
	l.conn = conn
	defer conn.Close()
	log.Printf("ssdp: listening on %s (iface=%q)", multicastAddr, l.opts.Interface)

	// Cancellation: close the conn so ReadFromUDP returns.
	go func() {
		<-ctx.Done()
		conn.Close()
	}()

	// Periodic dedup cleanup so the map doesn't grow forever.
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

// kind classifies an SSDP message: alive | byebye | msearch | response | other.
type kind string

const (
	kindAlive    kind = "alive"
	kindByebye   kind = "byebye"
	kindMSearch  kind = "msearch"
	kindResponse kind = "response"
	kindOther    kind = "other"
)

type message struct {
	kind    kind
	headers map[string]string
}

// parse handles both NOTIFY/M-SEARCH (request line) and HTTP/1.1 200 OK
// responses to M-SEARCH. We reuse net/http's parser for the headers.
func parse(raw []byte) (*message, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	first, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	first = strings.TrimRight(first, "\r\n")

	// Re-parse remaining headers via textproto-style trick: prepend a
	// minimal fake response line if needed so http.ReadResponse works.
	// Simpler: parse headers ourselves — they're plain "K: V" lines.
	headers := make(map[string]string)
	for {
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimRight(line, "\r\n") == "" {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		k := strings.ToUpper(strings.TrimSpace(line[:i]))
		v := strings.TrimSpace(line[i+1:])
		headers[k] = v
	}

	m := &message{headers: headers}
	upper := strings.ToUpper(first)
	switch {
	case strings.HasPrefix(upper, "NOTIFY"):
		if strings.Contains(strings.ToLower(headers["NTS"]), "byebye") {
			m.kind = kindByebye
		} else {
			m.kind = kindAlive
		}
	case strings.HasPrefix(upper, "M-SEARCH"):
		m.kind = kindMSearch
	case strings.HasPrefix(upper, "HTTP/"):
		m.kind = kindResponse
	default:
		m.kind = kindOther
	}
	return m, nil
}

// uuidRe pulls the UUID portion out of a USN like
//   uuid:123402409-bccb-40e7-8e6c-2C91AB7CB9AA::upnp:rootdevice
var uuidRe = regexp.MustCompile(`uuid:([0-9a-fA-F-]+)`)

func (l *Listener) handle(raw []byte, src *net.UDPAddr) {
	// Quick reject: not text-y enough to be SSDP.
	if !bytes.ContainsAny(raw, "\r\n") {
		return
	}
	m, err := parse(raw)
	if err != nil {
		return
	}

	stOrNT := m.headers["ST"]
	if stOrNT == "" {
		stOrNT = m.headers["NT"]
	}
	server := m.headers["SERVER"]

	// Filter.
	if l.incST != nil && !l.incST.MatchString(stOrNT) {
		return
	}
	if l.excST != nil && l.excST.MatchString(stOrNT) {
		return
	}
	if l.incSrv != nil && !l.incSrv.MatchString(server) {
		return
	}

	// Dedup.
	usn := m.headers["USN"]
	if usn == "" {
		usn = stOrNT
	}
	dkey := fmt.Sprintf("%s|%s|%s", src.IP, usn, m.kind)
	now := time.Now()
	l.mu.Lock()
	last, seen := l.dedup[dkey]
	l.dedup[dkey] = now
	l.mu.Unlock()
	if seen && l.opts.DedupSecs > 0 &&
		now.Sub(last) < time.Duration(l.opts.DedupSecs)*time.Second {
		return
	}

	// Build the store update.
	u := store.Update{
		IP:          src.IP.String(),
		Server:      server,
		UPnPDevType: stOrNT,
		Location:    m.headers["LOCATION"],
		Source:      store.SourceSSDP,
	}
	if mm := uuidRe.FindStringSubmatch(usn); len(mm) == 2 {
		u.UUID = mm[1]
	}

	// Vendor / model / role inference from the SERVER header.
	u.Vendor, u.Model, u.Firmware, u.Hostname, u.Role = parseServer(server)

	// Newer FRITZ firmware (24.x / 259.x) sometimes sends NOTIFYs with
	// upnp_device_type "urn:schemas-upnp-org:device:avmnexus:1" and a
	// minimal SERVER header. Treat avmnexus as a strong AVM signal.
	if u.Vendor == "" && strings.Contains(strings.ToLower(stOrNT), "avmnexus") {
		u.Vendor = "AVM"
	}

	u.Evidence = []store.Evidence{{
		Source: store.SourceSSDP,
		Field:  "ssdp." + string(m.kind),
		Value:  fmt.Sprintf("%s | %s", stOrNT, server),
		SeenAt: now,
	}}

	if m.kind == kindByebye {
		// We could also mark the device "leaving" here. v0.1: just record.
		u.Evidence[0].Field = "ssdp.byebye"
	}

	d := l.st.Upsert(u)
	if l.opts.Verbose && d != nil {
		log.Printf("ssdp/%s %s  ST=%q SERVER=%q LOC=%q",
			m.kind, src.IP, stOrNT, server, u.Location)
	}
}

// avmServerRe matches the SERVER header AVM emits, e.g.
//   "repeater-corridor UPnP/1.0 AVM FRITZ!Repeater 2400 169.08.20"
//   "fritzbox UPnP/1.0 AVM FRITZ!Box 7590 7.57"
var avmServerRe = regexp.MustCompile(
	`^(?P<host>[^ ]+) +UPnP/[\d.]+ +AVM +(?P<model>FRITZ![^ ]+(?: +[^ ]+)?) +(?P<fw>[\w.-]+)`)

// sonosServerRe matches Sonos SERVER headers, e.g.
//   "Linux UPnP/1.0 Sonos/86.6-75110 (ZPS1)"
//   "Linux UPnP/1.0 Sonos/94.1-76070 (ZPS13)"
// The ZPS code identifies the speaker hardware family (ZPS1 = Play:1, etc).
var sonosServerRe = regexp.MustCompile(
	`Sonos/(?P<fw>[\w.-]+) +\((?P<model>ZPS\d+)\)`)

// genericOSServerRe is the last-resort fallback for SERVER headers like
//   "Microsoft-Windows/10.0 UPnP/1.0"
//   "OpenWrt/19.07 UPnP/1.1 MiniDLNA/1.2.1"
// We pull the first token as a vendor hint and call it a day.
var genericOSServerRe = regexp.MustCompile(
	`^(?P<os>[A-Za-z][\w.-]+)/(?P<osver>[\w.-]+)`)

// parseServer dispatches to a vendor-specific parser based on the SERVER
// header. Returns whatever we managed to extract; empty strings are fine.
func parseServer(server string) (vendor, model, firmware, hostname, role string) {
	if server == "" {
		return
	}

	// AVM/FRITZ — most informative match, try first.
	if strings.Contains(server, "AVM") || strings.Contains(server, "FRITZ") {
		return parseAVMServer(server)
	}

	// Sonos.
	if strings.Contains(server, "Sonos/") {
		vendor = "Sonos"
		if mm := sonosServerRe.FindStringSubmatch(server); mm != nil {
			firmware = mm[1]
			model = mm[2]
		}
		role = "speaker"
		return
	}

	// Roku, Samsung, LG, Hue, etc — extend here as we learn their formats.
	switch {
	case strings.Contains(server, "Roku"):
		vendor = "Roku"
		role = "media"
	case strings.Contains(server, "Samsung"):
		vendor = "Samsung"
	case strings.Contains(server, "IpBridge"): // Philips Hue bridge
		vendor = "Philips"
		model = "Hue Bridge"
	case strings.Contains(server, "Synology"):
		vendor = "Synology"
		role = "nas"
	case strings.Contains(server, "MiniDLNA"):
		role = "media"
	case strings.Contains(server, "Microsoft-Windows"):
		vendor = "Microsoft"
		role = "client"
	}

	// Generic OS/version fallback to at least populate vendor.
	if vendor == "" {
		if mm := genericOSServerRe.FindStringSubmatch(server); mm != nil {
			vendor = mm[1]
		}
	}
	return
}

// parseAVMServer extracts vendor/model/firmware from an AVM SERVER header.
// Caller has already verified it's an AVM line.
func parseAVMServer(server string) (vendor, model, firmware, hostname, role string) {
	mm := avmServerRe.FindStringSubmatch(server)
	if mm == nil {
		return "AVM", "", "", "", ""
	}
	hostname = mm[1]
	model = mm[2]
	firmware = mm[3]
	vendor = "AVM"

	// Crude role inference from hostname or model.
	hl := strings.ToLower(hostname + " " + model)
	switch {
	case strings.Contains(hl, "fritz!box"):
		role = "gateway"
	case strings.Contains(hl, "fritz!repeater"):
		role = "repeater"
	case strings.Contains(hl, "fritz!powerline"):
		role = "powerline"
	case strings.Contains(hl, "fritz!fon"):
		role = "phone"
	}
	return
}
