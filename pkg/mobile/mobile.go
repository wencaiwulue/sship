// Package mobile is the gomobile binding surface for the Android app.
// It is intentionally narrow: MobileConfig in, DNS servers / events out.
// gomobile cannot bind function types — callbacks are interfaces, and
// integer fds are int32 to map to Java int.
//
// Everything the Kotlin side can call lives here; it must stay free of
// Go-isms gomobile can't translate. The rules that bite here (verified
// against the generated stubs, gobind -lang=java):
//   - struct parameters must be POINTERS (*MobileConfig); struct values
//     make gobind silently skip the whole method;
//   - only []byte slices bind ([]string does not) — hence DNS servers
//     cross the boundary as a comma-joined string;
//   - error-only returns become Java `throws Exception` on both bound
//     methods and bound interface implementations.
package mobile

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"

	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/peer"
	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/tun"
	"github.com/wencaiwulue/sship/pkg/update"
)

// MobileConfig is the app-facing config (plain fields only, for gomobile).
// Mirrors the profile fields the app stores.
type MobileConfig struct {
	Addr       string
	User       string
	Password   string
	Keyfile    string
	HostKeyPin string // SHA256 fingerprint; empty enables first-use capture
	Mode       string // "global" | "pac"
	Pac        string
	Port       int32
	// Stack selects the IP version on the VPN interface: "dual" (default),
	// "ipv4" or "ipv6". The VpnService.Builder applies it; the engine's
	// gVisor stack always registers both protocols.
	Stack string
	// InstallServer bootstraps the sship server on the remote host over SSH when
	// nothing is listening on the loopback port (profile toggle).
	InstallServer bool
	// Version selects the matching server release for InstallServer.
	Version string
	// AppVersion is the full client version (vX.Y.Z+YYYYMMDDhhmm), used only
	// to report client/server compatibility. It never selects a release.
	AppVersion string
	// MTU is the gVisor link MTU (0 → 1500). Set it to the same value the
	// app gave VpnService.Builder.setMtu: frames larger than the device MTU are
	// dropped silently by the kernel. The TUN device MTU itself is the
	// mtu parameter of Start, passed through unchanged.
	MTU int32
	// PeerSharing controls reverse connections from other clients on the same
	// server. Every device subscribes to snapshots; false requests no address and
	// starts no ReverseHost. The remaining fields identify the subscription.
	PeerSharing      bool
	ClientID         string
	DisplayName      string
	PreferredAddress string
}

// SocketProtector excludes sockets from the VPN. Implemented on the Kotlin
// side as VpnService.protect(fd). int32 maps to Java int.
type SocketProtector interface {
	Protect(fd int32) error
}

// EventListener receives lifecycle callbacks on the Kotlin side. The
// lifecycle methods are invoked from a mobile-owned goroutine, so
// implementations must be thread-safe (Kotlin side should hop to a
// main-thread handler). OnConnectivity is different: it is invoked from
// the engine's probe goroutine.
type EventListener interface {
	OnConnected()
	OnDisconnected(reason string)
	// OnPeerUpdate reports registration status independently of the VPN
	// lifecycle. Empty address/error strings are valid bindable values.
	OnPeerUpdate(address string, errorMessage string)
	// OnConnectivity reports whether name resolution through the tunnel
	// works: once after the first successful probe of a session, then only
	// on a change. false means the tunnel is up but names cannot be resolved
	// through the server; a later true means it works again. Invoked from
	// the engine's probe goroutine; the Kotlin side hops to its own
	// dispatcher.
	OnConnectivity(healthy bool)
}

// coreEngine is the mobile wrapper's test seam. Production always uses
// *engine.Engine; tests can exercise wrapper lifecycle decisions without an
// external SSH server or a kernel TUN device.
type coreEngine interface {
	Prepare(context.Context, engine.Config, engine.SocketProtector) (engine.Info, error)
	Start(engine.Runtime) error
	Done() <-chan struct{}
	Wait() error
	Close() error
}

// Engine adapts pkg/engine to the gomobile surface. One Engine per VPN
// session; Stop is terminal (create a new Engine for a reconnect).
type Engine struct {
	eng    coreEngine
	config engine.Config

	fingerprintMu       sync.RWMutex
	hostKeyFingerprint  string
	remoteIPv6          bool
	serverVersion       string
	serverCompatibility update.Compatibility

	ctx    context.Context
	cancel context.CancelFunc

	peerConfigMu sync.RWMutex
	peerOptions  peer.Options
	peerAddress  atomic.Value // string; published before OnPeerUpdate

	listenerMu sync.RWMutex
	listener   EventListener
}

// NewEngine is the gomobile constructor. The created context scopes the
// whole session: it is passed to engine.Prepare (so an in-progress SSH dial
// is aborted by Stop) and canceled on Stop.
func NewEngine() *Engine {
	InstallLogHook()
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{
		eng:    engine.New(),
		ctx:    ctx,
		cancel: cancel,
	}
}

// protectorAdapter widens the mobile int32-fd interface to engine's int-fd
// one (gomobile cannot bind Go function or interface conversions itself).
type protectorAdapter struct {
	p SocketProtector
}

func (a protectorAdapter) Protect(fd int) error {
	return a.p.Protect(int32(fd))
}

// Prepare dials SSH, reads the remote DNS config and opens the yamux
// tunnel. Returns the remote DNS servers as a comma-separated string for
// VpnService.Builder (gomobile cannot bind []string, only []byte). A nil
// protector is accepted (non-Android callers) and skips protection. cfg
// must be a *MobileConfig: a struct value parameter makes gobind skip the
// method entirely.
func (e *Engine) Prepare(cfg *MobileConfig, p SocketProtector) (string, error) {
	if cfg == nil {
		return "", errors.New("mobile: nil config")
	}
	e.config = engine.Config{
		SSH: ssh.SshConfig{
			Addr:     cfg.Addr,
			User:     cfg.User,
			Password: cfg.Password,
			Keyfile:  cfg.Keyfile,
			HostKeyCallback: &ssh.HostKeyCallbackConfig{
				Callback: e.hostKeyCallback(cfg.HostKeyPin),
			},
		},
		Mode: cfg.Mode,
		PAC:  cfg.Pac,
		Port: int(cfg.Port),
		// 0 or negative → the engine's 1500 default (engine.Prepare).
		MTU: int(cfg.MTU),
		// InstallServer installs the release tag; compatibility reporting
		// compares against the full app version.
		Version:       cfg.Version,
		ClientVersion: cfg.AppVersion,
		// The probe reports on its own goroutine. The listener is known only
		// at Start, so the report is forwarded to whatever is installed then.
		OnConnectivity: e.notifyConnectivity,
	}
	e.peerConfigMu.Lock()
	e.peerOptions = peer.Options{
		Enabled: cfg.PeerSharing, ClientID: cfg.ClientID, DisplayName: cfg.DisplayName,
	}
	if cfg.PeerSharing {
		e.peerOptions.PreferredAddress = cfg.PreferredAddress
	}
	e.peerConfigMu.Unlock()
	e.peerAddress.Store("")
	var prot engine.SocketProtector
	if p != nil {
		prot = protectorAdapter{p: p}
	}
	info, err := e.eng.Prepare(e.ctx, e.config, prot)
	if err != nil {
		return "", err
	}
	e.fingerprintMu.Lock()
	e.remoteIPv6 = info.RemoteIPv6
	e.serverVersion = info.ServerVersion
	e.serverCompatibility = info.ServerCompatibility
	e.fingerprintMu.Unlock()
	return androidDNSServers(info.DNSServers)
}

// hostKeyCallback implements the app's per-profile trust-on-first-use policy.
// An empty pin accepts and captures the first key; a configured pin accepts
// only that exact SHA256 fingerprint.
func (e *Engine) hostKeyCallback(pin string) gossh.HostKeyCallback {
	return func(hostname string, _ net.Addr, key gossh.PublicKey) error {
		fingerprint := gossh.FingerprintSHA256(key)
		if pin != "" && fingerprint != pin {
			return fmt.Errorf("SSH host key changed for %s: received %s, pinned %s; clear the host key pin in the profile editor to trust the new key", hostname, fingerprint, pin)
		}
		e.fingerprintMu.Lock()
		e.hostKeyFingerprint = fingerprint
		e.fingerprintMu.Unlock()
		return nil
	}
}

// HostKeyFingerprint returns the accepted key's SHA256 fingerprint after a
// successful Prepare. Kotlin persists it for an initially unpinned profile.
func (e *Engine) HostKeyFingerprint() string {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	return e.hostKeyFingerprint
}

// RemoteIPv6 reports the snapshot returned by Prepare.
func (e *Engine) RemoteIPv6() bool {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	return e.remoteIPv6
}

// ServerVersion returns the server release Prepare observed ("vX.Y.Z"), or
// "" when the server did not report one. It is informational only.
func (e *Engine) ServerVersion() string {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	return e.serverVersion
}

// ServerCompatibility reports "compatible", "incompatible" or "unknown" for
// the server Prepare reached. The result is informational: an incompatible
// or unknown server never blocks the VPN session.
func (e *Engine) ServerCompatibility() string {
	e.fingerprintMu.RLock()
	defer e.fingerprintMu.RUnlock()
	switch e.serverCompatibility {
	case update.Compatible:
		return "compatible"
	case update.Incompatible:
		return "incompatible"
	default:
		return "unknown"
	}
}

// PeerAddress returns the latest successfully assigned peer address. It is
// independent of the TUN address and remains empty while registration is
// pending or after a registration error/reset.
func (e *Engine) PeerAddress() string {
	address, _ := e.peerAddress.Load().(string)
	return address
}

// ResetPeerLease forgets the current address and preferred lease. Android also
// clears the durable profile before creating the replacement Engine/session.
func (e *Engine) ResetPeerLease() {
	e.peerConfigMu.Lock()
	e.peerOptions.PreferredAddress = ""
	e.peerConfigMu.Unlock()
	e.peerAddress.Store("")
}

// androidDNSServers filters addresses that would resolve on the phone itself
// rather than on the SSH server.
func androidDNSServers(servers []string) (string, error) {
	usable := make([]string, 0, len(servers))
	for _, server := range servers {
		server = strings.TrimSpace(server)
		if ip := net.ParseIP(server); ip != nil && ip.IsLoopback() {
			continue
		}
		usable = append(usable, server)
	}
	if len(usable) == 0 {
		return "", errors.New("remote DNS is loopback-only (e.g. systemd-resolved 127.0.0.53); configure a real upstream resolver on the server")
	}
	return strings.Join(usable, ","), nil
}

// newFileConn is a test seam for proving Start's ownership contract without
// requiring a kernel TUN device in unit tests.
var newFileConn = tun.NewFileConn

// Start converts the VpnService fd into a TUN conn and runs the engine.
// The caller must detach its ParcelFileDescriptor immediately before this
// call. Go consumes the original fd on every path: NewFileConn closes it if
// device construction fails, and the first core Start call owns conn afterward.
func (e *Engine) Start(fd int32, mtu int32, l EventListener) error {
	if fd < 0 {
		return fmt.Errorf("invalid tun fd %d", fd)
	}
	conn, err := newFileConn(int(fd), int(mtu))
	if err != nil {
		return err
	}
	runtime := engine.Runtime{TUN: conn}
	peerUpdates := make(chan peer.Status, 1)
	e.peerConfigMu.RLock()
	options := e.peerOptions
	e.peerConfigMu.RUnlock()
	if options.Enabled {
		options.OnUpdate = func(status peer.Status) {
			if status.Err != nil {
				e.peerAddress.Store("")
				log.Errorf("peer registration failed: %v", status.Err)
			} else {
				e.peerAddress.Store(status.Address)
				log.Infof("local peer address: %s", status.Address)
			}
			// peer.Client publishes the registration result here and, if the
			// registration's lease later expires, one more status. The events
			// actor drains this channel while the engine runs, so the buffered
			// handoff does not hold up its supervised worker.
			peerUpdates <- status
		}
	}
	// RouteDevice deliberately remains empty on Android: its full-tunnel VPN
	// route already covers peers, so valid snapshots are read and discarded.
	runtime.Peer = &options
	e.setListener(l)
	if err := e.eng.Start(runtime); err != nil {
		if errors.Is(err, engine.ErrAlreadyStarted) {
			return errors.Join(err, conn.Close())
		}
		return err
	}
	e.startEvents(l, peerUpdates)
	return nil
}

// setListener installs the listener that receives lifecycle and connectivity
// callbacks. Start calls it before the core engine runs.
func (e *Engine) setListener(listener EventListener) {
	e.listenerMu.Lock()
	e.listener = listener
	e.listenerMu.Unlock()
}

// notifyConnectivity forwards one engine report to the installed listener.
// It is called from the engine's probe goroutine and never blocks.
func (e *Engine) notifyConnectivity(healthy bool) {
	e.listenerMu.RLock()
	defer e.listenerMu.RUnlock()
	if e.listener != nil {
		e.listener.OnConnectivity(healthy)
	}
}

// startEvents serializes listener publication and publishes OnConnected before
// Start returns. Stop deliberately does not join this actor: listener callbacks
// are allowed to call Stop synchronously.
func (e *Engine) startEvents(listener EventListener, peerUpdates <-chan peer.Status) {
	// Publish OnConnected before Start returns. The inner defer releases Start
	// even if a listener panics; the event Actor retains panic recovery.
	connected := make(chan struct{})
	lifecycle.Start(context.Background(), "mobile-events", func(context.Context, *lifecycle.Actor) error {
		func() {
			defer close(connected)
			if listener != nil {
				listener.OnConnected()
			}
		}()
		for {
			select {
			case status := <-peerUpdates:
				if listener != nil {
					errorMessage := ""
					if status.Err != nil {
						errorMessage = status.Err.Error()
					}
					listener.OnPeerUpdate(status.Address, errorMessage)
				}
			case <-e.eng.Done():
				if listener != nil {
					reason := "stopped"
					if err := e.eng.Wait(); err != nil {
						reason = err.Error()
					}
					listener.OnDisconnected(reason)
				}
				return nil
			}
		}
	})
	<-connected
}

// Stop synchronously terminates the session through core Close/Done. Event
// delivery remains serialized, but Stop does not wait for arbitrary listener
// code, so both listener callbacks may call Stop without self-deadlocking.
func (e *Engine) Stop() error {
	e.cancel()
	return e.eng.Close()
}

// GetLogs returns the last ringSize log lines (engine + app via logrus).
func (e *Engine) GetLogs() string { return GetLogs() }

// GetLogs returns the ring buffer contents as newline-terminated lines.
func GetLogs() string {
	ringMu.Lock()
	defer ringMu.Unlock()
	return joinRing()
}
