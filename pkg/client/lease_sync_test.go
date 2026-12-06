package client

import "testing"

func TestSyncPeerLeaseDirectory(t *testing.T) {
	if err := syncPeerLeaseDirectory(t.TempDir()); err != nil {
		t.Fatalf("sync peer lease directory: %v", err)
	}
}
