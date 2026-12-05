package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/peer"
	"github.com/wencaiwulue/sship/pkg/tun"
	"github.com/wencaiwulue/sship/pkg/util"
)

var addPeerPoolRoutes = tun.AddRoutes

// Connect brings up the VPN: engine.Prepare (SSH, remote DNS, router,
// tunnel) → TUN + local DNS (CLI bootstrap) → engine.Start (gVisor stack +
// forwarders) → wait for ctx or tunnel death.
func Connect(ctx context.Context, cfg *config.ClientConfig) (result error) {
	peerOptions, err := peerOptionsForConfig(cfg)
	if err != nil {
		return err
	}

	e := engine.New()
	engineConfig := engine.Config{
		SSH: cfg.SSH, Mode: cfg.Mode, PAC: cfg.PAC, Port: cfg.Port,
		MTU: config.DefaultMTU, InstallServer: cfg.InstallServer, Version: cfg.Version,
	}
	info, err := e.Prepare(ctx, engineConfig, nil)
	if err != nil {
		return err
	}

	var runtime engine.Runtime
	startCalled := false
	defer func() {
		if startCalled {
			return
		}
		result = errors.Join(result, e.Close())
		if runtime.Network != nil {
			result = errors.Join(result, runtime.Network.Restore())
		}
		if runtime.TUN != nil {
			result = errors.Join(result, runtime.TUN.Close())
		}
	}()

	if !info.RemoteIPv6 {
		switch cfg.Stack {
		case string(config.DualStack):
			log.Warnf("server has no IPv6 connectivity; using IPv4 only")
			cfg.Stack = string(config.SingleStackIPv4)
		case string(config.SingleStackIPv6):
			return fmt.Errorf("server has no IPv6 connectivity; ipv6-only mode cannot work")
		}
	}
	tunConf, err := buildTunConf(cfg, info.DNSServers)
	if err != nil {
		return err
	}
	listener, err := tun.Listener(tunConf)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	tunConn, err := listener.Accept()
	if err != nil {
		return err
	}
	_ = listener.Close()
	runtime.TUN = tunConn

	device, err := util.GetTunDevice(listener.Addr().(*net.IPAddr).IP)
	if err != nil {
		return err
	}
	guard, err := newDNSGuard(ctx, info.DNSServers, device)
	if err != nil {
		return err
	}
	runtime.Network = guard
	runtime.OnDNSAnswer = newDNSAnswerRouter(device.Name)
	withPeerPoolRoute(peerOptions, device.Name)
	runtime.Peer = peerOptions

	startCalled = true
	if err := e.Start(runtime); err != nil {
		return err
	}
	log.Infof("sship is up, press ctrl-c to stop")
	select {
	case <-ctx.Done():
		return errors.Join(ctx.Err(), e.Close())
	case <-e.Done():
		return e.Wait()
	}
}

func peerOptionsForConfig(cfg *config.ClientConfig) (*peer.Options, error) {
	serverKey := cfg.SSH.Addr + "\x00" + cfg.SSH.User
	if cfg.ResetPeerLease {
		if err := resetPeerLease(serverKey); err != nil {
			return nil, err
		}
		cfg.ResetPeerLease = false
	}
	// Disabled sharing controls only inbound registration/reverse Accept. Ordinary
	// outbound yamux flows remain available for reaching other registered peers.
	if !cfg.PeerSharing {
		return nil, nil
	}
	lease, err := loadPeerLeaseState(serverKey)
	if err != nil {
		return nil, err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("get hostname for peer registration: %w", err)
	}
	var callbackMu sync.Mutex
	currentRevision := lease.Revision
	return &peer.Options{
		Enabled: true, ClientID: lease.ClientID, DisplayName: hostname, PreferredAddress: lease.PreferredAddress,
		OnUpdate: func(status peer.Status) {
			if status.Err != nil {
				log.Errorf("peer registration failed: %v", status.Err)
				return
			}
			callbackMu.Lock()
			defer callbackMu.Unlock()
			if err := savePeerLeaseRevision(serverKey, lease.ClientID, status.Address, currentRevision); err != nil {
				if !errors.Is(err, errStalePeerLease) {
					log.Errorf("save peer lease: %v", err)
				}
				return
			}
			currentRevision++
			log.Infof("本机虚拟内网地址: %s", status.Address)
		},
	}, nil
}

// withPeerPoolRoute installs the authoritative server pool after registration.
// Outbound-only clients have no registration callback and retain the initial
// route installed from ClientConfig.PeerAddressPool by buildTunConf.
func withPeerPoolRoute(options *peer.Options, tunName string) {
	if options == nil {
		return
	}
	onUpdate := options.OnUpdate
	options.OnUpdate = func(status peer.Status) {
		if status.Err == nil {
			pool, err := config.ParsePeerAddressPool(status.Pool)
			if err == nil {
				err = addPeerPoolRoutes(tunName, tun.Route{Dst: *pool})
			}
			if err != nil {
				log.Warnf("add peer pool route %s: %v", status.Pool, err)
			}
		}
		if onUpdate != nil {
			onUpdate(status)
		}
	}
}

// buildTunConf builds the TUN device config: addresses per stack setting,
// routes for the configured extra CIDRs and host routes for remote DNS servers.
func buildTunConf(cfg *config.ClientConfig, servers []string) (tun.Config, error) {
	var routes []tun.Route
	pool, err := config.ParsePeerAddressPool(cfg.PeerAddressPool)
	if err != nil {
		return tun.Config{}, err
	}
	routes = append(routes, tun.Route{Dst: *pool})
	for _, r := range cfg.ExtraCIDR {
		_, c, err := net.ParseCIDR(r)
		if err != nil {
			return tun.Config{}, fmt.Errorf("invalid cidr %s: %v", r, err)
		}
		routes = append(routes, tun.Route{Dst: *c})
	}
	for _, server := range servers {
		ip := net.ParseIP(server)
		if ip == nil {
			continue
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		routes = append(routes, tun.Route{Dst: net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}})
	}
	c := tun.Config{
		MTU:    1500,
		Routes: routes,
	}
	ipv4 := net.ParseIP("223.253.0.1")
	ipv6 := net.ParseIP("efff:ffff:ffff:ffff:ffff:ffff:ffff:8888")
	addr4 := (&net.IPNet{IP: ipv4, Mask: net.CIDRMask(32, 32)}).String()
	addr6 := (&net.IPNet{IP: ipv6, Mask: net.CIDRMask(128, 128)}).String()
	switch cfg.Stack {
	case string(config.SingleStackIPv4):
		c.Addr = addr4
	case string(config.SingleStackIPv6):
		c.Addr6 = addr6
	default:
		c.Addr = addr4
		c.Addr6 = addr6
	}
	return c, nil
}
