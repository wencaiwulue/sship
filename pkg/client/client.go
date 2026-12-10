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
	runClientSession = connectSession
	// reconnectBaseDelay is the wait before the first reconnect attempt.
	reconnectBaseDelay = time.Second
	// reconnectMaxDelay caps the wait between further attempts.
	reconnectMaxDelay = 16 * time.Second
	// reconnectWait waits for d or until ctx ends. A test seam.
	reconnectWait = func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
)

// reconnectable reports a session that ran and then ended because the tunnel,
// the peer subscription or the connectivity check was interrupted.
func reconnectable(err error) bool {
	return errors.Is(err, peer.ErrPeerSubscription) ||
		errors.Is(err, errConnectivityReconnect) ||
		errors.Is(err, engine.ErrTunnelClosed)
}

// logReconnectCause says why a new session is started.
func logReconnectCause(err error) {
	if errors.Is(err, peer.ErrPeerSubscription) {
		log.Warnf("peer subscription interrupted; reconnecting: %v", err)
	} else if !errors.Is(err, errConnectivityReconnect) {
		// The connectivity path already logged why it reconnects.
		log.Warnf("session interrupted; reconnecting: %v", err)
	}
}

// Connect runs CLI sessions until an error that cannot heal by retrying, or
// until the user stops it. Peer-subscription and established-transport
// interruptions get a fresh Engine, registration and full snapshot.
// A reconnect that fails for a transient reason, such as a network that is
// still down after sleep, is retried: the wait doubles from
// reconnectBaseDelay up to reconnectMaxDelay and starts over whenever a
// session runs again. Errors that cannot heal by themselves end Connect at
// once with that error. The first connection is not retried.
// A failed connectivity check also gets a fresh session, at most once per
// outage: connectivityState remembers whether this outage already reconnected.
func Connect(ctx context.Context, cfg *config.ClientConfig) error {
	connectivity := &connectivityState{}
	err := runClientSession(ctx, cfg, connectivity)
	if !reconnectable(err) {
		// A first connection, or a reconnect attempt, ended for good.
		return err
	}
	// The session ran and was interrupted: a new outage, so the waits start
	// from the base delay.
	delay := reconnectBaseDelay
	for {
		if reconnectable(err) {
			// Only a session that ran says why it was interrupted. A failed
			// attempt already logged its one retry line.
			logReconnectCause(err)
		}
		if waitErr := reconnectWait(ctx, delay); waitErr != nil {
			return waitErr
		}
		delay = min(delay*2, reconnectMaxDelay)
		err = runClientSession(ctx, cfg, connectivity)
		if reconnectable(err) {
			// This session ran too and was interrupted: a new outage, so the
			// waits start over.
			delay = reconnectBaseDelay
			continue
		}
		// The user stopped the client during the attempt: no retry follows.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if !retriableConnectFailure(err) {
			return err
		}
		// One warning per retry, with the wait and the reason.
		log.Warnf("reconnect attempt failed; retrying in %s: %v", delay, err)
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
	monitor := newSessionConnectivity(connectivity)
	defer monitor.stop()
	for {
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), e.Close())
		case <-e.Done():
			return e.Wait()
		case healthy := <-connectivityReports:
			line, reconnect := monitor.report(healthy)
			line.write()
			if reconnect {
				// Connect drops this error when it reconnects, so a failed
				// cleanup is reported here.
				closeErr := e.Close()
				if closeErr != nil {
					log.Warnf("close engine before reconnecting: %v", closeErr)
				}
				return errors.Join(errConnectivityReconnect, closeErr)
			}
		case <-monitor.ticks:
			monitor.tick().write()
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
