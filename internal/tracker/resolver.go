package tracker

import (
	"bufio"
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// Resolver maps IP addresses to hostnames (via /etc/hosts, DHCP snooping, and async PTR DNS)
// and MAC prefixes (OUI) to hardware manufacturers.
type Resolver struct {
	enableDNS bool

	mu         sync.RWMutex
	ipToHost   map[string]string
	macToHost  map[string]string
	inFlight   map[string]bool
	lookupCh   chan string
}

// NewResolver initializes the hostname and OUI vendor resolver.
func NewResolver(enableDNS bool) *Resolver {
	r := &Resolver{
		enableDNS: enableDNS,
		ipToHost:  make(map[string]string),
		macToHost: make(map[string]string),
		inFlight:  make(map[string]bool),
		lookupCh:  make(chan string, 512),
	}
	r.loadEtcHosts()
	r.loadEtcEthers()
	return r
}

// Start runs background workers for asynchronous reverse DNS lookups.
func (r *Resolver) Start(ctx context.Context) {
	if !r.enableDNS {
		return
	}
	for i := 0; i < 4; i++ {
		go func() {
			resolver := &net.Resolver{}
			for {
				select {
				case <-ctx.Done():
					return
				case ip := <-r.lookupCh:
					lctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
					names, err := resolver.LookupAddr(lctx, ip)
					cancel()

					host := ""
					if err == nil && len(names) > 0 {
						host = strings.TrimSuffix(names[0], ".")
					}

					r.mu.Lock()
					r.ipToHost[ip] = host
					delete(r.inFlight, ip)
					r.mu.Unlock()
				}
			}
		}()
	}
}

// RecordDHCPHost associates a MAC and optional IP with a snooped DHCP Option 12 hostname.
func (r *Resolver) RecordDHCPHost(mac, ip, hostname string) {
	if hostname == "" {
		return
	}
	r.mu.Lock()
	if mac != "" {
		r.macToHost[strings.ToLower(mac)] = hostname
	}
	if ip != "" {
		r.ipToHost[ip] = hostname
	}
	r.mu.Unlock()
}

// LookupHost returns the best known hostname for an IP/MAC and schedules async DNS if unknown.
func (r *Resolver) LookupHost(ip, mac string) string {
	r.mu.RLock()
	if mac != "" {
		if h, ok := r.macToHost[strings.ToLower(mac)]; ok && h != "" {
			r.mu.RUnlock()
			return h
		}
	}
	if ip != "" {
		if h, ok := r.ipToHost[ip]; ok {
			r.mu.RUnlock()
			return h
		}
	}
	r.mu.RUnlock()

	if r.enableDNS && ip != "" {
		r.mu.Lock()
		if _, known := r.ipToHost[ip]; !known && !r.inFlight[ip] {
			r.inFlight[ip] = true
			select {
			case r.lookupCh <- ip:
			default:
				delete(r.inFlight, ip)
			}
		}
		r.mu.Unlock()
	}
	return ""
}

// LookupVendor returns a manufacturer label from a MAC address's 24-bit OUI prefix.
func LookupVendor(mac string) string {
	mac = strings.ToLower(strings.TrimSpace(mac))
	if len(mac) < 8 {
		return ""
	}
	prefix := mac[:8]
	if v, ok := ouiTable[prefix]; ok {
		return v
	}
	// Locally administered bit check (2nd hex char has bit 1 set: 2, 6, a, e)
	if len(mac) >= 2 {
		switch mac[1] {
		case '2', '6', 'a', 'e':
			return "Private / Randomized MAC"
		}
	}
	return ""
}

func (r *Resolver) loadEtcHosts() {
	f, err := os.Open("/etc/hosts")
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			ip := fields[0]
			host := fields[1]
			if ip != "127.0.0.1" && ip != "::1" {
				r.ipToHost[ip] = host
			}
		}
	}
}

func (r *Resolver) loadEtcEthers() {
	f, err := os.Open("/etc/ethers")
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			r.macToHost[strings.ToLower(fields[0])] = fields[1]
		}
	}
}

// Compact curated OUI vendor table covering common LAN, workstation, server, IoT, and networking gear.
var ouiTable = map[string]string{
	"a4:83:e7": "Apple",
	"3c:22:fb": "Apple",
	"ac:bc:32": "Apple",
	"f0:18:98": "Apple",
	"d0:03:4b": "Apple",
	"bc:92:6b": "Apple",
	"00:11:32": "Synology",
	"90:09:d0": "Synology",
	"52:54:00": "QEMU / KVM",
	"00:0c:29": "VMware",
	"00:50:56": "VMware",
	"08:00:27": "VirtualBox",
	"00:15:5d": "Microsoft Hyper-V",
	"d8:bb:c1": "Intel",
	"00:1b:21": "Intel",
	"a0:36:9f": "Intel",
	"3c:fd:fe": "Intel",
	"e4:5f:01": "Raspberry Pi",
	"b8:27:eb": "Raspberry Pi",
	"dc:a6:32": "Raspberry Pi",
	"28:cd:c1": "Raspberry Pi",
	"00:25:90": "Supermicro",
	"ac:1f:6b": "Supermicro",
	"2c:f0:5d": "MSI",
	"74:d4:35": "Google / Pixel",
	"f4:f5:d8": "Google",
	"78:8a:20": "Ubiquiti",
	"fc:ec:da": "Ubiquiti",
	"24:5a:4c": "Ubiquiti",
	"e0:63:da": "Ubiquiti",
	"b4:fb:e4": "Ubiquiti",
	"d4:ca:6d": "MikroTik",
	"cc:2d:e0": "MikroTik",
	"48:a9:8a": "MikroTik",
	"00:1a:a0": "Dell",
	"f8:bc:12": "Dell",
	"b0:83:fe": "Dell",
	"3c:d9:2b": "HP Enterprise",
	"94:57:a5": "HP Enterprise",
	"00:17:88": "Philips Hue",
	"ec:fa:bc": "Espressif IoT",
	"24:6f:28": "Espressif IoT",
	"30:ae:a4": "Espressif IoT",
	"50:02:91": "Espressif IoT",
	"00:04:4b": "NVIDIA",
	"48:b0:2d": "NVIDIA",
	"18:b4:30": "Nest / Google",
	"c0:56:27": "Belkin / Linksys",
	"14:cc:20": "TP-Link",
	"50:c7:bf": "TP-Link",
	"b0:be:76": "TP-Link",
	"00:1e:58": "D-Link",
	"2c:30:33": "Netgear",
	"a0:40:a0": "Netgear",
	"00:0e:c6": "ASIX Electronics",
	"00:e0:4c": "Realtek",
	"1c:1b:0d": "Gigabyte",
	"04:d9:f5": "ASUS",
	"2c:fd:a1": "ASUS",
	"70:85:c2": "ASRock",
	"8c:ae:4c": "Lenovo",
	"54:e1:ad": "Lenovo",
	"c8:69:cd": "Samsung",
	"34:23:ba": "Samsung",
	"00:1f:c6": "Sony",
	"dc:a9:04": "Apple",
}
