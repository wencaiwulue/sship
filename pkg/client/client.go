package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/peer"
	"github.com/wencaiwulue/sship/pkg/tun"
	"github.com/wencaiwulue/sship/pkg/util"
)

var (
	runClientSession               = connectSession
	peerSubscriptionReconnectDelay = time.Second
)

// Connect runs CLI sessions until ordinary success/failure or cancellation.
// Peer-subscription and established-transport interruptions get a fresh Engine,
// registration and full snapshot. Permanent configuration and authentication
// errors retain the existing terminal behavior.
// A failed connectivity check also gets a fresh session, at most once per
// outage: connectivityState remembers whether this outage already reconnected.
func Connect(ctx context.Context, cfg *config.ClientConfig) error {
	connectivity := &connectivityState{}
	for {
		err := runClientSession(ctx, cfg, connectivity)
		peerInterrupted := errors.Is(err, peer.ErrPeerSubscription)
		connectivityFailed := errors.Is(err, errConnectivityReconnect)
		if !peerInterrupted && !connectivityFailed && !errors.Is(err, engine.ErrTunnelClosed) {
			return err
		}
		if peerInterrupted {
			log.Warnf("peer subscription interrupted; reconnecting: %v", err)
		} else if !connectivityFailed {
			// The connectivity path already logged why it reconnects.
			log.Warnf("session interrupted; reconnecting: %v", err)
		}
		timer := time.NewTimer(peerSubscriptionReconnectDelay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// connectSession brings up the VPN: engine.Prepare (SSH, remote DNS, router,
// tunnel) → TUN + local DNS (CLI bootstrap) → engine.Start (gVisor stack +
// forwarders) → wait for ctx or tunnel death.
func connectSession(ctx context.Context, cfg *config.ClientConfig, connectivity *connectivityState) (result error) {
	peerOptions, err := peerOptionsForConfig(cfg)
	if err != nil {
		return err
	}

	e := engine.New()
	engineConfig := engine.Config{
		SSH: cfg.SSH, Mode: cfg.Mode, PAC: cfg.PAC, Port: cfg.Port,
		MTU: config.DefaultMTU, InstallServer: cfg.InstallServer, Version: cfg.Version,
		ClientVersion: cfg.ClientVersion,
	}
	// The engine reports connectivity changes from its probe worker. The
	// session loop below acts on them; a report is never waited for.
	// A report is dropped only if two arrive before the loop consumes the
	// first, which the 60 second probe interval rules out. A dropped healthy
	// report would only delay the end of the repeated warning until the next
	// change.
	connectivityReports := make(chan bool, 1)
	engineConfig.OnConnectivity = func(healthy bool) {
		select {
		case connectivityReports <- healthy:
		default:
		}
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
	setPeerRouteDevice(peerOptions, device.Name)
	runtime.Peer = peerOptions

	startCalled = true
	if err := e.Start(runtime); err != nil {
		return err
	}
	log.Infof("sship is up, press ctrl-c to stop")
	// The warning is repeated by this loop: the engine reports an outage once.
	var warn *time.Ticker
	var warnTicks <-chan time.Time
	defer func() {
		if warn != nil {
			warn.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), e.Close())
		case <-e.Done():
			return e.Wait()
		case healthy := <-connectivityReports:
			switch connectivity.report(healthy) {
			case connectivityReconnect:
				log.Warnf("tunnel connectivity check failed; reconnecting")
				return errors.Join(errConnectivityReconnect, e.Close())
			case connectivityWarn:
				log.Warnf("connected to the server, but name resolution through the tunnel fails")
				// The engine repeats itself only after a recovery, which
				// stops the ticker, so it is always created here.
				if warn == nil {
					warn = time.NewTicker(connectivityWarnInterval)
					warnTicks = warn.C
				}
			case connectivityRecovered:
				log.Infof("tunnel connectivity recovered")
				if warn != nil {
					warn.Stop()
					warn, warnTicks = nil, nil
				}
			}
		case <-warnTicks:
			log.Warnf("connected to the server, but name resolution through the tunnel fails")
		}
	}
}

// setPeerRouteDevice transfers the discovered TUN name into the options whose
// route manager is constructed and owned by peer.NewClient during Engine.Start.
func setPeerRouteDevice(options *peer.Options, device string) {
	options.RouteDevice = device
}

func peerOptionsForConfig(cfg *config.ClientConfig) (*peer.Options, error) {
	serverKey := cfg.SSH.Addr + "\x00" + cfg.SSH.User
	if cfg.ResetPeerLease {
		if err := resetPeerLease(serverKey); err != nil {
			return nil, err
		}
		cfg.ResetPeerLease = false
	}
	lease, err := loadPeerLeaseState(serverKey)
	if err != nil {
		return nil, err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("get hostname for peer registration: %w", err)
	}
	options := &peer.Options{
		Enabled: cfg.PeerSharing, ClientID: lease.ClientID, DisplayName: hostname,
	}
	if !cfg.PeerSharing {
		// Outbound-only clients subscribe without requesting an address or
		// exposing localhost reverse flows, and never persist an assignment.
		return options, nil
	}
	options.PreferredAddress = lease.PreferredAddress
	var callbackMu sync.Mutex
	currentRevision := lease.Revision
	options.OnUpdate = func(status peer.Status) {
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
	}
	return options, nil
}

// buildTunConf builds the TUN device config: addresses per stack setting,
// routes for the configured extra CIDRs and host routes for remote DNS servers.
// Exact peer host routes are reconciled later from server snapshots.
func buildTunConf(cfg *config.ClientConfig, servers []string) (tun.Config, error) {
	var routes []tun.Route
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
