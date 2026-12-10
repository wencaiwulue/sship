package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/wencaiwulue/sship/pkg/peer"
)

const snapshotTestTimeout = 2 * time.Second

func TestSnapshotConstructorCopiesAddresses(t *testing.T) {
	addresses := []string{"198.18.0.3", "198.18.0.2"}
	snapshot := Snapshot(addresses, 42)
	addresses[0] = "198.18.0.99"

	if snapshot.Version != peer.ControlProtocolVersion {
		t.Fatalf("Version = %d, want %d", snapshot.Version, peer.ControlProtocolVersion)
	}
	if snapshot.Revision != 42 {
		t.Fatalf("Revision = %d, want 42", snapshot.Revision)
	}
	if !snapshot.Complete {
		t.Fatal("Complete = false, want true")
	}
	if got, want := fmt.Sprint(snapshot.Addresses), "[198.18.0.3 198.18.0.2]"; got != want {
		t.Fatalf("Addresses = %s, want %s", got, want)
	}
}

func TestSnapshotWriterWritesChunksInOrder(t *testing.T) {
	conn := newSnapshotTestConn()
	writer := newSnapshotWriter(context.Background(), conn)
	if !writer.Offer(Snapshot(testSnapshotAddresses(129), 7)) {
		t.Fatal("Offer rejected")
	}
	conn.waitWrites(t, 2)
	if err := writer.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}

	chunks := conn.decodeSnapshots(t)
	if len(chunks) != 2 {
		t.Fatalf("chunk count = %d, want 2", len(chunks))
	}
	for i, chunk := range chunks {
		if chunk.Revision != 7 {
			t.Fatalf("chunk %d revision = %d, want 7", i, chunk.Revision)
		}
	}
	if len(chunks[0].Addresses) != peer.SnapshotChunkSize || chunks[0].Complete {
		t.Fatalf("first chunk has %d addresses, complete=%v", len(chunks[0].Addresses), chunks[0].Complete)
	}
	if len(chunks[1].Addresses) != 1 || !chunks[1].Complete {
		t.Fatalf("last chunk has %d addresses, complete=%v", len(chunks[1].Addresses), chunks[1].Complete)
	}
	addresses := append(append([]string(nil), chunks[0].Addresses...), chunks[1].Addresses...)
	wantAddresses := testSnapshotAddresses(129)
	sort.Strings(wantAddresses)
	for i, address := range addresses {
		if address != wantAddresses[i] {
			t.Fatalf("address %d = %q, want %q", i, address, wantAddresses[i])
		}
	}
}

func TestSnapshotWriterDoesNotInterleaveSnapshots(t *testing.T) {
	conn := newGatedWriteConn()
	writer := newSnapshotWriter(context.Background(), conn)
	first := Snapshot(testSnapshotAddresses(129), 1)
	if !writer.Offer(first) {
		t.Fatal("initial Offer rejected")
	}
	// Mutating the caller's snapshot while its first write is blocked must not
	// change either the current or pending writer state.
	first.Addresses[0] = "not-an-ip"
	conn.waitWriteStarted(t)
	if !writer.Offer(Snapshot([]string{"198.18.200.2"}, 2)) {
		t.Fatal("second Offer rejected")
	}
	conn.releaseWrite()
	conn.waitWrites(t, 3)
	if err := writer.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}

	chunks := conn.decodeSnapshots(t)
	if len(chunks) != 3 {
		t.Fatalf("chunk count = %d, want 3", len(chunks))
	}
	if chunks[0].Revision != 1 || chunks[0].Complete || len(chunks[0].Addresses) != peer.SnapshotChunkSize {
		t.Fatalf("first chunk = revision %d, %d addresses, complete=%v", chunks[0].Revision, len(chunks[0].Addresses), chunks[0].Complete)
	}
	if chunks[1].Revision != 1 || !chunks[1].Complete || len(chunks[1].Addresses) != 1 {
		t.Fatalf("second chunk = revision %d, %d addresses, complete=%v", chunks[1].Revision, len(chunks[1].Addresses), chunks[1].Complete)
	}
	if chunks[2].Revision != 2 || !chunks[2].Complete || fmt.Sprint(chunks[2].Addresses) != "[198.18.200.2]" {
		t.Fatalf("third chunk = %+v, want complete revision 2", chunks[2])
	}
}

func TestSnapshotWriterCoalescesPendingSnapshots(t *testing.T) {
	conn := newGatedWriteConn()
	writer := newSnapshotWriter(context.Background(), conn)
	if !writer.Offer(Snapshot([]string{"198.18.0.2"}, 1)) {
		t.Fatal("initial Offer rejected")
	}
	conn.waitWriteStarted(t)

	offersDone := make(chan bool, 1)
	go func() {
		for revision := uint64(2); revision <= 10; revision++ {
			if !writer.Offer(Snapshot([]string{"198.18.0.2"}, revision)) {
				offersDone <- false
				return
			}
		}
		offersDone <- true
	}()
	select {
	case ok := <-offersDone:
		if !ok {
			conn.releaseWrite()
			_ = writer.Close()
			t.Fatal("Offer rejected while a write was blocked")
		}
	case <-time.After(snapshotTestTimeout):
		conn.releaseWrite()
		_ = writer.Close()
		t.Fatal("Offer blocked behind the current write")
	}

	conn.releaseWrite()
	conn.waitWrites(t, 2)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	chunks := conn.decodeSnapshots(t)
	if len(chunks) != 2 {
		t.Fatalf("chunk count = %d, want only current and newest pending", len(chunks))
	}
	if chunks[0].Revision != 1 || chunks[1].Revision != 10 {
		t.Fatalf("written revisions = [%d %d], want [1 10]", chunks[0].Revision, chunks[1].Revision)
	}
}

func TestSnapshotWriterWritesQueuedMessagesOldestFirst(t *testing.T) {
	conn := newGatedWriteConn()
	writer := newSnapshotWriter(context.Background(), conn)
	// The last two are offered back to back while the first write is blocked.
	messages := []peer.LeaseMessage{
		{Type: peer.LeaseProbe, ProbeID: 1},
		{Type: peer.LeaseRenewAck, RenewID: 4, LeaseTTLSeconds: 60},
		{Type: peer.LeaseProbe, ProbeID: 2},
	}
	if !writer.OfferMessage(messages[0]) {
		t.Fatal("first OfferMessage rejected")
	}
	conn.waitWriteStarted(t)
	for _, message := range messages[1:] {
		if !writer.OfferMessage(message) {
			t.Fatal("OfferMessage rejected while a write was blocked")
		}
	}

	conn.releaseWrite()
	conn.waitWrites(t, len(messages))
	if err := writer.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}

	conn.mu.Lock()
	stream := bytes.Join(conn.writes, nil)
	conn.mu.Unlock()
	reader := bytes.NewReader(stream)
	var written []peer.LeaseMessage
	for reader.Len() > 0 {
		var lease peer.LeaseMessage
		if err := peer.ReadControlMessage(reader, &lease); err != nil {
			t.Fatalf("decode lease message %d: %v", len(written), err)
		}
		written = append(written, lease)
	}
	if len(written) != len(messages) {
		t.Fatalf("written messages = %v, want all %d in offer order", written, len(messages))
	}
	for i, message := range messages {
		if written[i] != message {
			t.Fatalf("message %d = %#v, want %#v", i, written[i], message)
		}
	}
}

func TestSnapshotWriterPropagatesFailures(t *testing.T) {
	t.Run("malformed snapshot", func(t *testing.T) {
		conn := newSnapshotTestConn()
		writer := newSnapshotWriter(context.Background(), conn)
		if !writer.Offer(Snapshot([]string{"not-an-ip"}, 1)) {
			t.Fatal("Offer rejected")
		}
		waitSnapshotWriterDone(t, writer)
		if err := writer.Close(); err == nil || !strings.Contains(err.Error(), "invalid snapshot address") {
			t.Fatalf("Close = %v, want snapshot validation error", err)
		}
	})

	t.Run("control write", func(t *testing.T) {
		writeErr := errors.New("control write failed")
		conn := &snapshotWriteErrorConn{snapshotTestConn: newSnapshotTestConn(), err: writeErr}
		writer := newSnapshotWriter(context.Background(), conn)
		if !writer.Offer(Snapshot([]string{"198.18.0.2"}, 1)) {
			t.Fatal("Offer rejected")
		}
		waitSnapshotWriterDone(t, writer)
		if err := writer.Close(); !errors.Is(err, writeErr) {
			t.Fatalf("Close = %v, want write error", err)
		}
	})

	t.Run("short write", func(t *testing.T) {
		conn := &snapshotShortWriteConn{snapshotTestConn: newSnapshotTestConn()}
		writer := newSnapshotWriter(context.Background(), conn)
		if !writer.Offer(Snapshot([]string{"198.18.0.2"}, 1)) {
			t.Fatal("Offer rejected")
		}
		waitSnapshotWriterDone(t, writer)
		if err := writer.Close(); !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("Close = %v, want io.ErrShortWrite", err)
		}
	})
}

func TestSnapshotWriterConcurrentCloseInterruptsWriteAndJoins(t *testing.T) {
	conn := newGatedWriteConn()
	writer := newSnapshotWriter(context.Background(), conn)
	if !writer.Offer(Snapshot([]string{"198.18.0.2"}, 1)) {
		t.Fatal("Offer rejected")
	}
	conn.waitWriteStarted(t)

	const callers = 8
	results := make(chan error, callers)
	start := make(chan struct{})
	var callersDone sync.WaitGroup
	for range callers {
		callersDone.Add(1)
		go func() {
			defer callersDone.Done()
			<-start
			results <- writer.Close()
		}()
	}
	close(start)
	waitSnapshotTestSignal(t, &callersDone, "concurrent Close")
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("Close = %v, want administrative close", err)
		}
	}
	conn.assertFirstWriteExited(t)
	if writer.Offer(Snapshot([]string{"198.18.0.3"}, 2)) {
		t.Fatal("Offer succeeded after Close")
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("repeated Close = %v", err)
	}
	if got := conn.closeCount(); got != 1 {
		t.Fatalf("control Close calls = %d, want 1", got)
	}
	select {
	case <-writer.actor.Done():
	default:
		t.Fatal("Close returned before the writer actor exited")
	}
}

func TestSnapshotWriterCloseJoinsCleanupErrors(t *testing.T) {
	readErr := errors.New("read deadline failed")
	writeErr := errors.New("write deadline failed")
	closeErr := errors.New("stream close failed")
	conn := &snapshotCloseErrorConn{
		snapshotTestConn: newSnapshotTestConn(),
		readErr:          readErr, writeErr: writeErr, closeErr: closeErr,
	}
	writer := newSnapshotWriter(context.Background(), conn)
	for attempt := range 2 {
		err := writer.Close()
		for _, want := range []error{readErr, writeErr, closeErr} {
			if !errors.Is(err, want) {
				t.Fatalf("Close attempt %d = %v, want %v", attempt+1, err, want)
			}
		}
	}
}

// A write that fails only because the control stream or its session is
// already closed is the normal end of a registration whose session is
// shutting down. It must not be reported as a writer failure: the control
// reader sees EOF and the registry revokes the registration.
func TestSnapshotWriterEndsCleanlyWhenControlIsClosed(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
	}{
		{"stream closed", yamux.ErrStreamClosed},
		{"session shutdown", yamux.ErrSessionShutdown},
		{"connection closed", net.ErrClosed},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := &snapshotWriteErrorConn{snapshotTestConn: newSnapshotTestConn(), err: c.err}
			writer := newSnapshotWriter(context.Background(), conn)
			if !writer.Offer(Snapshot([]string{"198.18.0.2"}, 1)) {
				t.Fatal("Offer rejected")
			}
			waitSnapshotWriterDone(t, writer)
			if err := writer.Close(); err != nil {
				t.Fatalf("Close = %v, want no error for a closed control stream", err)
			}
		})
	}
}

func TestSnapshotWriterYamuxCloseWithoutRemoteFIN(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	clientSession, err := yamux.Client(clientConn, nil)
	if err != nil {
		t.Fatal(err)
	}
	serverSession, err := yamux.Server(serverConn, nil)
	if err != nil {
		_ = clientSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	clientControl, err := clientSession.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientControl.Close() })
	serverControl, err := serverSession.Accept()
	if err != nil {
		t.Fatal(err)
	}

	writer := newSnapshotWriter(context.Background(), serverControl)
	if !writer.Offer(Snapshot([]string{"198.18.0.2"}, 1)) {
		t.Fatal("Offer rejected")
	}
	closed := make(chan error, 1)
	go func() { closed <- writer.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(snapshotTestTimeout):
		_ = clientSession.Close()
		_ = serverSession.Close()
		<-closed
		t.Fatal("Close waited for remote yamux FIN")
	}
	if clientSession.IsClosed() || serverSession.IsClosed() {
		t.Fatal("snapshot writer Close shut down the yamux session")
	}
	select {
	case <-writer.actor.Done():
	default:
		t.Fatal("real-yamux Close returned before writer exit")
	}
}

func testSnapshotAddresses(count int) []string {
	addresses := make([]string, count)
	for i := range addresses {
		addresses[i] = fmt.Sprintf("198.18.%d.%d", i/255, i%255+1)
	}
	return addresses
}

func waitSnapshotWriterDone(t *testing.T, writer *snapshotWriter) {
	t.Helper()
	select {
	case <-writer.actor.Done():
	case <-time.After(snapshotTestTimeout):
		_ = writer.Close()
		t.Fatal("snapshot writer did not exit")
	}
}

func waitSnapshotTestSignal(t *testing.T, wait *sync.WaitGroup, operation string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wait.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(snapshotTestTimeout):
		t.Fatalf("%s did not finish", operation)
	}
}

type snapshotTestConn struct {
	mu     sync.Mutex
	writes [][]byte
	wrote  chan struct{}
	closed bool
	closes int
}

func newSnapshotTestConn() *snapshotTestConn {
	return &snapshotTestConn{wrote: make(chan struct{}, 1024)}
}

func (c *snapshotTestConn) Read([]byte) (int, error) { return 0, io.EOF }

func (c *snapshotTestConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	c.writes = append(c.writes, append([]byte(nil), p...))
	c.mu.Unlock()
	c.wrote <- struct{}{}
	return len(p), nil
}

func (c *snapshotTestConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.closes++
	c.mu.Unlock()
	return nil
}

func (c *snapshotTestConn) LocalAddr() net.Addr              { return snapshotTestAddr("local") }
func (c *snapshotTestConn) RemoteAddr() net.Addr             { return snapshotTestAddr("remote") }
func (c *snapshotTestConn) SetDeadline(time.Time) error      { return nil }
func (c *snapshotTestConn) SetReadDeadline(time.Time) error  { return nil }
func (c *snapshotTestConn) SetWriteDeadline(time.Time) error { return nil }
func (c *snapshotTestConn) closeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closes
}

func (c *snapshotTestConn) waitWrites(t *testing.T, count int) {
	t.Helper()
	for range count {
		select {
		case <-c.wrote:
		case <-time.After(snapshotTestTimeout):
			t.Fatalf("did not receive %d snapshot writes before timeout", count)
		}
	}
}

func (c *snapshotTestConn) decodeSnapshots(t *testing.T) []peer.PeerSnapshot {
	t.Helper()
	c.mu.Lock()
	var stream []byte
	for _, write := range c.writes {
		stream = append(stream, write...)
	}
	c.mu.Unlock()
	reader := bytes.NewReader(stream)
	var snapshots []peer.PeerSnapshot
	for reader.Len() > 0 {
		var snapshot peer.PeerSnapshot
		if err := peer.ReadControlMessage(reader, &snapshot); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots
}

type snapshotTestAddr string

func (a snapshotTestAddr) Network() string { return "test" }
func (a snapshotTestAddr) String() string  { return string(a) }

type gatedWriteConn struct {
	*snapshotTestConn
	writeStarted chan struct{}
	released     chan struct{}
	deadline     chan struct{}
	writeExited  chan struct{}
	startOnce    sync.Once
	releaseOnce  sync.Once
	deadlineOnce sync.Once
	exitOnce     sync.Once
}

func newGatedWriteConn() *gatedWriteConn {
	return &gatedWriteConn{
		snapshotTestConn: newSnapshotTestConn(),
		writeStarted:     make(chan struct{}), released: make(chan struct{}),
		deadline: make(chan struct{}), writeExited: make(chan struct{}),
	}
}

func (c *gatedWriteConn) Write(p []byte) (int, error) {
	c.startOnce.Do(func() { close(c.writeStarted) })
	defer c.exitOnce.Do(func() { close(c.writeExited) })
	select {
	case <-c.released:
		return c.snapshotTestConn.Write(p)
	case <-c.deadline:
		return 0, os.ErrDeadlineExceeded
	}
}

func (c *gatedWriteConn) SetReadDeadline(time.Time) error {
	c.deadlineOnce.Do(func() { close(c.deadline) })
	return nil
}

func (c *gatedWriteConn) SetWriteDeadline(time.Time) error {
	c.deadlineOnce.Do(func() { close(c.deadline) })
	return nil
}

func (c *gatedWriteConn) releaseWrite() {
	c.releaseOnce.Do(func() { close(c.released) })
}

func (c *gatedWriteConn) waitWriteStarted(t *testing.T) {
	t.Helper()
	select {
	case <-c.writeStarted:
	case <-time.After(snapshotTestTimeout):
		t.Fatal("first snapshot write did not start")
	}
}

func (c *gatedWriteConn) assertFirstWriteExited(t *testing.T) {
	t.Helper()
	select {
	case <-c.writeExited:
	default:
		t.Fatal("Close returned before the blocked Write exited")
	}
}

type snapshotWriteErrorConn struct {
	*snapshotTestConn
	err error
}

func (c *snapshotWriteErrorConn) Write([]byte) (int, error) { return 0, c.err }

type snapshotShortWriteConn struct {
	*snapshotTestConn
}

func (c *snapshotShortWriteConn) Write(p []byte) (int, error) { return len(p) - 1, nil }

type snapshotCloseErrorConn struct {
	*snapshotTestConn
	readErr  error
	writeErr error
	closeErr error
}

func (c *snapshotCloseErrorConn) SetReadDeadline(time.Time) error  { return c.readErr }
func (c *snapshotCloseErrorConn) SetWriteDeadline(time.Time) error { return c.writeErr }
func (c *snapshotCloseErrorConn) Close() error {
	_ = c.snapshotTestConn.Close()
	return c.closeErr
}
