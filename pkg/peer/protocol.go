package peer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sort"
)

const (
	ControlProtocolVersion      = 1
	MaxControlMessage           = 4096
	SnapshotChunkSize           = 128
	ProtoControl           byte = 0x03
)

// RegisterRequest identifies a client and optionally requests a virtual address.
type RegisterRequest struct {
	Version          int    `json:"version"`
	ClientID         string `json:"client_id"`
	DisplayName      string `json:"display_name,omitempty"`
	PreferredAddress string `json:"preferred_address,omitempty"`
	Share            bool   `json:"share"`
}

// PeerError is a registration error returned by the server.
type PeerError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *PeerError) Error() string { return e.Code + ": " + e.Message }

// Validate checks the registration protocol version and request fields.
func (r RegisterRequest) Validate() error {
	if r.Version != ControlProtocolVersion {
		return fmt.Errorf("unsupported control version %d", r.Version)
	}
	if len(r.ClientID) == 0 || len(r.ClientID) > 64 {
		return fmt.Errorf("client_id length must be 1..64 bytes")
	}
	if !r.Share && r.PreferredAddress != "" {
		return fmt.Errorf("invalid_request: preferred_address must be empty when share=false")
	}
	if r.PreferredAddress != "" && net.ParseIP(r.PreferredAddress) == nil {
		return fmt.Errorf("invalid preferred_address %q", r.PreferredAddress)
	}
	return nil
}

// RegisterResponse contains the assigned address pool or a registration error.
type RegisterResponse struct {
	Version         int        `json:"version"`
	VirtualAddress  string     `json:"virtual_address,omitempty"`
	PeerAddressPool string     `json:"peer_address_pool,omitempty"`
	Error           *PeerError `json:"error,omitempty"`
}

// PeerSnapshot is one ordered chunk of a complete peer address snapshot.
type PeerSnapshot struct {
	Version   int      `json:"version"`
	Revision  uint64   `json:"revision"`
	Addresses []string `json:"addresses"`
	Complete  bool     `json:"complete"`
}

// SplitSnapshot validates and sorts a defensive copy of addresses, then splits
// it into ordered chunks. An empty snapshot produces one complete empty chunk.
func SplitSnapshot(revision uint64, addresses []string) ([]PeerSnapshot, error) {
	sorted := append([]string(nil), addresses...)
	sort.Strings(sorted)
	for i, address := range sorted {
		if !validSnapshotIPv4(address) {
			return nil, fmt.Errorf("invalid snapshot address %q", address)
		}
		if i > 0 && sorted[i] == sorted[i-1] {
			return nil, fmt.Errorf("duplicate snapshot address %q", address)
		}
	}
	if len(sorted) == 0 {
		return []PeerSnapshot{{
			Version: ControlProtocolVersion, Revision: revision,
			Addresses: []string{}, Complete: true,
		}}, nil
	}

	chunks := make([]PeerSnapshot, 0, (len(sorted)+SnapshotChunkSize-1)/SnapshotChunkSize)
	for start := 0; start < len(sorted); start += SnapshotChunkSize {
		end := start + SnapshotChunkSize
		if end > len(sorted) {
			end = len(sorted)
		}
		chunks = append(chunks, PeerSnapshot{
			Version: ControlProtocolVersion, Revision: revision,
			Addresses: append([]string(nil), sorted[start:end]...), Complete: end == len(sorted),
		})
	}
	return chunks, nil
}

// ValidateSnapshotChunk validates one chunk against the addresses accumulated
// from earlier chunks. The caller appends Addresses only after acceptance.
func ValidateSnapshotChunk(previous *PeerSnapshot, chunk PeerSnapshot) error {
	if chunk.Version != ControlProtocolVersion {
		return fmt.Errorf("unsupported snapshot version %d", chunk.Version)
	}
	if len(chunk.Addresses) > SnapshotChunkSize {
		return fmt.Errorf("snapshot chunk contains %d addresses, maximum %d", len(chunk.Addresses), SnapshotChunkSize)
	}
	if len(chunk.Addresses) == 0 {
		if !chunk.Complete {
			return fmt.Errorf("non-final snapshot chunk must not be empty")
		}
		if previous != nil {
			return fmt.Errorf("final snapshot chunk must not be empty")
		}
	}
	if previous != nil {
		if previous.Complete {
			return fmt.Errorf("snapshot chunk received after complete chunk")
		}
		if previous.Revision != chunk.Revision {
			return fmt.Errorf("snapshot revision changed from %d to %d", previous.Revision, chunk.Revision)
		}
	}

	seen := make(map[string]struct{}, len(chunk.Addresses))
	if previous != nil {
		seen = make(map[string]struct{}, len(previous.Addresses)+len(chunk.Addresses))
		for _, address := range previous.Addresses {
			seen[address] = struct{}{}
		}
	}
	for _, address := range chunk.Addresses {
		if !validSnapshotIPv4(address) {
			return fmt.Errorf("invalid snapshot address %q", address)
		}
		if _, exists := seen[address]; exists {
			return fmt.Errorf("duplicate snapshot address %q", address)
		}
		seen[address] = struct{}{}
	}
	return nil
}

func validSnapshotIPv4(address string) bool {
	parsed, err := netip.ParseAddr(address)
	return err == nil && parsed.Is4()
}

// WriteControlMessage writes one two-byte big-endian length-prefixed JSON value.
func WriteControlMessage(w io.Writer, message any) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("marshal control message: %w", err)
	}
	if len(payload) > MaxControlMessage {
		return fmt.Errorf("control message length %d exceeds maximum %d", len(payload), MaxControlMessage)
	}
	frame := make([]byte, 2+len(payload))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(payload)))
	copy(frame[2:], payload)
	n, err := w.Write(frame)
	if err != nil {
		return fmt.Errorf("write control message: %w", err)
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	return nil
}

// ReadControlMessage reads one bounded length-prefixed JSON value. Unknown
// fields and trailing JSON values are rejected.
func ReadControlMessage(r io.Reader, message any) error {
	var length [2]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return fmt.Errorf("read control message length: %w", err)
	}
	size := int(binary.BigEndian.Uint16(length[:]))
	if size == 0 {
		return fmt.Errorf("control message must not be empty")
	}
	if size > MaxControlMessage {
		return fmt.Errorf("control message length %d exceeds maximum %d", size, MaxControlMessage)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return fmt.Errorf("read control message body: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(message); err != nil {
		return fmt.Errorf("decode control message: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode control message: trailing JSON value")
		}
		return fmt.Errorf("decode control message trailing data: %w", err)
	}
	return nil
}
