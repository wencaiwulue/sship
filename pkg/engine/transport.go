package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/serverinstall"
	"github.com/wencaiwulue/sship/pkg/update"
)

type transportActor struct {
	sshClient *gossh.Client
	session   *yamux.Session
	once      sync.Once
	err       error
}

func (t *transportActor) Close() error {
	t.once.Do(func() {
		t.err = errors.Join(t.err, closeTunnel(t.sshClient, t.session))
	})
	return t.err
}

// closeTunnel tears down an SSH tunnel: the SSH connection first, then the
// yamux session. Closing the session sends a channel close, which needs the
// channel's write lock. A write stuck on a connection whose peer stopped
// acknowledging holds that lock, so a session-first Close would never
// return and a user's Disconnect would wait on it forever. Closing the SSH
// connection releases the stuck writer and ends the session with it.
func closeTunnel(sshClient *gossh.Client, session *yamux.Session) error {
	var err error
	if sshClient != nil {
		err = sshClient.Close()
	}
	if session != nil {
		err = errors.Join(err, session.Close())
	}
	return err
}

type preparedTransport struct {
	transport *transportActor
	info      Info
	router    netstack.Router
	direct    netstack.DirectDialer
	mtu       uint32
}

func newPanicError(worker string, value any) error {
	return &lifecycle.PanicError{Worker: worker, Value: value, Stack: debug.Stack()}
}

func prepareTransport(ctx context.Context, cfg Config, protector SocketProtector) (result preparedTransport, err error) {
	// A failed query is unknown whatever else the probe returned; the zero
	// value of ServerStatus is already Unknown.
	var client *gossh.Client
	var session *yamux.Session
	defer func() {
		if value := recover(); value != nil {
			err = newPanicError("prepare", value)
		}
		if err == nil {
			return
		}
		err = errors.Join(err, closeTunnel(client, session))
	}()

	if cfg.Mode != "" && cfg.Mode != string(config.ProxyTypeGlobal) && cfg.Mode != string(config.ProxyTypePAC) {
		return result, fmt.Errorf("invalid mode %q", cfg.Mode)
	}
	if cfg.MTU <= 0 {
		cfg.MTU = 1500
	}
	if cfg.Port <= 0 {
		cfg.Port = config.DefaultPort
	}
	sshCfg := cfg.SSH
	sshCfg.Dialer = NewProtectedDialer(protector)
	client, err = dialSSHRemote(ctx, &sshCfg, nil)
	if err != nil {
		return result, classifySshError(err)
	}
	closeCallbackDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(closeCallbackDone)
		_ = client.Close()
	})
	defer func() {
		if !stopCancel() {
			<-closeCallbackDone
		}
	}()
	if cfg.InstallServer {
		if err = serverinstall.Ensure(ctx, client, cfg.Port, cfg.Version); err != nil {
			return result, fmt.Errorf("install server: %w", err)
		}
	}
	// Informational only: an unknown or incompatible server version is logged
	// and never blocks ordinary VPN. The probe is bounded and downloads nothing.
	serverStatus := update.ServerStatus{ClientVersion: cfg.ClientVersion}
	if _, err := update.ParseVersion(cfg.ClientVersion); err != nil {
		// A build without a formal version cannot be compared with any
		// server, so the server is not queried. That is expected for a
		// development build, hence debug rather than a warning; the
		// compatibility stays Unknown.
		log.WithError(err).Debug("skipping the server version check for an informal client version")
	} else if status, statusErr := serverVersionProbe(ctx, client, cfg.ClientVersion); statusErr != nil {
		// A failed query is unknown whatever else the probe returned.
		log.WithError(statusErr).Warn("could not determine server version")
	} else {
		serverStatus = status
		if status.Compatibility == update.Incompatible {
			log.Warnf("client/server versions are incompatible: client=%s server=%s", status.ClientVersion, status.ServerVersion)
		}
	}
	stdout, errout, err := remoteRun(ctx, client, "cat /etc/resolv.conf", nil)
	if err != nil {
		return result, fmt.Errorf("read remote resolv.conf: %w: %s", err, errout)
	}
	resolvConf, err := dns.ClientConfigFromReader(bytes.NewReader(stdout))
	if err != nil {
		return result, fmt.Errorf("parse remote resolv.conf: %w", err)
	}
	remoteV6, err := probeV6(ctx, client)
	if err != nil {
		return result, err
	}
	router, err := newRouter(ctx, cfg.Mode, cfg.PAC)
	if err != nil {
		return result, err
	}
	session, err = openTunnel(client, fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		return result, err
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	result = preparedTransport{
		transport: &transportActor{sshClient: client, session: session},
		info: Info{
			DNSServers: append([]string(nil), resolvConf.Servers...), RemoteIPv6: remoteV6,
			ServerVersion: serverStatus.ServerVersion, ServerCompatibility: serverStatus.Compatibility,
		},
		router: router, direct: protectedDirectDialer(protector), mtu: uint32(cfg.MTU),
	}
	return result, nil
}
