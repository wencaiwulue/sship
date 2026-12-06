//go:build !windows

package client

import (
	"errors"
	"fmt"
	"os"
)

func syncPeerLeaseDirectory(directory string) error {
	directoryFile, err := os.Open(directory)
	if err != nil {
		return fmt.Errorf("open peer lease directory %s for sync: %w", directory, err)
	}
	if err := directoryFile.Sync(); err != nil {
		return errors.Join(
			fmt.Errorf("sync peer lease directory %s: %w", directory, err),
			directoryFile.Close(),
		)
	}
	if err := directoryFile.Close(); err != nil {
		return fmt.Errorf("close peer lease directory %s: %w", directory, err)
	}
	return nil
}
