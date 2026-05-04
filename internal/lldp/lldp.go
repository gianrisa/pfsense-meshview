// Package lldp listens for IEEE 802.1AB Link Layer Discovery Protocol
// frames (EtherType 0x88cc) and decodes the standard TLVs into device
// store updates.
//
// On FreeBSD we use raw /dev/bpf access. No CGO, no libpcap. We open
// /dev/bpf*, bind to an interface, install a BPF filter that matches
// ether proto 0x88cc, and read frames.
//
// On Linux we use AF_PACKET via golang.org/x/net/bpf — but for now we
// only build the FreeBSD path since pfSense is the deployment target.
package lldp

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/store"
)

// Options configures the listener.
type Options struct {
	// Interface to bind to (e.g. "igb1"). Required on FreeBSD.
	Interface string
	DedupSecs int
	Verbose   bool
}

// Listener is the running LLDP receiver.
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
	if l.opts.Interface == "" {
		log.Printf("lldp: no interface configured; disabled")
		return nil
	}
	bpf, err := openBPF(l.opts.Interface)
	if err != nil {
		log.Printf("lldp: open BPF: %v (disabled)", err)
		return nil
	}
	defer bpf.Close()
	log.Printf("lldp: listening on %s via /dev/bpf", l.opts.Interface)

	go func() { <-ctx.Done(); bpf.Close() }()
	go l.gcDedup(ctx)

	for {
		frames, err := bpf.Read()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if l.opts.Verbose {
				log.Printf("lldp: read: %v", err)
			}
			time.Sleep(200 * time.Millisecond)
			continue
		}
		for _, f := range frames {
			l.handle(f)
		}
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

// ---- Frame handling -------------------------------------------------------

func (l *Listener) handle(frame []byte) {
	if len(frame) < 14+4 {
		return
	}
	// Skip ethernet header: dst(6) src(6) ethertype(2)
	etherType := binary.BigEndian.Uint16(frame[12:14])
	if etherType != 0x88cc {
		return
	}
	srcMAC := fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
		frame[6], frame[7], frame[8], frame[9], frame[10], frame[11])
	body := frame[14:]

	tlvs := parseTLVs(body)

	var sysName, sysDesc, portID, mgmtIP string
	var capsRouter, capsBridge, capsAP bool

	for _, t := range tlvs {
		switch t.typ {
		case 5: // System Name
			sysName = string(t.body)
		case 6: // System Description
			sysDesc = string(t.body)
		case 2: // Port ID
			if len(t.body) >= 1 {
				portID = decodePortOrChassisID(t.body[0], t.body[1:])
			}
		case 7: // System Capabilities
			if len(t.body) == 4 {
				_, enabled := binary.BigEndian.Uint16(t.body[0:2]), binary.BigEndian.Uint16(t.body[2:4])
				capsRouter = enabled&0x10 != 0
				capsBridge = enabled&0x04 != 0
				capsAP = enabled&0x08 != 0
			}
		case 8: // Management Address
			if ip := decodeMgmtAddress(t.body); ip != "" {
				mgmtIP = ip
			}
		}
	}

	// Dedup on MAC + sysName.
	dkey := srcMAC + "|" + sysName
	now := time.Now()
	l.mu.Lock()
	last, seen := l.dedup[dkey]
	l.dedup[dkey] = now
	l.mu.Unlock()
	if seen && l.opts.DedupSecs > 0 &&
		now.Sub(last) < time.Duration(l.opts.DedupSecs)*time.Second {
		return
	}

	// Need an IP to key the store. Prefer the management address;
	// fall back to MAC-based pseudo-key (the store will end up
	// merging when DHCP supplies the real IP for that MAC).
	devIP := mgmtIP
	if devIP == "" {
		devIP = "lldp:" + srcMAC // synthetic key — will get fixed up via correlation
	}

	role := ""
	switch {
	case capsRouter:
		role = "router"
	case capsAP:
		role = "ap"
	case capsBridge:
		role = "switch"
	}

	vendor := guessVendorFromSysDesc(sysDesc)
	model := firstWord(sysDesc)

	u := store.Update{
		IP:       devIP,
		MAC:      srcMAC,
		Hostname: sysName,
		Vendor:   vendor,
		Model:    model,
		Role:     role,
		Source:   store.SourceLLDP,
		Evidence: []store.Evidence{{
			Source: store.SourceLLDP,
			Field:  "lldp",
			Value:  fmt.Sprintf("port=%s sys=%q desc=%q", portID, sysName, truncate(sysDesc, 80)),
			SeenAt: now,
		}},
	}
	d := l.st.Upsert(u)
	if l.opts.Verbose && d != nil {
		log.Printf("lldp %s sys=%q port=%s caps=[r=%v b=%v ap=%v]",
			srcMAC, sysName, portID, capsRouter, capsBridge, capsAP)
	}
}

// ---- TLV decoding ---------------------------------------------------------

type tlv struct {
	typ  uint8
	body []byte
}

func parseTLVs(b []byte) []tlv {
	var out []tlv
	for i := 0; i+2 <= len(b); {
		hdr := binary.BigEndian.Uint16(b[i : i+2])
		typ := uint8(hdr >> 9)
		ln := int(hdr & 0x1ff)
		i += 2
		if typ == 0 {
			break
		}
		if i+ln > len(b) {
			break
		}
		out = append(out, tlv{typ: typ, body: b[i : i+ln]})
		i += ln
	}
	return out
}

func decodePortOrChassisID(subtype byte, data []byte) string {
	switch subtype {
	case 4: // MAC
		if len(data) == 6 {
			return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
				data[0], data[1], data[2], data[3], data[4], data[5])
		}
	}
	return string(data)
}

func decodeMgmtAddress(data []byte) string {
	if len(data) < 2 {
		return ""
	}
	addrLen := int(data[0])
	if addrLen < 1 || 1+addrLen > len(data) {
		return ""
	}
	subtype := data[1]
	addr := data[2 : 1+addrLen]
	if subtype == 1 && len(addr) == 4 { // IPv4
		return net.IPv4(addr[0], addr[1], addr[2], addr[3]).String()
	}
	if subtype == 2 && len(addr) == 16 { // IPv6
		return net.IP(addr).String()
	}
	return ""
}

func guessVendorFromSysDesc(s string) string {
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "cisco"):
		return "Cisco"
	case strings.Contains(low, "juniper"):
		return "Juniper"
	case strings.Contains(low, "aruba"), strings.Contains(low, "hpe"),
		strings.Contains(low, "hewlett"):
		return "HPE/Aruba"
	case strings.Contains(low, "ubnt"), strings.Contains(low, "ubiquiti"):
		return "Ubiquiti"
	case strings.Contains(low, "mikrotik"):
		return "MikroTik"
	case strings.Contains(low, "fortinet"):
		return "Fortinet"
	case strings.Contains(low, "intel"):
		return "Intel"
	case strings.Contains(low, "broadcom"):
		return "Broadcom"
	}
	return ""
}

func firstWord(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " ,;\t\n"); i > 0 {
		return s[:i]
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// ---- BPF on FreeBSD (raw /dev/bpf access, no CGO) -------------------------

// bpfDevice wraps a /dev/bpf* file descriptor configured for our purposes.
type bpfDevice struct {
	f      *os.File
	bufLen int
}

// We avoid pulling in golang.org/x/sys for now and use ioctl numbers
// computed directly. FreeBSD ioctls follow the standard BSD encoding:
//   _IOC(in/out, group, num, len) = (dir<<29) | (len<<16) | (group<<8) | num
//
// Numbers from FreeBSD's <net/bpf.h>:
//   BIOCSBLEN   = _IOWR('B',102,u_int)        set buffer length
//   BIOCGBLEN   = _IOWR('B',102,u_int)        get buffer length (same)
//   BIOCSETIF   = _IOW('B',108,struct ifreq)  bind to interface
//   BIOCIMMEDIATE = _IOW('B',112,u_int)       enable immediate mode
//   BIOCSETF    = _IOW('B',103,struct bpf_program) set filter
//   BIOCPROMISC = _IO('B',105)                promiscuous mode
//
// On FreeBSD the only stable answer to "open /dev/bpf and configure it
// from Go without CGO" is to lean on golang.org/x/net/bpf for the filter
// program assembly + raw syscall.Syscall for ioctls. We import x/net/bpf
// only — it's pure Go.
//
// To keep the code dependency-light during this initial cut, we open
// /dev/bpf, set immediate mode, and read frames *without* installing a
// filter — every frame on the interface comes through and we filter in
// userspace via the EtherType check above. Slightly wasteful but works
// and keeps us in the stdlib only.

// openBPF returns a configured bpfDevice bound to ifname.
func openBPF(ifname string) (*bpfDevice, error) {
	// Find the first usable /dev/bpf*. FreeBSD auto-clones nowadays via
	// /dev/bpf, but we walk numbered nodes for older versions too.
	candidates := []string{"/dev/bpf"}
	for i := 0; i < 32; i++ {
		candidates = append(candidates, fmt.Sprintf("/dev/bpf%d", i))
	}
	var f *os.File
	var err error
	for _, c := range candidates {
		f, err = os.OpenFile(c, os.O_RDWR, 0)
		if err == nil {
			break
		}
	}
	if f == nil {
		return nil, fmt.Errorf("could not open any /dev/bpf*: %w", err)
	}

	dev := &bpfDevice{f: f, bufLen: 32 * 1024}

	// Set buffer length (BIOCSBLEN) — we ask for 32K, kernel may round.
	if err := bpfIoctlSetUint(f, _BIOCSBLEN, uint32(dev.bufLen)); err != nil {
		f.Close()
		return nil, fmt.Errorf("BIOCSBLEN: %w", err)
	}
	// Bind to interface (BIOCSETIF) — needs an ifreq struct.
	if err := bpfIoctlSetIfReq(f, _BIOCSETIF, ifname); err != nil {
		f.Close()
		return nil, fmt.Errorf("BIOCSETIF %s: %w", ifname, err)
	}
	// Immediate mode so reads return as soon as a frame arrives.
	if err := bpfIoctlSetUint(f, _BIOCIMMEDIATE, 1); err != nil {
		f.Close()
		return nil, fmt.Errorf("BIOCIMMEDIATE: %w", err)
	}
	return dev, nil
}

func (d *bpfDevice) Close() error {
	if d.f == nil {
		return nil
	}
	err := d.f.Close()
	d.f = nil
	return err
}

// Read returns one or more ethernet frames extracted from the BPF buffer.
// FreeBSD packs multiple frames per read with a per-frame bpf_hdr prefix.
func (d *bpfDevice) Read() ([][]byte, error) {
	buf := make([]byte, d.bufLen)
	n, err := d.f.Read(buf)
	if err != nil {
		return nil, err
	}
	var out [][]byte
	off := 0
	for off < n {
		// FreeBSD bpf_hdr (sizes from <net/bpf.h>):
		//   struct timeval32 bh_tstamp  (8 bytes on 32-bit time_t,
		//                                 but FreeBSD long since uses 64-bit;
		//                                 we read it as 16 bytes to be safe
		//                                 on amd64 with timeval = 8+8)
		//   uint32 bh_caplen
		//   uint32 bh_datalen
		//   uint16 bh_hdrlen
		// FreeBSD amd64: timeval is 16 bytes (sec int64, usec long), then
		// caplen + datalen + hdrlen + 2 bytes pad → 26 bytes, aligned to
		// BPF_WORDALIGN (typically 4).
		const hdrCoreLen = 26
		if off+hdrCoreLen > n {
			break
		}
		caplen := binary.LittleEndian.Uint32(buf[off+16 : off+20])
		hdrlen := binary.LittleEndian.Uint16(buf[off+24 : off+26])
		if hdrlen == 0 || off+int(hdrlen)+int(caplen) > n {
			break
		}
		frame := make([]byte, caplen)
		copy(frame, buf[off+int(hdrlen):off+int(hdrlen)+int(caplen)])
		out = append(out, frame)
		// Advance to next, BPF-word-aligned.
		next := off + int(hdrlen) + int(caplen)
		next = (next + 3) &^ 3
		if next <= off {
			break
		}
		off = next
	}
	return out, nil
}
