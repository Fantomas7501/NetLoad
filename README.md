# NetLoad

**NetLoad** is a lightweight, zero-external-dependency Linux network monitor built in Go that tracks local LAN devices across **802.1Q / 802.1ad (QinQ) VLANs**, separates **Internet upload vs. download** from local LAN traffic, stores high-resolution **SQLite historical traces**, and serves an embedded interactive **Web GUI**.

## Key Features

- **Native Linux `AF_PACKET` Capture + Full VLAN Support**
  - Captures raw Ethernet frames directly from Linux NICs without requiring `libpcap-dev`.
  - Enables `SOL_PACKET` `PACKET_AUXDATA` to preserve **hardware-offloaded 802.1Q VLAN tags** stripped by modern Linux NIC drivers, alongside in-band `0x8100` / `0x88a8` QinQ headers and Linux VLAN sub-interfaces (`/proc/net/vlan/config`).
  - Supports multi-interface monitoring (`--iface eth0,eth1`, `--iface auto`, `--iface all`), switch SPAN/mirror ports, and `.pcap` file replay (`--pcap`).
- **True Internet vs. Local LAN Classification (Upload / Download Split)**
  - Automatically separates **Internet Download** (`public → local`), **Internet Upload** (`local → public`), and **Local LAN** (`local → local`, excluded from Internet leaderboards so local NAS backups never skew Internet rankings).
  - Supports custom local subnets (`--local-cidr`, e.g. routed public IPv6 LAN prefixes) and gateway MAC auto-detection (`--identity auto|mac-vlan|ip-vlan`).
- **Device Identification**
  - Passive DHCP Option 12 hostname snooping, `/etc/hosts`, `/etc/ethers`, async reverse DNS (PTR), built-in MAC OUI vendor lookup, and editable custom device aliases & notes.
- **Persistent Historical Activity Traces (SQLite WAL)**
  - Stores 10-second raw samples (default 48h retention) + automatic 5-minute rollups (default 30d retention) + top remote Internet destinations per device.
  - Export any asset's historical trace to **CSV** or **JSON**.
- **Graphical Web GUI (Realtime & Cumulative Views)**
  - Embedded directly into the single Linux binary (`//go:embed`) — works completely offline with zero CDN dependencies.
  - **Realtime View (`#/realtime`)**: Live SSE throughput ticker, split/overlay Download vs. Upload timeline, clickable VLAN breakdown, multi-column sortable asset table with inline 30s sparklines, per-asset historical trace drawer (`Rate` & `Cumulative` modes), and multi-asset trace comparison overlay.
  - **Cumulative View (`#/cumulative`)**: Monotonic cumulative Internet volume over time (`Curves`, `Stacked`, and `Top Assets` growth trajectories), projected daily burn rate, per-interval volume histogram, VLAN cumulative share breakdown, sortable device contribution leaderboard with `% Network Share` and growth curves, and CSV/JSON export (`15m` to `30d` and `All Time`).

---

## Requirements & Build

Only Go 1.24+ and `libsqlite3-dev` (standard on Debian/Ubuntu/Fedora/Arch) are needed to compile:

```bash
# Debian / Ubuntu
sudo apt-get install -y gcc libsqlite3-dev

# Build binary
make build
```

## Install Packages

### Build Packages Locally
```bash
# Builds dist/netload_<version>_<arch>.deb, dist/netload-<version>-linux-<arch>.tar.gz, and SHA256SUMS
make package
# Or specify a custom version:
VERSION=1.0.0 make package
```

### Option A: Debian / Ubuntu (`.deb`)
```bash
sudo apt install ./dist/netload_1.0.0_amd64.deb
sudo systemctl enable --now netload
```
The `.deb` package installs `/usr/bin/netload` (with `CAP_NET_RAW` + `CAP_NET_ADMIN` capabilities), `/etc/netload/netload.json` (preserved across upgrades), and `/lib/systemd/system/netload.service`.

### Option B: Any Linux Distro (`.tar.gz` Installer)
```bash
tar xzf dist/netload-1.0.0-linux-amd64.tar.gz
cd netload-1.0.0-linux-amd64
sudo ./install.sh --enable
```
Use `sudo ./uninstall.sh` (or `--purge` to also remove `/etc/netload` and `/var/lib/netload`) to uninstall cleanly.

## Quick Start

### 1. Demo Mode (no root required)
Explore the Web GUI immediately with realistic simulated multi-VLAN traffic and 24h seeded history:

```bash
./bin/netload --demo --db ./netload-demo.db --listen 127.0.0.1:8080
```

Then open `http://127.0.0.1:8080`.

### 2. Live Capture on Linux (Non-Root via Capabilities)
Grant only `CAP_NET_RAW` and `CAP_NET_ADMIN` so NetLoad does not need full root:

```bash
sudo setcap cap_net_raw,cap_net_admin=eip ./bin/netload
./bin/netload --iface eth0 --listen 0.0.0.0:8080 --db ./netload.db
```

Monitor a switch SPAN/mirror trunk carrying multiple VLANs, or multiple Linux VLAN sub-interfaces:

```bash
./bin/netload --iface eth0 --promisc=true --config deploy/netload.example.json
# or multiple interfaces:
./bin/netload --iface eth0.10,eth0.20,eth0.30 --listen 0.0.0.0:8080
```

### 3. Offline PCAP Analysis
```bash
./bin/netload --pcap /path/to/capture.pcap --db ./pcap-analysis.db --listen 127.0.0.1:8080
```

### 4. Systemd Deployment
```bash
sudo mkdir -p /etc/netload
sudo cp deploy/netload.example.json /etc/netload/netload.json
sudo make install
sudo systemctl enable --now netload
```

---

## CLI Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--config` | `""` | Path to JSON config file (see `deploy/netload.example.json`) |
| `--iface` | `auto` | Comma-separated interfaces, `auto`, or `all` |
| `--listen` | `0.0.0.0:8080` | Web GUI & REST API listen address |
| `--db` | `./netload.db` | SQLite database file for historical traces |
| `--local-cidr` | RFC1918 + ULA | Additional comma-separated local CIDRs |
| `--gateway-mac` | `""` | Gateway MACs that force IP-based attribution on L3 hops |
| `--identity` | `auto` | Asset identity key: `auto`, `mac-vlan`, or `ip-vlan` |
| `--promisc` | `true` | Enable promiscuous mode on monitored NICs |
| `--flush-sec` | `10` | Sample bucket & SQLite flush interval in seconds |
| `--raw-retention-hours` | `48` | Retention window for high-resolution samples |
| `--rollup-retention-days` | `30` | Retention window for 5-minute rollup traces |
| `--dns` | `true` | Enable async reverse DNS resolution |
| `--pcap` | `""` | Replay a `.pcap` file instead of live capture |
| `--demo` | `false` | Run simulated multi-VLAN traffic |

## REST API

- `GET /api/overview?range=1h&vlan=` — Aggregate Internet totals, live rates, top downloader/uploader, and per-VLAN summaries.
- `GET /api/assets?range=1h&vlan=&search=&sort=total_bytes&dir=desc&activity=all` — Sortable/filterable asset list.
- `GET /api/assets/{id}?range=24h` — Single asset metadata, historical trace, and top Internet destinations.
- `PATCH /api/assets/{id}` — Update `custom_name` and `notes`.
- `GET /api/assets/{id}/export?range=24h&format=csv|json` — Export asset historical trace.
- `GET /api/trace?range=1h&vlan=` — Aggregate or VLAN-scoped historical time series (includes running cumulative byte sums).
- `GET /api/cumulative?range=24h&vlan=&sort=cum_total&dir=desc&metric=total` — Cumulative volume timeline, top-asset cumulative curves, per-VLAN shares, and device contribution leaderboard (`range=all` supported).
- `GET /api/cumulative/export?range=24h&vlan=&format=csv|json` — Export cumulative timeline.
- `GET /api/compare?ids=id1,id2&range=6h` — Multi-asset comparative traces.
- `GET /api/vlans?range=1h` & `PUT /api/vlans/{id}` — View and label VLANs.
- `GET /api/stream` — Server-Sent Events (SSE) 1-second live telemetry ticks.
