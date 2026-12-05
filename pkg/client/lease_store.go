package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

const peerLeaseVersion = 1

type peerLease struct {
	ClientID         string `json:"client_id"`
	PreferredAddress string `json:"preferred_address,omitempty"`
}

type peerLeaseDocument struct {
	Version int                  `json:"version"`
	Leases  map[string]peerLease `json:"leases"`
}

var renamePeerLease = os.Rename

func loadPeerLease(serverKey string) (clientID, preferred string, err error) {
	document, path, err := readPeerLeaseDocument()
	if err != nil {
		return "", "", err
	}
	lease, ok := document.Leases[serverKey]
	if !ok {
		clientID = uuid.NewString()
		if err := savePeerLease(serverKey, clientID, ""); err != nil {
			return "", "", err
		}
		return clientID, "", nil
	}
	if lease.ClientID == "" {
		return "", "", fmt.Errorf("read peer lease file %s: empty client_id for server key %q; repair the JSON or remove the file to recreate all peer leases", path, serverKey)
	}
	return lease.ClientID, lease.PreferredAddress, nil
}

func savePeerLease(serverKey, clientID, preferred string) error {
	document, _, err := readPeerLeaseDocument()
	if err != nil {
		return err
	}
	document.Leases[serverKey] = peerLease{ClientID: clientID, PreferredAddress: preferred}
	return writePeerLeaseDocument(document)
}

func resetPeerLease(serverKey string) error {
	document, _, err := readPeerLeaseDocument()
	if err != nil {
		return err
	}
	if _, ok := document.Leases[serverKey]; !ok {
		return nil
	}
	delete(document.Leases, serverKey)
	return writePeerLeaseDocument(document)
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
