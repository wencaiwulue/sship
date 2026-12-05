package cmds

import (
	"strconv"
	"testing"

	"github.com/wencaiwulue/sship/pkg/config"
)

func TestClientPeerSharingFlagUsesConfigDefault(t *testing.T) {
	cmd := CmdClient()
	flag := cmd.Flags().Lookup("peer-sharing")
	if flag == nil {
		t.Fatal("peer-sharing flag is missing")
	}
	want := strconv.FormatBool(config.DefaultClientConfig().PeerSharing)
	if flag.DefValue != want {
		t.Fatalf("peer-sharing flag default = %q, want shared config default %q", flag.DefValue, want)
	}
}

func TestClientPeerAddressPoolFlagUsesConfigDefault(t *testing.T) {
	cmd := CmdClient()
	flag := cmd.Flags().Lookup("peer-address-pool")
	if flag == nil {
		t.Fatal("peer-address-pool flag is missing")
	}
	if want := config.DefaultClientConfig().PeerAddressPool; flag.DefValue != want {
		t.Fatalf("peer-address-pool flag default = %q, want %q", flag.DefValue, want)
	}
}

func TestApplyPeerFlagsPrecedenceAndReset(t *testing.T) {
	cmd := CmdClient()
	cfg := config.DefaultClientConfig()
	cfg.PeerSharing = false
	cfg.PeerAddressPool = "100.64.0.0/16"
	applyPeerFlags(cmd, cfg, true, false, "198.18.0.0/16")
	if cfg.PeerSharing {
		t.Fatal("unchanged peer-sharing flag overrode explicit config false")
	}
	if err := cmd.Flags().Set("peer-sharing", "true"); err != nil {
		t.Fatal(err)
	}
	applyPeerFlags(cmd, cfg, true, true, "198.18.0.0/16")
	if !cfg.PeerSharing {
		t.Fatal("changed peer-sharing flag did not override config")
	}
	if !cfg.ResetPeerLease {
		t.Fatal("reset-peer-lease flag was not applied")
	}
	if cfg.PeerAddressPool != "100.64.0.0/16" {
		t.Fatalf("unchanged peer-address-pool flag overrode YAML value: %q", cfg.PeerAddressPool)
	}
	if err := cmd.Flags().Set("peer-address-pool", "100.65.0.0/16"); err != nil {
		t.Fatal(err)
	}
	applyPeerFlags(cmd, cfg, true, true, "100.65.0.0/16")
	if cfg.PeerAddressPool != "100.65.0.0/16" {
		t.Fatalf("changed peer-address-pool flag did not override YAML: %q", cfg.PeerAddressPool)
	}
}
