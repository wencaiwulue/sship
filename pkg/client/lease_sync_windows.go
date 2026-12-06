//go:build windows

package client

// Windows does not support fsync on a directory handle. Rename still provides
// atomic replacement; the file itself was synced before the rename.
func syncPeerLeaseDirectory(string) error { return nil }
