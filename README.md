# pfsense-meshview

A passive multi-protocol network discovery daemon and pfSense dashboard widget. Discovers every device on your LAN using 6 independent protocols, correlates them by MAC address, maps them to physical switch ports via SNMP, and renders an honest ASCII topology directly in the pfSense dashboard.

Built as a single static Go binary with zero runtime dependencies. No CGO, no libpcap, no external SNMP libraries. Cross-compiles from Mac/Linux for FreeBSD (pfSense).

## What it looks like

The dashboard widget shows:

- **Status strip** — device count, active sources (N/6), new today, stale
- **Source filter pills** — click to filter by protocol (ssdp · 12, mdns · 18, lldp · 3, tr064 · 7, dhcp · 27, snmp · 25)
- **ASCII topology** — real physical network map with per-switch-port device placement
- **Collapsible device cards** — click `+` to expand inline evidence panel showing field provenance (which protocol contributed each fact) and time-ordered observation log
- **Wrench config panel** — JSON editor to modify daemon config, validate, save, and restart without SSH

## Discovery protocols

| Protocol | Type | What it finds |
|----------|------|---------------|
| **SSDP** | Passive (UDP 1900 multicast) | UPnP devices: Sonos, FRITZ, Roku, Hue, smart TVs |
| **mDNS** | Passive (UDP 5353 multicast) | Bonjour/Avahi: Apple devices, printers, HomeKit, Chromecast |
| **LLDP** | Passive (raw BPF, EtherType 0x88cc) | Managed switches, APs, routers — hostname, model, capabilities |
| **TR-064** | Active (SOAP over HTTP) | FRITZ!Box host lists, firmware, mesh role. Multi-endpoint for dual-WAN |
| **DHCP** | Polling (Kea CSV or ISC dhcpd leases) | MAC + hostname for every device that ever leased an IP |
| **SNMP** | Active (SNMPv2c, BRIDGE-MIB) | Per-switch-port MAC-to-device mapping. Cisco per-VLAN community indexing |

All sources feed a single device store. Devices seen by multiple protocols are merged by IP. The widget shows which protocols contributed each field.

## Architecture

```
[ pfSense LAN ]
      │
      │ UDP 1900 (SSDP), UDP 5353 (mDNS), EtherType 0x88cc (LLDP)
      ▼
┌──────────────────────────────┐      ┌──────────────────────┐
│  meshview daemon (Go)        │ ◄────│  meshview_proxy.php  │
│  /usr/local/sbin/meshview    │ HTTP │  (pfSense auth gate) │
│  127.0.0.1:8088              │      └──────────────────────┘
│                              │                ▲
│  Listeners:                  │                │
│    ssdp, mdns, lldp (passive)│                │
│    tr064, dhcp, snmp (active)│      ┌──────────────────────┐
│                              │      │  Dashboard widget    │
│  Store: in-memory + periodic │      │  (PHP + vanilla JS)  │
│    JSON snapshot to disk     │      └──────────────────────┘
└──────────────────────────────┘
```

The widget talks through `meshview_proxy.php` which inherits pfSense's session auth. The daemon API stays bound to localhost.

## Install

### From a release tarball

```bash
scp pfsense-meshview-0.4.1.tar.gz root@pfsense.lan:/tmp/
ssh root@pfsense.lan
cd /tmp && tar xzf pfsense-meshview-0.4.1.tar.gz
cd pfsense-meshview-0.4.1
./scripts/install.sh
service meshview start
```

Add the widget: **Status → Dashboard → "+" → "LAN Mesh & Devices"**.

### Build from source

Requires Go 1.22+ on your build machine (Mac, Linux, etc.):

```bash
git clone https://github.com/gianrisa/pfsense-meshview.git
cd pfsense-meshview
make freebsd    # cross-compile for pfSense (FreeBSD/amd64)
make tarball    # bundle binary + widget + scripts into release tarball
```

Output: `dist/pfsense-meshview-0.4.1.tar.gz`

## Configuration

Edit via the dashboard widget's **wrench panel** (⚙ on the widget header) — includes a full JSON editor that validates syntax, saves to disk, and restarts the daemon.

Or edit directly at `/usr/local/etc/meshview/meshview.conf`:

```json
{
  "verbose": false,
  "api": { "listen": "127.0.0.1:8088" },
  "capture": { "interface": "bridge0" },
  "ssdp": { "dedup_secs": 60 },
  "mdns": { "enabled": true, "dedup_secs": 60 },
  "lldp": { "enabled": true, "interface": "", "dedup_secs": 60 },
  "dhcp": { "enabled": true, "path": "", "interval_secs": 30 },
  "tr064": {
    "enabled": true,
    "interval_secs": 60,
    "base_url": "http://192.168.2.1:49000",
    "username": "meshview",
    "password": "secret",
    "endpoints": [
      {
        "name": "fritz-6860",
        "base_url": "http://192.168.3.1:49000",
        "username": "meshview",
        "password": "secret"
      }
    ]
  },
  "snmp": {
    "enabled": true,
    "interval_secs": 60,
    "switches": [
      { "name": "S2960L", "host": "192.168.10.2", "community": "meshview", "vlans": [1] },
      { "name": "S2960L16", "host": "192.168.10.3", "community": "meshview", "vlans": [1, 110, 120, 130] }
    ]
  },
  "store": {
    "stale_after_secs": 1800,
    "max_devices": 4096,
    "persist_path": "/var/db/meshview/state.json",
    "persist_interval_secs": 60
  }
}
```

### Key config notes

- **`capture.interface`** — your LAN bridge (e.g. `bridge0`). Used by SSDP, mDNS, and LLDP.
- **TR-064** — supports multiple FRITZ endpoints for multi-WAN. Singleton fields and `endpoints[]` are merged (backward compatible).
- **SNMP** — Cisco per-VLAN community indexing via the `vlans` array. Walks `community@N` for each.
- **DHCP** — autodetects Kea (pfSense 2.8+) or ISC dhcpd. Content-sniffed, not extension-based.
- **Store persistence** — JSON snapshots every 60s. `first_seen` survives daemon restarts.

## Files installed

| Path | Purpose |
|------|---------|
| `/usr/local/sbin/meshview` | Daemon binary |
| `/usr/local/etc/meshview/meshview.conf` | JSON configuration |
| `/usr/local/etc/rc.d/meshview` | FreeBSD rc.d service script |
| `/usr/local/www/widgets/widgets/meshview.widget.php` | Dashboard widget |
| `/usr/local/www/widgets/widgets/meshview_proxy.php` | Auth-gated API proxy |
| `/usr/local/www/widgets/include/meshview.inc` | Widget metadata |
| `/var/db/meshview/state.json` | Persisted device state |
| `/var/log/meshview.log` | Daemon log |

## API

Localhost only (`127.0.0.1:8088`), accessed through the proxy:

| Endpoint | Description |
|----------|-------------|
| `GET /api/health` | Status, device count, uptime |
| `GET /api/devices` | Full device list with sources, switch_port, timestamps |
| `GET /api/devices/<ip>` | Device detail with evidence trail |

## Technical details

- **LLDP** uses raw `/dev/bpf` on FreeBSD — hand-computed ioctl numbers verified against kernel headers
- **SNMP** is a from-scratch SNMPv2c implementation (~350 lines of BER encoding/decoding)
- **TR-064** implements HTTP Digest auth (RFC 2617) from scratch, verified against reference test vectors
- **mDNS** decodes DNS with full name-pointer compression, maps service types to vendor hints
- **DHCP/Kea** uses `LazyQuotes` to handle pfSense's bare-JSON-in-CSV quirk

## Uninstall

```bash
./scripts/uninstall.sh    # preserves config
```

## License

MIT — see [LICENSE](LICENSE).
