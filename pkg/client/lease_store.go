package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
)

const peerLeaseVersion = 1

var errStalePeerLease = errors.New("stale peer lease update")

type peerLease struct {
	ClientID         string `json:"client_id,omitempty"`
	PreferredAddress string `json:"preferred_address,omitempty"`
	Revision         uint64 `json:"revision"`
}

type peerLeaseDocument struct {
	Version int                  `json:"version"`
	Leases  map[string]peerLease `json:"leases"`
}

var renamePeerLease = os.Rename

func loadPeerLease(serverKey string) (clientID, preferred string, err error) {
	lease, err := loadPeerLeaseState(serverKey)
	if err != nil {
		return "", "", err
	}
	return lease.ClientID, lease.PreferredAddress, nil
}

func loadPeerLeaseState(serverKey string) (lease peerLease, err error) {
	err = withPeerLeaseLock(func() error {
		document, path, err := readPeerLeaseDocument()
		if err != nil {
			return err
		}
		var ok bool
		lease, ok = document.Leases[serverKey]
		if !ok || (lease.ClientID == "" && lease.Revision > 0) {
			if !ok {
				lease.Revision = 1
			}
			lease.ClientID = uuid.NewString()
			lease.PreferredAddress = ""
			document.Leases[serverKey] = lease
			return writePeerLeaseDocument(document)
		}
		if lease.ClientID == "" {
			return fmt.Errorf("read peer lease file %s: empty client_id for server key %q; repair the JSON or remove the file to recreate all peer leases", path, serverKey)
		}
		return nil
	})
	return lease, err
}

func savePeerLease(serverKey, clientID, preferred string) error {
	if clientID == "" {
		return errors.New("save peer lease: empty client ID")
	}
	return withPeerLeaseLock(func() error {
		document, _, err := readPeerLeaseDocument()
		if err != nil {
			return err
		}
		lease, ok := document.Leases[serverKey]
		if ok {
			if lease.ClientID != clientID {
				return fmt.Errorf("%w for server key %q", errStalePeerLease, serverKey)
			}
			lease.Revision++
		} else {
			lease = peerLease{ClientID: clientID, Revision: 1}
		}
		lease.PreferredAddress = preferred
		document.Leases[serverKey] = lease
		return writePeerLeaseDocument(document)
	})
}

// savePeerLeaseRevision persists a registration callback only if neither a
// reset nor a newer callback has advanced the captured per-server revision.
func savePeerLeaseRevision(serverKey, clientID, preferred string, revision uint64) error {
	return withPeerLeaseLock(func() error {
		document, _, err := readPeerLeaseDocument()
		if err != nil {
			return err
		}
		lease, ok := document.Leases[serverKey]
		if !ok || lease.ClientID == "" || lease.ClientID != clientID || lease.Revision != revision {
			return fmt.Errorf("%w for server key %q", errStalePeerLease, serverKey)
		}
		lease.PreferredAddress = preferred
		lease.Revision++
		document.Leases[serverKey] = lease
		return writePeerLeaseDocument(document)
	})
}

func resetPeerLease(serverKey string) error {
	return withPeerLeaseLock(func() error {
		document, _, err := readPeerLeaseDocument()
		if err != nil {
			return err
		}
		lease := document.Leases[serverKey]
		lease.ClientID = ""
		lease.PreferredAddress = ""
		lease.Revision++
		// Keep a tombstone so a callback from before reset cannot recreate the
		// old identity, even before the next load generates a replacement UUID.
		document.Leases[serverKey] = lease
		return writePeerLeaseDocument(document)
	})
}

func withPeerLeaseLock(operation func() error) (result error) {
	path, err := peerLeasePath()
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create peer lease directory %s: %w", directory, err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return fmt.Errorf("secure peer lease directory %s: %w", directory, err)
	}
	lockPath := filepath.Join(directory, "peer-lease.lock")
	lock := flock.New(lockPath)
	if err := lock.Lock(); err != nil {
		return fmt.Errorf("lock peer lease file %s: %w", lockPath, err)
	}
	defer func() {
		if err := lock.Unlock(); err != nil {
			result = errors.Join(result, fmt.Errorf("unlock peer lease file %s: %w", lockPath, err))
		}
	}()
	if err := os.Chmod(lockPath, 0o600); err != nil {
		return fmt.Errorf("secure peer lease lock %s: %w", lockPath, err)
	}
	return operation()
}

func readPeerLeaseDocument() (peerLeaseDocument, string, error) {
	path, err := peerLeasePath()
	if err != nil {
		return peerLeaseDocument{}, "", err
	}
	document := peerLeaseDocument{Version: peerLeaseVersion, Leases: make(map[string]peerLease)}
	contents, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return document, path, nil
	}
	if err != nil {
		return peerLeaseDocument{}, path, fmt.Errorf("read peer lease file %s: %w", path, err)
	}
	if err := json.Unmarshal(contents, &document); err != nil {
		return peerLeaseDocument{}, path, fmt.Errorf("parse peer lease file %s: %w; repair the JSON or remove the file to recreate all peer leases", path, err)
	}
	if document.Version != peerLeaseVersion {
		return peerLeaseDocument{}, path, fmt.Errorf("read peer lease file %s: unsupported version %d; remove the file to recreate all peer leases", path, document.Version)
	}
	if document.Leases == nil {
		document.Leases = make(map[string]peerLease)
	}
	return document, path, nil
}

func peerLeasePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate home directory for peer lease: %w", err)
	}
	return filepath.Join(home, ".local", "state", "sship", "peer-lease.json"), nil
}

func writePeerLeaseDocument(document peerLeaseDocument) (result error) {
	path, err := peerLeasePath()
	if err != nil {
		return err
	}
	contents, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("encode peer lease file %s: %w", path, err)
	}
	contents = append(contents, '\n')
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create peer lease directory %s: %w", directory, err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return fmt.Errorf("secure peer lease directory %s: %w", directory, err)
	}

	file, err := os.CreateTemp(directory, ".peer-lease-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary peer lease in %s: %w", directory, err)
	}
	temporaryPath := file.Name()
	closed := false
	defer func() {
		if !closed {
			result = errors.Join(result, file.Close())
		}
		if temporaryPath != "" {
			if err := os.Remove(temporaryPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, fmt.Errorf("remove temporary peer lease %s: %w", temporaryPath, err))
			}
		}
	}()
	if _, err := file.Write(contents); err != nil {
		return fmt.Errorf("write temporary peer lease %s: %w", temporaryPath, err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync temporary peer lease %s: %w", temporaryPath, err)
	}
	closeErr := file.Close()
	closed = true
	if closeErr != nil {
		return fmt.Errorf("close temporary peer lease %s: %w", temporaryPath, closeErr)
	}
	if err := os.Chmod(temporaryPath, 0o600); err != nil {
		return fmt.Errorf("secure temporary peer lease %s: %w", temporaryPath, err)
	}
	if err := renamePeerLease(temporaryPath, path); err != nil {
		return fmt.Errorf("replace peer lease file %s: %w", path, err)
	}
	temporaryPath = ""
	return syncPeerLeaseDirectory(directory)
}
