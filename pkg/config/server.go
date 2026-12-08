package config

import (
	"fmt"
	"net"
	"os"

	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

// ServerConfig is the server-side configuration.
type ServerConfig struct {
	ListenAddr      string `yaml:"listen-addr"`
	LogLevel        string `yaml:"log-level"`
	PeerAddressPool string `yaml:"peer-address-pool"`
}

const defaultPeerAddressPool = "198.19.0.0/16"

func DefaultServerConfig() *ServerConfig {
	return &ServerConfig{
		ListenAddr:      DefaultServerListenAddr(),
		LogLevel:        "info",
		PeerAddressPool: defaultPeerAddressPool,
	}
}

// ParsePeerAddressPool validates an IPv4 peer pool and returns its canonical network.
func ParsePeerAddressPool(cidr string) (*net.IPNet, error) {
	ip, network, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, fmt.Errorf("invalid peer-address-pool %q: %w", cidr, err)
	}
	_, bits := network.Mask.Size()
	if ip.To4() == nil || bits != 32 {
		return nil, fmt.Errorf("peer-address-pool %q must be an IPv4 CIDR", cidr)
	}
	return network, nil
}

func LoadServerConfig(path string) (*ServerConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg := DefaultServerConfig()
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// Apply validates the server configuration and applies its log level.
func (c *ServerConfig) Apply() error {
	if c.ListenAddr == "" {
		return fmt.Errorf("listen-addr must not be empty")
	}
	if _, err := ParsePeerAddressPool(c.PeerAddressPool); err != nil {
		return err
	}
	if lvl, err := log.ParseLevel(c.LogLevel); err == nil {
		log.SetLevel(lvl)
	} else {
		log.SetLevel(log.InfoLevel)
		log.Warnf("invalid log-level %q, using info", c.LogLevel)
	}
	return nil
}
