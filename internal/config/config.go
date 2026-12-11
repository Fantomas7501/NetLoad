package config

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// VLANLabel maps a VLAN ID to a human-friendly name and display color.
type VLANLabel struct {
	ID          uint16 `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Color       string `json:"color,omitempty"`
}

// Config holds all runtime settings for NetLoad.
type Config struct {
	Interfaces       []string    `json:"interfaces"`
	ListenAddr       string      `json:"listen_addr"`
	DBPath           string      `json:"db_path"`
	LocalCIDRs       []string    `json:"local_cidrs"`
	GatewayMACs      []string    `json:"gateway_macs"`
	IdentityMode     string      `json:"identity_mode"` // "auto", "mac-vlan", "ip-vlan"
	Promiscuous      bool        `json:"promiscuous"`
	FlushIntervalSec int         `json:"flush_interval_sec"`
	RawRetentionHrs  int         `json:"raw_retention_hours"`
	RollupRetDays    int         `json:"rollup_retention_days"`
	EnableDNS        bool        `json:"enable_dns"`
	VLANs            []VLANLabel `json:"vlans"`

	// Offline/test sources
	PcapFile    string `json:"pcap_file,omitempty"`
	DemoMode    bool   `json:"demo_mode,omitempty"`
	ConfigFile  string `json:"-"`
	ShowVersion bool   `json:"-"`
}

// DefaultConfig returns sensible defaults for a Linux host or gateway.
func DefaultConfig() *Config {
	return &Config{
		Interfaces:       []string{"auto"},
		ListenAddr:       "0.0.0.0:8080",
		DBPath:           "./netload.db",
		LocalCIDRs:       DefaultLocalCIDRs(),
		IdentityMode:     "auto",
		Promiscuous:      true,
		FlushIntervalSec: 10,
		RawRetentionHrs:  48,
		RollupRetDays:    30,
		EnableDNS:        true,
	}
}

// DefaultLocalCIDRs returns RFC1918, link-local, loopback, multicast, and IPv6 ULA/LLA prefixes.
func DefaultLocalCIDRs() []string {
	return []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"100.64.0.0/10",   // CGNAT / Tailscale / WireGuard
		"169.254.0.0/16",  // IPv4 link-local
		"127.0.0.0/8",     // IPv4 loopback
		"224.0.0.0/4",     // IPv4 multicast
		"240.0.0.0/4",     // Reserved / broadcast
		"fc00::/7",        // IPv6 ULA
		"fe80::/10",       // IPv6 link-local
		"::1/128",         // IPv6 loopback
		"ff00::/8",        // IPv6 multicast
	}
}

// ParseFlags parses CLI flags and optionally loads a JSON config file.
func ParseFlags(args []string) (*Config, error) {
	cfg := DefaultConfig()

	fs := flag.NewFlagSet("netload", flag.ContinueOnError)
	var configPath string
	var ifacesCSV string
	var extraLocalCIDRs string
	var gatewayMACsCSV string

	fs.StringVar(&configPath, "config", "", "Path to JSON configuration file")
	fs.StringVar(&ifacesCSV, "iface", "", "Comma-separated network interfaces to monitor (or 'auto' / 'all')")
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address for Web GUI & API")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path for historical traces")
	fs.StringVar(&extraLocalCIDRs, "local-cidr", "", "Comma-separated additional local CIDRs (e.g. public IPv6 LAN prefix)")
	fs.StringVar(&gatewayMACsCSV, "gateway-mac", "", "Comma-separated router/gateway MAC addresses (forces IP attribution when seen)")
	fs.StringVar(&cfg.IdentityMode, "identity", cfg.IdentityMode, "Device identity mode: auto, mac-vlan, or ip-vlan")
	fs.BoolVar(&cfg.Promiscuous, "promisc", cfg.Promiscuous, "Enable promiscuous mode on monitored interfaces")
	fs.IntVar(&cfg.FlushIntervalSec, "flush-sec", cfg.FlushIntervalSec, "Database flush & sample resolution in seconds (default 10)")
	fs.IntVar(&cfg.RawRetentionHrs, "raw-retention-hours", cfg.RawRetentionHrs, "Retention period in hours for high-resolution samples")
	fs.IntVar(&cfg.RollupRetDays, "rollup-retention-days", cfg.RollupRetDays, "Retention period in days for 5-minute rollups")
	fs.BoolVar(&cfg.EnableDNS, "dns", cfg.EnableDNS, "Enable async reverse DNS lookups for local devices and remote endpoints")
	fs.StringVar(&cfg.PcapFile, "pcap", "", "Replay a .pcap file instead of live interface capture")
	fs.BoolVar(&cfg.DemoMode, "demo", false, "Run with realistic multi-VLAN simulated traffic for testing/demo")
	fs.BoolVar(&cfg.ShowVersion, "version", false, "Print version information and exit")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if cfg.ShowVersion {
		return cfg, nil
	}

	// Track which flags were explicitly set on the CLI so they override config file values.
	setFlags := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		setFlags[f.Name] = true
	})

	if configPath != "" {
		cfg.ConfigFile = configPath
		fileCfg := DefaultConfig()
		data, err := os.ReadFile(configPath)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", configPath, err)
		}
		if err := json.Unmarshal(data, fileCfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", configPath, err)
		}
		// Merge file config under CLI overrides
		if !setFlags["iface"] && len(fileCfg.Interfaces) > 0 {
			cfg.Interfaces = fileCfg.Interfaces
		}
		if !setFlags["listen"] && fileCfg.ListenAddr != "" {
			cfg.ListenAddr = fileCfg.ListenAddr
		}
		if !setFlags["db"] && fileCfg.DBPath != "" {
			cfg.DBPath = fileCfg.DBPath
		}
		if len(fileCfg.LocalCIDRs) > 0 {
			cfg.LocalCIDRs = mergeUniqueStrings(DefaultLocalCIDRs(), fileCfg.LocalCIDRs)
		}
		if len(fileCfg.GatewayMACs) > 0 {
			cfg.GatewayMACs = fileCfg.GatewayMACs
		}
		if !setFlags["identity"] && fileCfg.IdentityMode != "" {
			cfg.IdentityMode = fileCfg.IdentityMode
		}
		if !setFlags["promisc"] {
			cfg.Promiscuous = fileCfg.Promiscuous
		}
		if !setFlags["flush-sec"] && fileCfg.FlushIntervalSec > 0 {
			cfg.FlushIntervalSec = fileCfg.FlushIntervalSec
		}
		if !setFlags["raw-retention-hours"] && fileCfg.RawRetentionHrs > 0 {
			cfg.RawRetentionHrs = fileCfg.RawRetentionHrs
		}
		if !setFlags["rollup-retention-days"] && fileCfg.RollupRetDays > 0 {
			cfg.RollupRetDays = fileCfg.RollupRetDays
		}
		if !setFlags["dns"] {
			cfg.EnableDNS = fileCfg.EnableDNS
		}
		if len(fileCfg.VLANs) > 0 {
			cfg.VLANs = fileCfg.VLANs
		}
		if !setFlags["pcap"] && fileCfg.PcapFile != "" {
			cfg.PcapFile = fileCfg.PcapFile
		}
		if !setFlags["demo"] && fileCfg.DemoMode {
			cfg.DemoMode = fileCfg.DemoMode
		}
	}

	if ifacesCSV != "" {
		cfg.Interfaces = splitCSV(ifacesCSV)
	}
	if extraLocalCIDRs != "" {
		cfg.LocalCIDRs = mergeUniqueStrings(cfg.LocalCIDRs, splitCSV(extraLocalCIDRs))
	}
	if gatewayMACsCSV != "" {
		cfg.GatewayMACs = mergeUniqueStrings(cfg.GatewayMACs, splitCSV(gatewayMACsCSV))
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks configuration sanity.
func (c *Config) Validate() error {
	if c.FlushIntervalSec < 1 || c.FlushIntervalSec > 300 {
		return fmt.Errorf("flush-sec must be between 1 and 300 (got %d)", c.FlushIntervalSec)
	}
	switch c.IdentityMode {
	case "auto", "mac-vlan", "ip-vlan":
	default:
		return fmt.Errorf("invalid identity mode %q (expected auto, mac-vlan, or ip-vlan)", c.IdentityMode)
	}
	for _, cidr := range c.LocalCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("invalid local CIDR %q: %w", cidr, err)
		}
	}
	for i, mac := range c.GatewayMACs {
		hw, err := net.ParseMAC(mac)
		if err != nil {
			return fmt.Errorf("invalid gateway MAC %q: %w", mac, err)
		}
		c.GatewayMACs[i] = strings.ToLower(hw.String())
	}
	if c.RawRetentionHrs < 1 {
		c.RawRetentionHrs = 48
	}
	if c.RollupRetDays < 1 {
		c.RollupRetDays = 30
	}
	return nil
}

// FlushInterval returns the flush interval as a time.Duration.
func (c *Config) FlushInterval() time.Duration {
	return time.Duration(c.FlushIntervalSec) * time.Second
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func mergeUniqueStrings(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			if _, ok := seen[item]; !ok {
				seen[item] = struct{}{}
				out = append(out, item)
			}
		}
	}
	return out
}
