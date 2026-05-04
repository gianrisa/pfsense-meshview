// Package tr064 implements a minimal SOAP client for AVM FRITZ!Box's
// TR-064 / IGD interface. We use it for active enrichment: when SSDP
// tells us a FRITZ device exists at an IP, we ask the device itself for
// its host list, mesh role, and link rates.
//
// We don't implement the full TR-064 spec — just the calls we need:
//   - DeviceInfo:1#GetInfo   (firmware, model, serial, uptime)
//   - Hosts:1#GetHostNumberOfEntries  + GetGenericHostEntry  (LAN devices)
//   - Hosts:1#X_AVM-DE_GetMeshListPath  (FRITZ-specific: mesh topology)
//
// Auth: TR-064 uses HTTP Digest. We do it by hand because the Go stdlib
// doesn't ship a digest client. ~30 lines of code.
package tr064

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gianrisa/pfsense-meshview/internal/store"
)

// Options configures the poller.
type Options struct {
	// Name is a human-readable label for this endpoint, used in logs
	// and evidence so multiple polled FRITZ devices can be told apart.
	Name string

	// BaseURL is the FRITZ!Box base URL, e.g. "http://192.168.10.1:49000".
	// Discovered automatically from SSDP LOCATION headers if empty.
	BaseURL string
	// Username / Password for digest auth. Most FRITZ endpoints we use
	// require auth.
	Username string
	Password string
	// PollInterval — how often to refresh. Default 60s.
	PollInterval time.Duration
	Verbose      bool
}

// Poller does periodic active polling against a FRITZ device.
type Poller struct {
	opts Options
	st   *store.Store
	hc   *http.Client
}

// New constructs a Poller.
func New(o Options, st *store.Store) *Poller {
	if o.PollInterval <= 0 {
		o.PollInterval = 60 * time.Second
	}
	return &Poller{
		opts: o,
		st:   st,
		hc: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		},
	}
}

// label returns a short string identifying this endpoint for logs.
// Falls back to the host portion of the URL if Name is empty.
func (p *Poller) label() string {
	if p.opts.Name != "" {
		return p.opts.Name
	}
	return extractHost(p.opts.BaseURL)
}

// Run blocks until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) error {
	if p.opts.BaseURL == "" {
		log.Printf("tr064: no base URL configured; will discover from SSDP")
		// We could watch the store for AVM gateway entries and pick one.
		// For v0.2 simplicity, require explicit config.
		return nil
	}
	if p.opts.Username == "" {
		log.Printf("tr064[%s]: no credentials; running anonymously (limited data)",
			p.label())
	}
	log.Printf("tr064[%s]: polling %s every %s",
		p.label(), p.opts.BaseURL, p.opts.PollInterval)

	// One immediate poll, then on the ticker.
	p.poll(ctx)
	t := time.NewTicker(p.opts.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			p.poll(ctx)
		}
	}
}

func (p *Poller) poll(ctx context.Context) {
	// 1) Device info → upsert the FRITZ!Box itself.
	if info, err := p.deviceInfo(ctx); err != nil {
		if p.opts.Verbose {
			log.Printf("tr064[%s]: deviceInfo: %v", p.label(), err)
		}
	} else {
		gwIP := extractHost(p.opts.BaseURL)
		p.st.Upsert(store.Update{
			IP:       gwIP,
			Vendor:   "AVM",
			Model:    info.ModelName,
			Firmware: info.SoftwareVersion,
			Hostname: info.NewName, // some firmwares populate this
			Role:     "gateway",
			Source:   store.SourceTR064,
			Evidence: []store.Evidence{{
				Source: store.SourceTR064,
				Field:  "tr064." + p.label() + ".DeviceInfo",
				Value:  fmt.Sprintf("%s %s sn=%s", info.ModelName, info.SoftwareVersion, info.SerialNumber),
				SeenAt: time.Now(),
			}},
		})
	}

	// 2) Host list → upsert every device the FRITZ knows about on the LAN.
	if hosts, err := p.hostList(ctx); err != nil {
		if p.opts.Verbose {
			log.Printf("tr064[%s]: hostList: %v", p.label(), err)
		}
	} else {
		now := time.Now()
		for _, h := range hosts {
			if h.IPAddress == "" {
				continue
			}
			p.st.Upsert(store.Update{
				IP:       h.IPAddress,
				MAC:      strings.ToLower(h.MACAddress),
				Hostname: h.HostName,
				Source:   store.SourceTR064,
				Evidence: []store.Evidence{{
					Source: store.SourceTR064,
					Field:  "tr064." + p.label() + ".Hosts",
					Value:  fmt.Sprintf("iface=%s active=%v", h.InterfaceType, h.Active),
					SeenAt: now,
				}},
			})
		}
		if p.opts.Verbose {
			log.Printf("tr064[%s]: refreshed %d hosts", p.label(), len(hosts))
		}
	}
}

// ---- Endpoint shapes ------------------------------------------------------

// DeviceInfoResp is the slice of GetInfo we care about.
type DeviceInfoResp struct {
	ModelName       string
	SerialNumber    string
	SoftwareVersion string
	NewName         string // some firmwares
	UpTime          int
}

// Host is one entry from GetGenericHostEntry.
type Host struct {
	IPAddress     string
	MACAddress    string
	HostName      string
	InterfaceType string // "Ethernet", "802.11", etc.
	Active        bool
}

// ---- SOAP plumbing --------------------------------------------------------

const soapEnvelope = `<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"
            s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">
<s:Body>%s</s:Body></s:Envelope>`

func (p *Poller) soapCall(ctx context.Context, controlPath, serviceType, action, args string) ([]byte, error) {
	body := fmt.Sprintf(soapEnvelope,
		fmt.Sprintf(`<u:%s xmlns:u="%s">%s</u:%s>`, action, serviceType, args, action))

	url := strings.TrimRight(p.opts.BaseURL, "/") + controlPath

	doRequest := func(authHeader string) (*http.Response, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader([]byte(body)))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
		req.Header.Set("SOAPAction", fmt.Sprintf(`"%s#%s"`, serviceType, action))
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		resp, err := p.hc.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b, nil
	}

	// First attempt: no auth.
	resp, b, err := doRequest("")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet(b))
		}
		return b, nil
	}

	// 401 → digest auth.
	if p.opts.Username == "" {
		return nil, fmt.Errorf("HTTP 401: credentials required")
	}
	chal := parseDigestChallenge(resp.Header.Get("WWW-Authenticate"))
	if chal == nil {
		return nil, fmt.Errorf("no digest challenge")
	}
	authHdr := buildDigestAuth(chal, p.opts.Username, p.opts.Password, "POST", controlPath)
	_, b, err = doRequest(authHdr)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// ---- Specific calls -------------------------------------------------------

func (p *Poller) deviceInfo(ctx context.Context) (*DeviceInfoResp, error) {
	b, err := p.soapCall(ctx, "/upnp/control/deviceinfo",
		"urn:dslforum-org:service:DeviceInfo:1", "GetInfo", "")
	if err != nil {
		return nil, err
	}
	var env struct {
		Body struct {
			Resp struct {
				ModelName       string `xml:"NewModelName"`
				SerialNumber    string `xml:"NewSerialNumber"`
				SoftwareVersion string `xml:"NewSoftwareVersion"`
				UpTime          int    `xml:"NewUpTime"`
			} `xml:"GetInfoResponse"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(b, &env); err != nil {
		return nil, fmt.Errorf("parse: %w (%s)", err, snippet(b))
	}
	return &DeviceInfoResp{
		ModelName:       env.Body.Resp.ModelName,
		SerialNumber:    env.Body.Resp.SerialNumber,
		SoftwareVersion: env.Body.Resp.SoftwareVersion,
		UpTime:          env.Body.Resp.UpTime,
	}, nil
}

func (p *Poller) hostList(ctx context.Context) ([]Host, error) {
	// First, count.
	b, err := p.soapCall(ctx, "/upnp/control/hosts",
		"urn:dslforum-org:service:Hosts:1", "GetHostNumberOfEntries", "")
	if err != nil {
		return nil, err
	}
	var countEnv struct {
		Body struct {
			Resp struct {
				HostNumberOfEntries int `xml:"NewHostNumberOfEntries"`
			} `xml:"GetHostNumberOfEntriesResponse"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(b, &countEnv); err != nil {
		return nil, fmt.Errorf("count parse: %w", err)
	}
	n := countEnv.Body.Resp.HostNumberOfEntries

	hosts := make([]Host, 0, n)
	for i := 0; i < n; i++ {
		args := fmt.Sprintf(`<NewIndex>%d</NewIndex>`, i)
		b, err := p.soapCall(ctx, "/upnp/control/hosts",
			"urn:dslforum-org:service:Hosts:1", "GetGenericHostEntry", args)
		if err != nil {
			if p.opts.Verbose {
				log.Printf("tr064[%s]: host %d: %v", p.label(), i, err)
			}
			continue
		}
		var env struct {
			Body struct {
				Resp struct {
					IPAddress     string `xml:"NewIPAddress"`
					MACAddress    string `xml:"NewMACAddress"`
					HostName      string `xml:"NewHostName"`
					InterfaceType string `xml:"NewInterfaceType"`
					Active        string `xml:"NewActive"`
				} `xml:"GetGenericHostEntryResponse"`
			} `xml:"Body"`
		}
		if err := xml.Unmarshal(b, &env); err != nil {
			continue
		}
		hosts = append(hosts, Host{
			IPAddress:     env.Body.Resp.IPAddress,
			MACAddress:    env.Body.Resp.MACAddress,
			HostName:      env.Body.Resp.HostName,
			InterfaceType: env.Body.Resp.InterfaceType,
			Active:        env.Body.Resp.Active == "1",
		})
	}
	return hosts, nil
}

// ---- HTTP digest helpers --------------------------------------------------

type digestChallenge struct {
	realm, nonce, qop, opaque, algorithm string
}

func parseDigestChallenge(h string) *digestChallenge {
	if !strings.HasPrefix(strings.ToLower(h), "digest ") {
		return nil
	}
	c := &digestChallenge{}
	for _, kv := range splitDigestFields(h[7:]) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"`)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "realm":
			c.realm = v
		case "nonce":
			c.nonce = v
		case "qop":
			c.qop = v
		case "opaque":
			c.opaque = v
		case "algorithm":
			c.algorithm = v
		}
	}
	if c.realm == "" || c.nonce == "" {
		return nil
	}
	return c
}

// splitDigestFields handles commas inside quoted values correctly.
func splitDigestFields(s string) []string {
	var out []string
	inq := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inq = !inq
		case ',':
			if !inq {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func md5hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func buildDigestAuth(c *digestChallenge, user, pass, method, uri string) string {
	cnonce := randHex(8)
	nc := "00000001"
	ha1 := md5hex(user + ":" + c.realm + ":" + pass)
	ha2 := md5hex(method + ":" + uri)

	var resp string
	if c.qop != "" {
		// Use first qop token
		qop := strings.Split(c.qop, ",")[0]
		qop = strings.TrimSpace(qop)
		resp = md5hex(strings.Join([]string{
			ha1, c.nonce, nc, cnonce, qop, ha2,
		}, ":"))
		out := fmt.Sprintf(
			`Digest username="%s", realm="%s", nonce="%s", uri="%s", qop=%s, nc=%s, cnonce="%s", response="%s"`,
			user, c.realm, c.nonce, uri, qop, nc, cnonce, resp)
		if c.opaque != "" {
			out += fmt.Sprintf(`, opaque="%s"`, c.opaque)
		}
		return out
	}
	// Legacy (no qop)
	resp = md5hex(ha1 + ":" + c.nonce + ":" + ha2)
	out := fmt.Sprintf(
		`Digest username="%s", realm="%s", nonce="%s", uri="%s", response="%s"`,
		user, c.realm, c.nonce, uri, resp)
	if c.opaque != "" {
		out += fmt.Sprintf(`, opaque="%s"`, c.opaque)
	}
	return out
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- misc -----------------------------------------------------------------

func extractHost(rawURL string) string {
	// "http://192.168.10.1:49000" → "192.168.10.1"
	s := strings.TrimPrefix(rawURL, "http://")
	s = strings.TrimPrefix(s, "https://")
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[:i]
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		return s[:i]
	}
	return s
}

func snippet(b []byte) string {
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}
