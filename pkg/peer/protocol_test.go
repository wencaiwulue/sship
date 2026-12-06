package peer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestControlMessageRoundTrip(t *testing.T) {
	input := RegisterRequest{
		Version: ControlProtocolVersion, ClientID: "client-1", DisplayName: "laptop",
		PreferredAddress: "198.18.0.2", Share: true,
	}
	var wire bytes.Buffer
	if err := WriteControlMessage(&wire, input); err != nil {
		t.Fatal(err)
	}
	if wire.Len() > MaxControlMessage+2 {
		t.Fatalf("wire size = %d", wire.Len())
	}
	var output RegisterRequest
	if err := ReadControlMessage(&wire, &output); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(output, input) {
		t.Fatalf("output = %#v, want %#v", output, input)
	}
}

func TestControlMessageRoundTripResponse(t *testing.T) {
	input := RegisterResponse{
		Version: ControlProtocolVersion, VirtualAddress: "198.18.0.2",
		PeerAddressPool: "198.18.0.0/16",
	}
	var wire bytes.Buffer
	if err := WriteControlMessage(&wire, &input); err != nil {
		t.Fatal(err)
	}
	var output RegisterResponse
	if err := ReadControlMessage(&wire, &output); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(output, input) {
		t.Fatalf("output = %#v, want %#v", output, input)
	}
	if output.Error != nil {
		t.Fatalf("successful response error = %#v, want nil", output.Error)
	}
}

func TestControlErrorResponseRoundTrip(t *testing.T) {
	input := RegisterResponse{
		Version: ControlProtocolVersion,
		Error:   &PeerError{Code: "invalid_request", Message: "bad request"},
	}
	var wire bytes.Buffer
	if err := WriteControlMessage(&wire, &input); err != nil {
		t.Fatal(err)
	}
	var output RegisterResponse
	if err := ReadControlMessage(&wire, &output); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(output, input) {
		t.Fatalf("output = %#v, want %#v", output, input)
	}
	if output.VirtualAddress != "" || output.PeerAddressPool != "" {
		t.Fatalf("error response contains assignment fields: %#v", output)
	}
}

func TestControlMessageReadRejectsInvalidFrames(t *testing.T) {
	frame := func(payload []byte) []byte {
		wire := make([]byte, 2+len(payload))
		binary.BigEndian.PutUint16(wire, uint16(len(payload)))
		copy(wire[2:], payload)
		return wire
	}
	tests := []struct {
		name string
		wire []byte
	}{
		{name: "empty frame", wire: []byte{0, 0}},
		{name: "oversized frame", wire: []byte{0x10, 0x01}},
		{name: "truncated length", wire: []byte{0}},
		{name: "truncated body", wire: frame([]byte(`{"version":1,"client_id":"client-1"}`))[:12]},
		{name: "invalid JSON", wire: frame([]byte(`{`))},
		{name: "unknown field", wire: frame([]byte(`{"version":1,"client_id":"client-1","unknown":true}`))},
		{name: "trailing JSON value", wire: frame([]byte(`{"version":1,"client_id":"client-1"} {}`))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output RegisterRequest
			if err := ReadControlMessage(bytes.NewReader(test.wire), &output); err == nil {
				t.Fatalf("ReadControlMessage accepted invalid frame; output = %#v", output)
			}
		})
	}
}

func TestControlMessageMaximumPayload(t *testing.T) {
	for _, test := range []struct {
		name    string
		size    int
		wantErr bool
	}{
		{name: "maximum", size: MaxControlMessage},
		{name: "one byte too large", size: MaxControlMessage + 1, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := []byte(`{"data":"` + strings.Repeat("x", test.size-len(`{"data":""}`)) + `"}`)
			if len(payload) != test.size {
				t.Fatalf("test payload size = %d, want %d", len(payload), test.size)
			}
			var wire bytes.Buffer
			err := WriteControlMessage(&wire, json.RawMessage(payload))
			if (err != nil) != test.wantErr {
				t.Fatalf("WriteControlMessage error = %v, wantErr %v", err, test.wantErr)
			}
			if test.wantErr {
				if wire.Len() != 0 {
					t.Fatalf("wrote %d bytes for an oversized payload", wire.Len())
				}
				return
			}
			if got := int(binary.BigEndian.Uint16(wire.Bytes())); got != test.size {
				t.Fatalf("frame length = %d, want %d", got, test.size)
			}
			var output map[string]string
			if err := ReadControlMessage(&wire, &output); err != nil {
				t.Fatal(err)
			}
			if len(output["data"]) != MaxControlMessage-len(`{"data":""}`) {
				t.Fatalf("decoded data length = %d", len(output["data"]))
			}
		})
	}
}

func TestControlMessageMarshalsOnce(t *testing.T) {
	input := &countingMarshaler{}
	if err := WriteControlMessage(&bytes.Buffer{}, input); err != nil {
		t.Fatal(err)
	}
	if input.calls != 1 {
		t.Fatalf("MarshalJSON calls = %d, want 1", input.calls)
	}
}

type countingMarshaler struct {
	calls int
}

func (m *countingMarshaler) MarshalJSON() ([]byte, error) {
	m.calls++
	return []byte(`{"ok":true}`), nil
}

func TestControlRegisterRequestValidate(t *testing.T) {
	valid := RegisterRequest{Version: ControlProtocolVersion, ClientID: "client-1", Share: true}
	tests := []struct {
		name    string
		mutate  func(*RegisterRequest)
		wantErr bool
	}{
		{name: "valid"},
		{name: "64-byte client ID", mutate: func(r *RegisterRequest) { r.ClientID = strings.Repeat("x", 64) }},
		{name: "IPv6 preferred address", mutate: func(r *RegisterRequest) { r.PreferredAddress = "2001:db8::1" }},
		{name: "unknown version", mutate: func(r *RegisterRequest) { r.Version++ }, wantErr: true},
		{name: "empty client ID", mutate: func(r *RegisterRequest) { r.ClientID = "" }, wantErr: true},
		{name: "65-byte client ID", mutate: func(r *RegisterRequest) { r.ClientID = strings.Repeat("x", 65) }, wantErr: true},
		{name: "malformed preferred address", mutate: func(r *RegisterRequest) { r.PreferredAddress = "198.18.0.999" }, wantErr: true},
		{name: "preferred address with port", mutate: func(r *RegisterRequest) { r.PreferredAddress = "198.18.0.2:80" }, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := valid
			if test.mutate != nil {
				test.mutate(&request)
			}
			err := request.Validate()
			if (err != nil) != test.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestRegisterRequestShareValidation(t *testing.T) {
	tests := []struct {
		name      string
		share     bool
		preferred string
		wantErr   string
	}{
		{name: "share true", share: true},
		{name: "share true with preferred address", share: true, preferred: "198.18.0.2"},
		{name: "share false", share: false},
		{
			name: "share false with preferred address", share: false, preferred: "198.18.0.2",
			wantErr: "invalid_request: preferred_address must be empty when share=false",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := RegisterRequest{
				Version: ControlProtocolVersion, ClientID: "client-1",
				Share: test.share, PreferredAddress: test.preferred,
			}
			err := request.Validate()
			if test.wantErr == "" && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if test.wantErr != "" && (err == nil || err.Error() != test.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, test.wantErr)
			}

			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(payload, &fields); err != nil {
				t.Fatal(err)
			}
			var share bool
			if raw, ok := fields["share"]; !ok {
				t.Fatal("share field is missing")
			} else if err := json.Unmarshal(raw, &share); err != nil {
				t.Fatal(err)
			}
			if share != test.share {
				t.Fatalf("JSON share = %t, want %t", share, test.share)
			}
		})
	}
}

func TestSplitSnapshotChunksAndReassembles(t *testing.T) {
	for _, count := range []int{0, 1, SnapshotChunkSize - 1, SnapshotChunkSize, SnapshotChunkSize + 1, 1024} {
		t.Run(fmt.Sprintf("count_%d", count), func(t *testing.T) {
			addresses := make([]string, count)
			for i := range addresses {
				addresses[i] = fmt.Sprintf("198.18.%d.%d", i/255, i%255+1)
			}
			want := make([]string, len(addresses))
			copy(want, addresses)
			sort.Strings(want)

			chunks, err := SplitSnapshot(42, addresses)
			if err != nil {
				t.Fatal(err)
			}
			if count > 0 {
				addresses[0] = "203.0.113.1"
			}

			wantChunks := (count + SnapshotChunkSize - 1) / SnapshotChunkSize
			if wantChunks == 0 {
				wantChunks = 1
			}
			if len(chunks) != wantChunks {
				t.Fatalf("chunk count = %d, want %d", len(chunks), wantChunks)
			}

			var previous *PeerSnapshot
			got := make([]string, 0, count)
			for i, chunk := range chunks {
				wantSize := SnapshotChunkSize
				if remaining := count - i*SnapshotChunkSize; remaining < SnapshotChunkSize {
					wantSize = remaining
				}
				if len(chunk.Addresses) != wantSize {
					t.Fatalf("chunk %d has %d addresses, want %d", i, len(chunk.Addresses), wantSize)
				}
				if chunk.Version != ControlProtocolVersion || chunk.Revision != 42 {
					t.Fatalf("chunk %d version/revision = %d/%d", i, chunk.Version, chunk.Revision)
				}
				if len(chunk.Addresses) > SnapshotChunkSize {
					t.Fatalf("chunk %d has %d addresses", i, len(chunk.Addresses))
				}
				wantComplete := i == len(chunks)-1
				if chunk.Complete != wantComplete {
					t.Fatalf("chunk %d complete = %t, want %t", i, chunk.Complete, wantComplete)
				}
				if err := ValidateSnapshotChunk(previous, chunk); err != nil {
					t.Fatalf("chunk %d: %v", i, err)
				}
				got = append(got, chunk.Addresses...)
				if previous == nil {
					aggregate := chunk
					aggregate.Addresses = append([]string(nil), chunk.Addresses...)
					previous = &aggregate
				} else {
					previous.Addresses = append(previous.Addresses, chunk.Addresses...)
					previous.Complete = chunk.Complete
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("reassembled addresses = %v, want %v", got, want)
			}
			if count == 0 {
				if chunks[0].Addresses == nil || len(chunks[0].Addresses) != 0 || !chunks[0].Complete {
					t.Fatalf("empty snapshot = %#v", chunks[0])
				}
				payload, err := json.Marshal(chunks[0])
				if err != nil {
					t.Fatal(err)
				}
				if want := `{"version":1,"revision":42,"addresses":[],"complete":true}`; string(payload) != want {
					t.Fatalf("empty snapshot JSON = %s, want %s", payload, want)
				}
			}
		})
	}
}

func TestSplitSnapshotRejectsDuplicateOrInvalidAddresses(t *testing.T) {
	for _, test := range []struct {
		name      string
		addresses []string
	}{
		{name: "duplicate", addresses: []string{"198.18.0.1", "198.18.0.1"}},
		{name: "malformed", addresses: []string{"not-an-ip"}},
		{name: "out of range", addresses: []string{"198.18.0.999"}},
		{name: "IPv6", addresses: []string{"2001:db8::1"}},
		{name: "IPv4-mapped IPv6", addresses: []string{"::ffff:198.18.0.1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := SplitSnapshot(42, test.addresses); err == nil {
				t.Fatalf("SplitSnapshot accepted %v", test.addresses)
			}
		})
	}
}

func TestValidateSnapshotChunkRejectsInvalidSequences(t *testing.T) {
	tooMany := make([]string, SnapshotChunkSize+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("198.19.%d.%d", i/255, i%255+1)
	}
	previous := &PeerSnapshot{
		Version: ControlProtocolVersion, Revision: 42, Addresses: []string{"198.18.0.1"},
	}
	tests := []struct {
		name     string
		previous *PeerSnapshot
		chunk    PeerSnapshot
	}{
		{
			name:  "unknown version",
			chunk: PeerSnapshot{Version: ControlProtocolVersion + 1, Revision: 42, Complete: true},
		},
		{
			name:  "empty non-final snapshot",
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: []string{}},
		},
		{
			name: "empty final frame after addresses", previous: previous,
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: []string{}, Complete: true},
		},
		{
			name: "mixed revisions", previous: previous,
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 43, Addresses: []string{"198.18.0.2"}, Complete: true},
		},
		{
			name: "continuation after complete",
			previous: &PeerSnapshot{
				Version: ControlProtocolVersion, Revision: 42, Addresses: []string{"198.18.0.1"}, Complete: true,
			},
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: []string{"198.18.0.2"}, Complete: true},
		},
		{
			name:  "duplicate within chunk",
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: []string{"198.18.0.2", "198.18.0.2"}, Complete: true},
		},
		{
			name: "duplicate across chunks", previous: previous,
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: []string{"198.18.0.1"}, Complete: true},
		},
		{
			name:  "invalid address",
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: []string{"198.18.0.999"}, Complete: true},
		},
		{
			name:  "IPv6 address",
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: []string{"2001:db8::1"}, Complete: true},
		},
		{
			name:  "oversized chunk",
			chunk: PeerSnapshot{Version: ControlProtocolVersion, Revision: 42, Addresses: tooMany, Complete: true},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := ValidateSnapshotChunk(test.previous, test.chunk); err == nil {
				t.Fatalf("ValidateSnapshotChunk accepted %#v", test.chunk)
			}
		})
	}
}

func TestControlPeerError(t *testing.T) {
	err := &PeerError{Code: "invalid_request", Message: "bad request"}
	if got, want := err.Error(), "invalid_request: bad request"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}
