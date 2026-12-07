//go:build e2e

package server

import (
	"bytes"
	"context"
	"errors"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/pkg/peer"
)

func e2eSnapshotFrame(t *testing.T, snapshot peer.PeerSnapshot) []byte {
	t.Helper()
	var frame bytes.Buffer
	if err := peer.WriteControlMessage(&frame, snapshot); err != nil {
		t.Fatal(err)
	}
	return frame.Bytes()
}

func TestE2ESnapshotWriterIgnoresUntargetedClient(t *testing.T) {
	t.Setenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID", "target")
	t.Setenv("SSHIP_E2E_WRITER_FAILURE", "1")
	conn := newSnapshotTestConn()
	wrapped := wrapE2ESnapshotWriter(context.Background(), "other", conn)
	if wrapped != conn {
		t.Fatal("untargeted writer was wrapped")
	}
}

func TestE2ESnapshotWriterDelayIsBoundedByWriterContext(t *testing.T) {
	t.Setenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID", "target")
	t.Setenv("SSHIP_E2E_WRITER_DELAY", "10s")
	ctx, cancel := context.WithCancel(context.Background())
	conn := newSnapshotTestConn()
	wrapped := wrapE2ESnapshotWriter(ctx, "target", conn)
	done := make(chan error, 1)
	frame := e2eSnapshotFrame(t, Snapshot([]string{"198.18.0.2"}, 1))
	go func() {
		_, err := wrapped.Write(frame)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("canceled delayed Write = %v, want net.ErrClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("delayed Write did not follow writer cancellation")
	}
	if got := len(conn.writes); got != 0 {
		t.Fatalf("canceled delay wrote %d frames", got)
	}
}

func TestE2ESnapshotWriterCloseInterruptsDelay(t *testing.T) {
	resetE2ESnapshotFaultState()
	oldHook := snapshotWriterControlHook
	t.Cleanup(func() { snapshotWriterControlHook = oldHook })
	t.Setenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID", "target")
	t.Setenv("SSHIP_E2E_WRITER_DELAY", "10s")
	snapshotWriterControlHook = wrapE2ESnapshotWriter
	parent, parentCancel := context.WithCancel(context.Background())
	t.Cleanup(parentCancel)
	writer := newSnapshotWriter(parent, newSnapshotTestConn(), "target")
	wrapped, ok := writer.control.(*e2eSnapshotWriterConn)
	if !ok {
		t.Fatal("target writer was not wrapped")
	}
	wrapped.delayStarted = make(chan struct{})
	writer.Offer(Snapshot([]string{"198.18.0.2"}, 1))
	select {
	case <-wrapped.delayStarted:
	case <-time.After(time.Second):
		t.Fatal("writer delay did not start")
	}
	closed := make(chan error, 1)
	go func() { closed <- writer.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(time.Second):
		parentCancel()
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Fatal("parent cancellation did not release the delayed Write")
		}
		t.Fatal("writer Close did not interrupt its delayed Write")
	}
}

func TestE2ESnapshotWriterCloseInterruptsGate(t *testing.T) {
	oldHook := snapshotWriterControlHook
	t.Cleanup(func() { snapshotWriterControlHook = oldHook })
	t.Setenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID", "target")
	t.Setenv("SSHIP_E2E_WRITER_GATE", t.TempDir()+"/never-released")
	snapshotWriterControlHook = wrapE2ESnapshotWriter
	writer := newSnapshotWriter(context.Background(), newSnapshotTestConn(), "target")
	wrapped := writer.control.(*e2eSnapshotWriterConn)
	wrapped.gateStarted = make(chan struct{})
	writer.Offer(Snapshot([]string{"198.18.0.2"}, 1))
	select {
	case <-wrapped.gateStarted:
	case <-time.After(time.Second):
		t.Fatal("writer gate did not start")
	}
	closed := make(chan error, 1)
	go func() { closed <- writer.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("writer Close did not interrupt its gated Write")
	}
}

func TestStopE2ETimerAlreadyStoppedDoesNotBlock(t *testing.T) {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		t.Fatal("first timer Stop = false")
	}
	done := make(chan struct{})
	go func() {
		stopE2ETimer(timer)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stopping an already-stopped, empty timer blocked")
	}
}

func TestE2ESnapshotWriterFailureOnlyFailsFirstTargetWriter(t *testing.T) {
	resetE2ESnapshotFaultState()
	t.Setenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID", "target")
	t.Setenv("SSHIP_E2E_WRITER_FAILURE", "1")
	frame := e2eSnapshotFrame(t, Snapshot([]string{"198.18.0.2"}, 1))
	first := wrapE2ESnapshotWriter(context.Background(), "target", newSnapshotTestConn())
	if _, err := first.Write(frame); err == nil {
		t.Fatal("first target writer did not fail")
	}
	secondConn := newSnapshotTestConn()
	second := wrapE2ESnapshotWriter(context.Background(), "target", secondConn)
	if n, err := second.Write(frame); err != nil || n != len(frame) {
		t.Fatalf("fresh writer Write = %d, %v; want %d, nil", n, err, len(frame))
	}
	secondConn.waitWrites(t, 1)
}

func TestE2ESnapshotFaultSequenceThenRecovers(t *testing.T) {
	resetE2ESnapshotFaultState()
	t.Setenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID", "target")
	t.Setenv("SSHIP_E2E_SNAPSHOT_FAULT", "sequence")
	original := peer.PeerSnapshot{
		Version: peer.ControlProtocolVersion, Revision: 9,
		Addresses: []string{"198.18.0.2", "198.18.0.3"}, Complete: true,
	}
	frame := e2eSnapshotFrame(t, original)

	duplicateConn := newSnapshotTestConn()
	duplicate := wrapE2ESnapshotWriter(context.Background(), "target", duplicateConn)
	if n, err := duplicate.Write(frame); err != nil || n != len(frame) {
		t.Fatalf("duplicate Write = %d, %v", n, err)
	}
	duplicateChunks := duplicateConn.decodeSnapshots(t)
	if len(duplicateChunks) != 2 || !reflect.DeepEqual(duplicateChunks[0], original) ||
		len(duplicateChunks[1].Addresses) != 3 || duplicateChunks[1].Addresses[2] != original.Addresses[0] {
		t.Fatalf("duplicate chunks = %+v", duplicateChunks)
	}

	mixedConn := newSnapshotTestConn()
	mixed := wrapE2ESnapshotWriter(context.Background(), "target", mixedConn)
	if n, err := mixed.Write(frame); err != nil || n != len(frame) {
		t.Fatalf("mixed Write = %d, %v", n, err)
	}
	mixedChunks := mixedConn.decodeSnapshots(t)
	if len(mixedChunks) != 3 || !reflect.DeepEqual(mixedChunks[0], original) ||
		mixedChunks[1].Revision != 9 || mixedChunks[2].Revision != 10 ||
		mixedChunks[1].Complete || !mixedChunks[2].Complete {
		t.Fatalf("mixed-revision chunks = %+v", mixedChunks)
	}

	malformedConn := newSnapshotTestConn()
	malformed := wrapE2ESnapshotWriter(context.Background(), "target", malformedConn)
	if n, err := malformed.Write(frame); err != nil || n != len(frame) {
		t.Fatalf("malformed Write = %d, %v", n, err)
	}
	malformedChunks := malformedConn.decodeSnapshots(t)
	if len(malformedChunks) != 2 || !reflect.DeepEqual(malformedChunks[0], original) ||
		len(malformedChunks[1].Addresses) != 1 || malformedChunks[1].Addresses[0] != "not-an-ip" {
		t.Fatalf("malformed chunks = %+v", malformedChunks)
	}

	recoveredConn := newSnapshotTestConn()
	recovered := wrapE2ESnapshotWriter(context.Background(), "target", recoveredConn)
	if n, err := recovered.Write(frame); err != nil || n != len(frame) {
		t.Fatalf("recovered Write = %d, %v", n, err)
	}
	recoveredChunks := recoveredConn.decodeSnapshots(t)
	if len(recoveredChunks) != 1 || recoveredChunks[0].Revision != original.Revision ||
		len(recoveredChunks[0].Addresses) != len(original.Addresses) {
		t.Fatalf("recovered chunks = %+v", recoveredChunks)
	}
}
