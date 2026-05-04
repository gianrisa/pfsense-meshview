// Package dhcp reads the pfSense DHCP lease database and feeds it into
// the device store. This gives us MAC addresses and DHCP-supplied
// hostnames for every device that ever asked for an IP — even if it
// doesn't speak any discovery protocol.
//
// pfSense 2.8 uses Kea (kea-dhcp4) by default; older versions used
// ISC dhcpd. We support both:
//   - Kea: /var/db/kea/kea-leases4.csv  (CSV with headers)
//   - ISC: /var/dhcpd/var/db/dhcpd.leases  (RFC-style "lease ... {}" blocks)
//
// We poll the file every ~30s rather than tail it. Cheap and simple.
package dhcp

import (
	"bufio"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/store"
)

// Common pfSense lease file paths, tried in order. We prefer paths likely
// to be populated and skip empty stubs (a fresh pfSense 2.8 install on Kea
// can leave an empty /var/dhcpd/var/db/dhcpd.leases lying around from a
// previous ISC dhcpd configuration).
var defaultPaths = []string{
	"/var/lib/kea/dhcp4.leases",       // pfSense 2.8 Kea memfile (CSV inside)
	"/var/db/kea/kea-leases4.csv",     // upstream Kea convention
	"/var/dhcpd/var/db/dhcpd.leases",  // legacy ISC dhcpd
}

// Options configures the poller.
type Options struct {
	// Path overrides the lease file. Empty = autodetect.
	Path string
	// Interval is how often we re-read. 0 = 30s default.
	Interval time.Duration
	Verbose  bool
}

// Poller polls the DHCP lease file and emits Upserts.
type Poller struct {
	opts Options
	st   *store.Store
	path string
}

// New constructs a Poller.
func New(o Options, st *store.Store) *Poller {
	if o.Interval <= 0 {
		o.Interval = 30 * time.Second
	}
	return &Poller{opts: o, st: st}
}

// Run blocks until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) error {
	p.path = p.opts.Path
	if p.path == "" {
		for _, candidate := range defaultPaths {
			info, err := os.Stat(candidate)
			if err != nil || info.Size() == 0 {
				continue // skip missing or empty stubs
			}
			p.path = candidate
			break
		}
	}
	if p.path == "" {
		log.Printf("dhcp: no lease file found in %v; disabled", defaultPaths)
		return nil // not fatal — just sit quiet
	}
	log.Printf("dhcp: polling %s every %s", p.path, p.opts.Interval)

	t := time.NewTicker(p.opts.Interval)
	defer t.Stop()

	// Run once immediately, then on the ticker.
	p.poll()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			p.poll()
		}
	}
}

// Lease is one parsed entry.
type Lease struct {
	IP       string
	MAC      string
	Hostname string
	Expires  time.Time
	State    string // "active", "expired", etc.
}

func (p *Poller) poll() {
	leases, err := readLeases(p.path)
	if err != nil {
		log.Printf("dhcp: read %s: %v", p.path, err)
		return
	}

	now := time.Now()
	pushed := 0
	for _, l := range leases {
		// Skip leases that are clearly dead. "active" means current.
		if l.State != "" && l.State != "active" && l.State != "default" &&
			l.State != "0" {
			continue
		}
		if !l.Expires.IsZero() && l.Expires.Before(now) {
			continue
		}
		u := store.Update{
			IP:       l.IP,
			MAC:      l.MAC,
			Hostname: l.Hostname,
			Source:   store.SourceDHCP,
			Evidence: []store.Evidence{{
				Source: store.SourceDHCP,
				Field:  "dhcp.lease",
				Value:  fmt.Sprintf("mac=%s host=%q", l.MAC, l.Hostname),
				SeenAt: now,
			}},
		}
		p.st.Upsert(u)
		pushed++
	}
	if p.opts.Verbose {
		log.Printf("dhcp: refreshed %d leases", pushed)
	}
}

// readLeases dispatches to the right parser based on file *content*.
// Kea memfile is CSV (regardless of filename — pfSense's Kea writes a
// .leases file that's still CSV inside). ISC dhcpd is a "lease X { … }"
// block format. We peek at the first non-blank line to decide.
func readLeases(path string) ([]Lease, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	br := bufio.NewReader(f)
	var first string
	for {
		line, err := br.ReadString('\n')
		first = strings.TrimSpace(line)
		if first != "" || err != nil {
			break
		}
	}
	// Kea CSV starts with a header row containing "address" and "hwaddr".
	if strings.Contains(first, "address") && strings.Contains(first, "hwaddr") {
		// Re-open from start; the parser reads the whole file.
		return readKeaCSV(path)
	}
	// Some legacy paths still go through ISC parser.
	return readISCLeases(path)
}

// ---- Kea CSV --------------------------------------------------------------

// Kea writes /var/db/kea/kea-leases4.csv with a header row. The columns we
// care about are: address, hwaddr, hostname, expire, state. (Kea may also
// add fqdn_*, subnet_id, etc. — we read by header name to stay flexible.)
func readKeaCSV(path string) ([]Lease, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	r.FieldsPerRecord = -1 // tolerate variable column counts
	// Kea's user_context column embeds raw JSON like {"ISC":{...}} which
	// contains bare double-quote characters that aren't at the start of
	// the field. Strict RFC 4180 rejects that; LazyQuotes makes the
	// reader tolerant. Without this, a single bad row aborts the whole
	// file load and we end up with zero leases.
	r.LazyQuotes = true

	// Read row-by-row instead of ReadAll() so a broken row in the middle
	// of the file doesn't drop everything that came after it.
	var rows [][]string
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Log and skip — most Kea malformations are recoverable
			// (the next newline restarts parsing cleanly).
			continue
		}
		rows = append(rows, row)
	}
	if len(rows) < 2 {
		return nil, nil
	}

	header := rows[0]
	col := func(name string) int {
		for i, h := range header {
			if strings.EqualFold(h, name) {
				return i
			}
		}
		return -1
	}
	cAddr := col("address")
	cHW := col("hwaddr")
	cHost := col("hostname")
	cExp := col("expire")
	cState := col("state")

	out := make([]Lease, 0, len(rows)-1)
	for _, row := range rows[1:] {
		if cAddr < 0 || cAddr >= len(row) {
			continue
		}
		l := Lease{IP: row[cAddr]}
		if cHW >= 0 && cHW < len(row) {
			l.MAC = strings.ToLower(row[cHW])
		}
		if cHost >= 0 && cHost < len(row) {
			l.Hostname = strings.TrimSuffix(row[cHost], ".")
		}
		if cExp >= 0 && cExp < len(row) {
			// Kea stores expire as a unix timestamp.
			var ts int64
			fmt.Sscanf(row[cExp], "%d", &ts)
			if ts > 0 {
				l.Expires = time.Unix(ts, 0)
			}
		}
		if cState >= 0 && cState < len(row) {
			l.State = row[cState]
		}
		// Sanity check: must look like an IPv4.
		if net.ParseIP(l.IP) == nil {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

// ---- ISC dhcpd ------------------------------------------------------------

// readISCLeases parses the legacy dhcpd.leases format:
//
//   lease 192.168.1.42 {
//     starts 5 2024/01/05 14:23:11;
//     ends 5 2024/01/05 16:23:11;
//     hardware ethernet aa:bb:cc:dd:ee:ff;
//     client-hostname "my-laptop";
//     binding state active;
//   }
//
// The file is append-only — newer entries override older ones. We keep
// the last record per IP.
func readISCLeases(path string) ([]Lease, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	byIP := make(map[string]Lease)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	var current *Lease
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "lease ") && strings.HasSuffix(line, "{"):
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				current = &Lease{IP: parts[1]}
			}
		case current != nil && strings.HasPrefix(line, "hardware ethernet "):
			s := strings.TrimSuffix(strings.TrimPrefix(line, "hardware ethernet "), ";")
			current.MAC = strings.ToLower(s)
		case current != nil && strings.HasPrefix(line, "client-hostname "):
			s := strings.TrimSuffix(strings.TrimPrefix(line, "client-hostname "), ";")
			current.Hostname = strings.Trim(s, `"`)
		case current != nil && strings.HasPrefix(line, "binding state "):
			s := strings.TrimSuffix(strings.TrimPrefix(line, "binding state "), ";")
			current.State = s
		case current != nil && strings.HasPrefix(line, "ends "):
			// "ends 5 2024/01/05 16:23:11;" — parse if present.
			s := strings.TrimSuffix(line, ";")
			parts := strings.SplitN(s, " ", 2)
			if len(parts) == 2 {
				if t, err := time.Parse("1 2006/01/02 15:04:05",
					strings.TrimSpace(parts[1])); err == nil {
					current.Expires = t
				}
			}
		case line == "}" && current != nil:
			byIP[current.IP] = *current
			current = nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	out := make([]Lease, 0, len(byIP))
	for _, l := range byIP {
		out = append(out, l)
	}
	return out, nil
}
