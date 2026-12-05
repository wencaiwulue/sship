package client

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/peer"
	"github.com/wencaiwulue/sship/pkg/tun"
)

func TestBuildTunConfAddsConfiguredPeerPoolRoute(t *testing.T) {
	cfg := config.DefaultClientConfig()
	cfg.Stack = string(config.SingleStackIPv4)
	cfg.PeerAddressPool = "100.64.0.0/16"
	conf, err := buildTunConf(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range conf.Routes {
		if route.Dst.String() == "100.64.0.0/16" {
			return
		}
	}
	t.Fatalf("TUN routes do not contain peer pool: %+v", conf.Routes)
}

func TestRegisteredPeerStatusReplacesPoolRoute(t *testing.T) {
	originalAddRoutes := addPeerPoolRoutes
	t.Cleanup(func() { addPeerPoolRoutes = originalAddRoutes })
	var gotName string
	var gotRoutes []tun.Route
	addPeerPoolRoutes = func(name string, routes ...tun.Route) error {
		gotName = name
		gotRoutes = append(gotRoutes, routes...)
		return nil
	}
	updated := false
	options := &peer.Options{OnUpdate: func(peer.Status) { updated = true }}
	withPeerPoolRoute(options, "tun-test")
	options.OnUpdate(peer.Status{Address: "100.65.0.2", Pool: "100.65.0.0/16"})
	if gotName != "tun-test" || len(gotRoutes) != 1 || gotRoutes[0].Dst.String() != "100.65.0.0/16" {
		t.Fatalf("installed route = %q %+v, want tun-test 100.65.0.0/16", gotName, gotRoutes)
	}
	if !updated {
		t.Fatal("pool route wrapper suppressed registration persistence callback")
	}

	addPeerPoolRoutes = func(string, ...tun.Route) error {
		t.Fatal("registration rejection attempted to install a peer route")
		return nil
	}
	options.OnUpdate(peer.Status{Err: errors.New("duplicate_client")})
}

func TestBuildTunConfDefaultPeerPoolRoute(t *testing.T) {
	cfg := config.DefaultClientConfig()
	cfg.Stack = string(config.SingleStackIPv4)
	conf, err := buildTunConf(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range conf.Routes {
		if route.Dst.String() == "198.18.0.0/16" {
			return
		}
	}
	t.Fatalf("default TUN routes do not contain peer pool: %+v", conf.Routes)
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

func TestPeerOptionsDisabledDoesNotLoadLease(t *testing.T) {
	home := setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.PeerSharing = false
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if options != nil {
		t.Fatalf("disabled peer sharing options = %+v, want nil", options)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "state", "sship", "peer-lease.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled peer sharing touched lease file: %v", err)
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
