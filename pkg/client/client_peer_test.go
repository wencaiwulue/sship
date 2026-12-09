package client

import (
	"context"
	"errors"
	"fmt"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/peer"
)

func TestConnectRetriesOnlySubscriptionInterruption(t *testing.T) {
	oldRun, oldDelay := runClientSession, peerSubscriptionReconnectDelay
	t.Cleanup(func() {
		runClientSession, peerSubscriptionReconnectDelay = oldRun, oldDelay
	})
	peerSubscriptionReconnectDelay = 0

	calls := 0
	runClientSession = func(context.Context, *config.ClientConfig, *connectivityState) error {
		calls++
		if calls == 1 {
			return fmt.Errorf("fresh session required: %w", peer.ErrPeerSubscription)
		}
		return nil
	}
	if err := Connect(context.Background(), config.DefaultClientConfig()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("Connect attempts = %d, want fresh registration after subscription failure", calls)
	}

	ordinaryErr := errors.New("ordinary tunnel failure")
	calls = 0
	runClientSession = func(context.Context, *config.ClientConfig, *connectivityState) error {
		calls++
		return ordinaryErr
	}
	if err := Connect(context.Background(), config.DefaultClientConfig()); !errors.Is(err, ordinaryErr) {
		t.Fatalf("Connect error = %v, want ordinary error", err)
	}
	if calls != 1 {
		t.Fatalf("ordinary failure triggered %d reconnects, want none", calls)
	}
}

func TestConnectRetriesTunnelInterruption(t *testing.T) {
	oldRun, oldDelay := runClientSession, peerSubscriptionReconnectDelay
	t.Cleanup(func() {
		runClientSession, peerSubscriptionReconnectDelay = oldRun, oldDelay
	})
	peerSubscriptionReconnectDelay = 0

	calls := 0
	runClientSession = func(context.Context, *config.ClientConfig, *connectivityState) error {
		calls++
		if calls == 1 {
			return fmt.Errorf("fresh transport required: %w", engine.ErrTunnelClosed)
		}
		return nil
	}
	if err := Connect(context.Background(), config.DefaultClientConfig()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("Connect attempts = %d, want a fresh transport after tunnel failure", calls)
	}
}

func TestConnectDoesNotRetryPermanentFailures(t *testing.T) {
	oldRun, oldDelay := runClientSession, peerSubscriptionReconnectDelay
	t.Cleanup(func() {
		runClientSession, peerSubscriptionReconnectDelay = oldRun, oldDelay
	})
	peerSubscriptionReconnectDelay = 0

	for _, failure := range []string{
		`invalid mode "invalid"`,
		"ssh dial: host key mismatch for sshd: key unknown",
		"ssh authentication failed",
	} {
		t.Run(failure, func(t *testing.T) {
			calls := 0
			runClientSession = func(context.Context, *config.ClientConfig, *connectivityState) error {
				calls++
				return errors.New(failure)
			}
			if err := Connect(context.Background(), config.DefaultClientConfig()); err == nil || err.Error() != failure {
				t.Fatalf("Connect error = %v, want %q", err, failure)
			}
			if calls != 1 {
				t.Fatalf("permanent failure triggered %d attempts, want one", calls)
			}
		})
	}
}

func TestBuildTunConfHasNoPoolRoute(t *testing.T) {
	cfg := config.DefaultClientConfig()
	cfg.Stack = string(config.SingleStackIPv4)
	cfg.ExtraCIDR = []string{"192.168.0.0/24"}
	conf, err := buildTunConf(cfg, []string{"8.8.8.8"})
	if err != nil {
		t.Fatal(err)
	}
	if len(conf.Routes) != 2 || conf.Routes[0].Dst.String() != "192.168.0.0/24" || conf.Routes[1].Dst.String() != "8.8.8.8/32" {
		t.Fatalf("TUN routes = %+v, want only configured CIDR and DNS host route", conf.Routes)
	}
}

func TestPeerRouteDeviceSetAfterTUNDiscovery(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		options := &peer.Options{Enabled: enabled}
		setPeerRouteDevice(options, "tun-test")
		if options.RouteDevice != "tun-test" {
			t.Fatalf("Enabled=%v RouteDevice = %q, want tun-test", enabled, options.RouteDevice)
		}
	}
}

func TestPeerOptionsResetBeforeLoadIsOneShot(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.SSH.Addr = "reset-options.example.com:22"
	cfg.SSH.User = "root"
	serverKey := cfg.SSH.Addr + "\x00" + cfg.SSH.User
	oldID, _, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePeerLease(serverKey, oldID, "198.18.0.60"); err != nil {
		t.Fatal(err)
	}
	cfg.ResetPeerLease = true

	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ResetPeerLease {
		t.Fatal("reset flag remained set after being applied")
	}
	if options == nil || !options.Enabled {
		t.Fatal("enabled peer sharing produced no options")
	}
	if options.ClientID == oldID || options.PreferredAddress != "" {
		t.Fatalf("options after reset = %q, %q; old ID %q", options.ClientID, options.PreferredAddress, oldID)
	}
}

func TestPeerOptionsDisabledSubscribesWithoutAddressPersistence(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	serverKey := cfg.SSH.Addr + "\x00" + cfg.SSH.User
	clientID, _, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePeerLease(serverKey, clientID, "198.18.0.90"); err != nil {
		t.Fatal(err)
	}
	cfg.PeerSharing = false
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if options == nil || options.Enabled || options.ClientID == "" || options.PreferredAddress != "" {
		t.Fatalf("disabled peer sharing options = %+v, want subscription with empty preferred address", options)
	}
	if options.RouteDevice != "" {
		t.Fatalf("RouteDevice before TUN setup = %q, want empty", options.RouteDevice)
	}
	if options.OnUpdate != nil {
		t.Fatal("disabled sharing installed an address persistence callback")
	}
}

func TestPeerOptionsSuccessfulCallbackPersistsAddress(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.SSH.Addr = "callback.example.com:22"
	cfg.SSH.User = "root"
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	options.OnUpdate(peer.Status{Address: "198.18.0.61", Pool: "198.18.0.0/16"})
	id, preferred, err := loadPeerLease(cfg.SSH.Addr + "\x00" + cfg.SSH.User)
	if err != nil {
		t.Fatal(err)
	}
	if id != options.ClientID || preferred != "198.18.0.61" {
		t.Fatalf("persisted callback lease = %q, %q", id, preferred)
	}
}

func TestPeerOptionsSuccessiveCallbacksPersistAndLog(t *testing.T) {
	setPeerLeaseHome(t)
	logger := log.StandardLogger()
	originalHooks := make(log.LevelHooks, len(logger.Hooks))
	for level, hooks := range logger.Hooks {
		originalHooks[level] = append([]log.Hook(nil), hooks...)
	}
	hook := logtest.NewGlobal()
	t.Cleanup(func() { logger.ReplaceHooks(originalHooks) })

	cfg := config.DefaultClientConfig()
	cfg.SSH.Addr = "successive-callback.example.com:22"
	cfg.SSH.User = "root"
	serverKey := cfg.SSH.Addr + "\x00" + cfg.SSH.User
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	options.OnUpdate(peer.Status{Address: "198.18.0.70"})
	options.OnUpdate(peer.Status{Address: "198.18.0.71"})

	id, preferred, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if id != options.ClientID || preferred != "198.18.0.71" {
		t.Fatalf("lease after two valid callbacks = %q, %q; want %q, 198.18.0.71", id, preferred, options.ClientID)
	}
	entries := hook.AllEntries()
	if len(entries) != 2 {
		t.Fatalf("success log count = %d, want 2: %+v", len(entries), entries)
	}
	for i, address := range []string{"198.18.0.70", "198.18.0.71"} {
		want := "本机虚拟内网地址: " + address
		if entries[i].Message != want {
			t.Errorf("success log %d = %q, want %q", i, entries[i].Message, want)
		}
	}

	if err := resetPeerLease(serverKey); err != nil {
		t.Fatal(err)
	}
	hook.Reset()
	options.OnUpdate(peer.Status{Address: "198.18.0.72"})
	if entries := hook.AllEntries(); len(entries) != 0 {
		t.Fatalf("stale pre-reset callback produced logs: %+v", entries)
	}
	newID, preferred, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if newID == options.ClientID || preferred != "" {
		t.Fatalf("stale pre-reset callback restored old lease: %q, %q", newID, preferred)
	}
}

func TestPeerOptionsCallbackSaveFailureIsNonfatal(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.SSH.Addr = "save-failure.example.com:22"
	cfg.SSH.User = "root"
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	originalRename := renamePeerLease
	renamePeerLease = func(string, string) error { return errors.New("simulated save failure") }
	t.Cleanup(func() { renamePeerLease = originalRename })

	// OnUpdate has no error path by design: a local persistence failure is logged
	// and returned from without tearing down the already-running ordinary VPN.
	options.OnUpdate(peer.Status{Address: "198.18.0.62"})
	id, preferred, err := loadPeerLease(cfg.SSH.Addr + "\x00" + cfg.SSH.User)
	if err != nil {
		t.Fatal(err)
	}
	if id != options.ClientID || preferred != "" {
		t.Fatalf("failed callback save changed lease to %q, %q", id, preferred)
	}
}
