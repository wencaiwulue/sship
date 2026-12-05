package peer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestControlMessageRoundTrip(t *testing.T) {
	input := RegisterRequest{
		Version: ControlProtocolVersion, ClientID: "client-1", DisplayName: "laptop",
		PreferredAddress: "198.18.0.2",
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
	valid := RegisterRequest{Version: ControlProtocolVersion, ClientID: "client-1"}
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

func TestControlPeerError(t *testing.T) {
	err := &PeerError{Code: "invalid_request", Message: "bad request"}
	if got, want := err.Error(), "invalid_request: bad request"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}
