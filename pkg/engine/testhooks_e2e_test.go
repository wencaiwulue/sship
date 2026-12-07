//go:build e2e

package engine

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

type e2eCloseConn struct {
	net.Conn
	err     error
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *e2eCloseConn) Close() error {
	if c.started != nil {
		c.once.Do(func() { close(c.started) })
	}
	if c.release != nil {
		<-c.release
	}
	if c.Conn != nil {
		_ = c.Conn.Close()
	}
	return c.err
}

func assertE2EFaultMarkers(t *testing.T, hook *logtest.Hook, want int) {
	t.Helper()
	count := 0
	for _, entry := range hook.AllEntries() {
		if entry.Message == "e2e: interrupted one active data stream" {
			count++
		}
	}
	if count != want {
		t.Fatalf("fault markers = %d, want %d; entries: %+v", count, want, hook.AllEntries())
	}
}

func newE2ECloseFixture(t *testing.T, conn *e2eCloseConn) (*e2eDataTracker, net.Conn, *logtest.Hook) {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	conn.Conn = left
	logger := log.StandardLogger()
	originalHooks := make(log.LevelHooks, len(logger.Hooks))
	for level, hooks := range logger.Hooks {
		originalHooks[level] = append([]log.Hook(nil), hooks...)
	}
	hook := logtest.NewGlobal()
	t.Cleanup(func() {
		hook.Reset()
		logger.ReplaceHooks(originalHooks)
	})
	tracker := &e2eDataTracker{streams: make(map[*e2eDataStream]struct{})}
	return tracker, tracker.wrap(conn), hook
}

func TestE2EStartFailureReturnsAcquiredRuntimeForCleanup(t *testing.T) {
	oldNewStackRuntime := newStackRuntime
	t.Cleanup(func() { newStackRuntime = oldNewStackRuntime })
	acquired := &stackRuntime{}
	calls := 0
	newStackRuntime = func(context.Context, net.Conn, uint32) (*stackRuntime, error) {
		calls++
		return acquired, nil
	}
	installE2EStartFailure()
	runtime, err := newStackRuntime(context.Background(), nil, 1500)
	if calls != 1 || runtime != acquired {
		t.Fatalf("wrapped newStackRuntime calls/runtime = %d/%p, want 1/%p", calls, runtime, acquired)
	}
	if err == nil || err.Error() != "e2e: injected start failure" {
		t.Fatalf("start fault error = %v", err)
	}
}

func TestE2EDataFaultDoesNotReportFailedClose(t *testing.T) {
	tracker, _, hook := newE2ECloseFixture(t, &e2eCloseConn{err: errors.New("close failed")})
	tracker.interruptOne()
	assertE2EFaultMarkers(t, hook, 0)
}

func TestE2EDataNormalCloseWinsFaultMarkerRace(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	tracker, stream, hook := newE2ECloseFixture(t, &e2eCloseConn{started: started, release: release})
	normalDone := make(chan error, 1)
	go func() { normalDone <- stream.Close() }()
	<-started
	faultDone := make(chan struct{})
	go func() {
		tracker.interruptOne()
		close(faultDone)
	}()
	close(release)
	if err := <-normalDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-faultDone:
	case <-time.After(time.Second):
		t.Fatal("fault did not join concurrent normal close")
	}
	assertE2EFaultMarkers(t, hook, 0)
}

func TestE2EDataFaultReportsOnlySuccessfulFaultClose(t *testing.T) {
	tracker, _, hook := newE2ECloseFixture(t, &e2eCloseConn{})
	tracker.interruptOne()
	assertE2EFaultMarkers(t, hook, 1)
}
