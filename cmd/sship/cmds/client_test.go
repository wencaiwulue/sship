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

func TestClientPeerAddressPoolFlagRemoved(t *testing.T) {
	if flag := CmdClient().Flags().Lookup("peer-address-pool"); flag != nil {
		t.Fatalf("removed peer-address-pool flag still exists: %+v", flag)
	}
}

func TestApplyPeerFlagsPrecedenceAndReset(t *testing.T) {
	cmd := CmdClient()
	cfg := config.DefaultClientConfig()
	cfg.PeerSharing = false
	applyPeerFlags(cmd, cfg, true, false)
	if cfg.PeerSharing {
		t.Fatal("unchanged peer-sharing flag overrode explicit config false")
	}
	if err := cmd.Flags().Set("peer-sharing", "true"); err != nil {
		t.Fatal(err)
	}
	applyPeerFlags(cmd, cfg, true, true)
	if !cfg.PeerSharing {
		t.Fatal("changed peer-sharing flag did not override config")
	}
	if !cfg.ResetPeerLease {
		t.Fatal("reset-peer-lease flag was not applied")
	}
}
