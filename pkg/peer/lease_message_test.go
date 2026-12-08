package peer

import (
	"net"
	"testing"
)

func TestReadLeaseOrSnapshotSeparatesTypedMessages(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() {
		_ = WriteControlMessage(server, LeaseMessage{Type: LeaseProbe, ProbeID: 7})
		_ = WriteControlMessage(server, PeerSnapshot{Version: ControlProtocolVersion, Revision: 3, Addresses: []string{"198.19.0.2"}, Complete: true})
		_ = WriteControlMessage(server, LeaseMessage{Type: LeaseRenewAck, RenewID: 12, LeaseTTLSeconds: 300})
	}()

	var lease LeaseMessage
	var snapshot PeerSnapshot
	if isLease, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err != nil || !isLease || lease.Type != LeaseProbe || lease.ProbeID != 7 {
		t.Fatalf("first message = isLease %v, %#v, %v; want probe 7", isLease, lease, err)
	}
	if isLease, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err != nil || isLease || snapshot.Revision != 3 || len(snapshot.Addresses) != 1 || snapshot.Addresses[0] != "198.19.0.2" {
		t.Fatalf("second message = isLease %v, %#v, %v; want snapshot revision 3", isLease, snapshot, err)
	}
	if isLease, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err != nil || !isLease || lease.Type != LeaseRenewAck || lease.RenewID != 12 || lease.LeaseTTLSeconds != 300 {
		t.Fatalf("third message = isLease %v, %#v, %v; want renew_ack 12", isLease, lease, err)
	}
}

func TestReadLeaseOrSnapshotRejectsUnknownFields(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	payload := []byte(`{"type":"probe","probe_id":1,"surprise":true}`)
	go func() {
		_, _ = server.Write(append([]byte{0, byte(len(payload))}, payload...))
	}()

	var lease LeaseMessage
	var snapshot PeerSnapshot
	if _, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err == nil {
		t.Fatal("a lease message with an unknown field was accepted")
	}
}

func TestReadLeaseOrSnapshotRejectsSnapshotWithUnknownField(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	// No "type" field: the frame must take the snapshot branch and still be
	// decoded strictly.
	payload := []byte(`{"version":1,"revision":3,"addresses":["198.19.0.2"],"complete":true,"surprise":true}`)
	go func() {
		_, _ = server.Write(append([]byte{0, byte(len(payload))}, payload...))
	}()

	var lease LeaseMessage
	var snapshot PeerSnapshot
	if isLease, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err == nil || isLease {
		t.Fatalf("a snapshot with an unknown field was accepted: isLease %v, err %v", isLease, err)
	}
}

func TestReadControlMessageKeepsRejectingUnknownFields(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() {
		_ = WriteControlMessage(server, map[string]any{"version": 1, "revision": 0, "addresses": []string{}, "complete": true, "extra": 1})
	}()

	var snapshot PeerSnapshot
	if err := ReadControlMessage(client, &snapshot); err == nil {
		t.Fatal("a snapshot with an unknown field was accepted")
	}
}
