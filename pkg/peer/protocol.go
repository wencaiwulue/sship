package peer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
)

const (
	ControlProtocolVersion      = 1
	MaxControlMessage           = 4096
	ProtoControl           byte = 0x03
)

// RegisterRequest identifies a client and optionally requests a virtual address.
type RegisterRequest struct {
	Version          int    `json:"version"`
	ClientID         string `json:"client_id"`
	DisplayName      string `json:"display_name,omitempty"`
	PreferredAddress string `json:"preferred_address,omitempty"`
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
