//go:build e2e

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/pkg/peer"
)

var e2eSnapshotFaults struct {
	sync.Mutex
	failureUsed bool
	sequence    int
}

func resetE2ESnapshotFaultState() {
	e2eSnapshotFaults.Lock()
	e2eSnapshotFaults.failureUsed = false
	e2eSnapshotFaults.sequence = 0
	e2eSnapshotFaults.Unlock()
}

type e2eSnapshotWriterConn struct {
	net.Conn
	ctx          context.Context
	clientID     string
	delay        time.Duration
	gate         string
	fail         bool
	fault        string
	faultIndex   int
	faultGateDir string
	err          error

	// Optional tagged-test observations are initialized before Offer.
	delayStarted chan struct{}
	gateStarted  chan struct{}
	delayOnce    sync.Once
	gateOnce     sync.Once
}

// wrapE2ESnapshotWriter creates no goroutine. Delay, gates, failure, and
// malformed output run synchronously inside the existing snapshot-writer actor.
func wrapE2ESnapshotWriter(ctx context.Context, clientID string, control net.Conn) net.Conn {
	target := os.Getenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID")
	if target == "" || clientID != target || control == nil {
		return control
	}
	wrapped := &e2eSnapshotWriterConn{
		Conn: control, ctx: ctx, clientID: clientID, faultIndex: -1,
		gate: os.Getenv("SSHIP_E2E_WRITER_GATE"), faultGateDir: os.Getenv("SSHIP_E2E_SNAPSHOT_FAULT_GATE_DIR"),
	}
	if value := os.Getenv("SSHIP_E2E_WRITER_DELAY"); value != "" {
		delay, err := time.ParseDuration(value)
		if err != nil || delay < 0 {
			wrapped.err = fmt.Errorf("invalid SSHIP_E2E_WRITER_DELAY %q", value)
		} else {
			wrapped.delay = delay
		}
	}
	if os.Getenv("SSHIP_E2E_WRITER_FAILURE") == "1" {
		e2eSnapshotFaults.Lock()
		if !e2eSnapshotFaults.failureUsed {
			e2eSnapshotFaults.failureUsed = true
			wrapped.fail = true
		}
		e2eSnapshotFaults.Unlock()
	}
	if os.Getenv("SSHIP_E2E_SNAPSHOT_FAULT") == "sequence" {
		e2eSnapshotFaults.Lock()
		wrapped.faultIndex = e2eSnapshotFaults.sequence
		e2eSnapshotFaults.sequence++
		e2eSnapshotFaults.Unlock()
		switch wrapped.faultIndex {
		case 0:
			wrapped.fault = "duplicate"
		case 1:
			wrapped.fault = "mixed-revision"
		case 2:
			wrapped.fault = "malformed"
		}
	}
	if wrapped.err != nil || wrapped.delay != 0 || wrapped.gate != "" || wrapped.fail || wrapped.fault != "" {
		return wrapped
	}
	return control
}

func stopE2ETimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func waitE2EFile(ctx context.Context, path string) error {
	for {
		_, err := os.Stat(path)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check e2e writer gate %s: %w", path, err)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			stopE2ETimer(timer)
			return net.ErrClosed
		case <-timer.C:
		}
	}
}

func (c *e2eSnapshotWriterConn) Write(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.fail {
		log.Warnf("e2e: failing snapshot writer for %s", c.clientID)
		return 0, errors.New("e2e: injected snapshot writer failure")
	}
	if c.delay != 0 {
		log.Warnf("e2e: delaying snapshot writer for %s by %s", c.clientID, c.delay)
		if c.delayStarted != nil {
			c.delayOnce.Do(func() { close(c.delayStarted) })
		}
		timer := time.NewTimer(c.delay)
		select {
		case <-c.ctx.Done():
			stopE2ETimer(timer)
			return 0, net.ErrClosed
		case <-timer.C:
		}
	}
	if c.gate != "" {
		log.Warnf("e2e: snapshot writer for %s waiting on gate %s", c.clientID, c.gate)
		if c.gateStarted != nil {
			c.gateOnce.Do(func() { close(c.gateStarted) })
		}
		if err := waitE2EFile(c.ctx, c.gate); err != nil {
			return 0, err
		}
		log.Warnf("e2e: snapshot writer for %s released by gate %s", c.clientID, c.gate)
	}
	if c.fault == "" {
		return c.Conn.Write(p)
	}
	if err := c.writeFault(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *e2eSnapshotWriterConn) writeFault(frame []byte) error {
	reader := bytes.NewReader(frame)
	var valid peer.PeerSnapshot
	if err := peer.ReadControlMessage(reader, &valid); err != nil {
		return fmt.Errorf("decode e2e snapshot frame: %w", err)
	}
	if reader.Len() != 0 {
		return errors.New("e2e snapshot writer received more than one frame")
	}

	injected := []peer.PeerSnapshot{valid}
	switch c.fault {
	case "duplicate":
		if len(valid.Addresses) == 0 {
			return errors.New("cannot inject duplicate into an empty snapshot")
		}
		invalid := valid
		invalid.Addresses = append(append([]string(nil), valid.Addresses...), valid.Addresses[0])
		injected[0] = invalid
	case "mixed-revision":
		if len(valid.Addresses) == 0 {
			return errors.New("cannot inject mixed revisions into an empty snapshot")
		}
		first := valid
		first.Addresses = append([]string(nil), valid.Addresses...)
		first.Complete = false
		second := peer.PeerSnapshot{
			Version: peer.ControlProtocolVersion, Revision: valid.Revision + 1,
			Addresses: []string{"198.18.255.253"}, Complete: true,
		}
		injected = []peer.PeerSnapshot{first, second}
	case "malformed":
		invalid := valid
		invalid.Addresses = []string{"not-an-ip"}
		invalid.Complete = true
		injected[0] = invalid
	default:
		return fmt.Errorf("unknown e2e snapshot fault %q", c.fault)
	}

	// The client reconciles this valid complete frame before it can read the
	// injected frame. An optional per-sequence gate lets the real scenario assert
	// the installed route set before releasing the malformed frame.
	if err := peer.WriteControlMessage(c.Conn, valid); err != nil {
		return fmt.Errorf("write valid pre-fault snapshot: %w", err)
	}
	log.Warnf("e2e: valid snapshot before %s for %s sequence=%d", c.fault, c.clientID, c.faultIndex)
	if c.faultGateDir != "" {
		gate := fmt.Sprintf("%s/release-%d", c.faultGateDir, c.faultIndex)
		log.Warnf("e2e: snapshot fault for %s waiting on gate %s", c.clientID, gate)
		if err := waitE2EFile(c.ctx, gate); err != nil {
			return err
		}
	}

	var output bytes.Buffer
	for _, chunk := range injected {
		if err := peer.WriteControlMessage(&output, chunk); err != nil {
			return err
		}
	}
	log.Warnf("e2e: injected %s snapshot for %s", c.fault, c.clientID)
	n, err := c.Conn.Write(output.Bytes())
	if err != nil {
		return err
	}
	if n != output.Len() {
		return io.ErrShortWrite
	}
	return nil
}

func init() {
	if os.Getenv("SSHIP_E2E_SNAPSHOT_CLIENT_ID") != "" {
		snapshotWriterControlHook = wrapE2ESnapshotWriter
	}
}
