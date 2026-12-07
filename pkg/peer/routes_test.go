package peer

import (
	"bytes"
	"errors"
	"net"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"

	"github.com/wencaiwulue/sship/internal/lifecycle"
)

type routeRecorder struct {
	mu         sync.Mutex
	added      []string
	deleted    []string
	operations []string
	addErrors  map[string][]error
	foreign    map[string]bool
	delErrors  map[string][]error
	calls      chan string

	deleteStarted chan string
	deleteGate    chan struct{}
}

func newTestRouteManager(t *testing.T, device string) (*PeerRouteManager, *routeRecorder) {
	t.Helper()
	recorder := &routeRecorder{calls: make(chan string, 128)}
	oldAdd, oldDelete := addPeerHostRoute, deletePeerHostRoute
	addPeerHostRoute = func(gotDevice string, address net.IP) (bool, error) {
		if gotDevice != device {
			t.Errorf("add device = %q, want %q", gotDevice, device)
		}
		return recorder.add(address)
	}
	deletePeerHostRoute = func(gotDevice string, address net.IP) error {
		if gotDevice != device {
			t.Errorf("delete device = %q, want %q", gotDevice, device)
		}
		return recorder.delete(address)
	}
	manager := newPeerRouteManager(device)
	t.Cleanup(func() {
		_ = manager.Close()
		addPeerHostRoute, deletePeerHostRoute = oldAdd, oldDelete
	})
	return manager, recorder
}

func (r *routeRecorder) add(address net.IP) (bool, error) {
	value := address.String()
	r.mu.Lock()
	r.added = append(r.added, value)
	r.operations = append(r.operations, "add "+value)
	var err error
	if remaining := r.addErrors[value]; len(remaining) > 0 {
		err = remaining[0]
		r.addErrors[value] = remaining[1:]
	}
	installed := !r.foreign[value]
	r.mu.Unlock()
	r.calls <- "add " + value
	return installed, err
}

func (r *routeRecorder) delete(address net.IP) error {
	value := address.String()
	r.mu.Lock()
	r.deleted = append(r.deleted, value)
	r.operations = append(r.operations, "delete "+value)
	var err error
	if remaining := r.delErrors[value]; len(remaining) > 0 {
		err = remaining[0]
		r.delErrors[value] = remaining[1:]
	}
	started, gate := r.deleteStarted, r.deleteGate
	r.mu.Unlock()
	r.calls <- "delete " + value
	if started != nil {
		started <- value
	}
	if gate != nil {
		<-gate
	}
	return err
}

func (r *routeRecorder) failAdds(address string, errs ...error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.addErrors == nil {
		r.addErrors = make(map[string][]error)
	}
	r.addErrors[address] = append(r.addErrors[address], errs...)
}

func (r *routeRecorder) preseedForeign(address string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.foreign == nil {
		r.foreign = make(map[string]bool)
	}
	r.foreign[address] = true
}

func (r *routeRecorder) failDeletes(address string, errs ...error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.delErrors == nil {
		r.delErrors = make(map[string][]error)
	}
	r.delErrors[address] = append(r.delErrors[address], errs...)
}

func (r *routeRecorder) snapshot() (added, deleted, operations []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.added...), append([]string(nil), r.deleted...), append([]string(nil), r.operations...)
}

func (r *routeRecorder) drainCalls() {
	for {
		select {
		case <-r.calls:
		default:
			return
		}
	}
}

func (r *routeRecorder) nextCall(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-r.calls:
		if got != want {
			t.Fatalf("route call = %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for route call %q", want)
	}
}

type fakePeerRouteTimer struct {
	delay   time.Duration
	ch      chan time.Time
	stopped chan struct{}
	once    sync.Once
}

func (t *fakePeerRouteTimer) channel() <-chan time.Time { return t.ch }

func (t *fakePeerRouteTimer) stop() bool {
	t.once.Do(func() { close(t.stopped) })
	return true
}

type fakePeerRouteTimers struct {
	mu      sync.Mutex
	timers  []*fakePeerRouteTimer
	created chan int
}

func installFakePeerRouteTimers(t *testing.T) *fakePeerRouteTimers {
	t.Helper()
	fake := &fakePeerRouteTimers{created: make(chan int, 128)}
	oldNewTimer := newPeerRouteTimer
	newPeerRouteTimer = func(delay time.Duration) peerRouteTimer {
		timer := &fakePeerRouteTimer{delay: delay, ch: make(chan time.Time, 1), stopped: make(chan struct{})}
		fake.mu.Lock()
		fake.timers = append(fake.timers, timer)
		index := len(fake.timers) - 1
		fake.mu.Unlock()
		fake.created <- index
		return timer
	}
	t.Cleanup(func() { newPeerRouteTimer = oldNewTimer })
	return fake
}

func (f *fakePeerRouteTimers) wait(t *testing.T, index int) *fakePeerRouteTimer {
	t.Helper()
	for {
		select {
		case created := <-f.created:
			if created == index {
				f.mu.Lock()
				timer := f.timers[index]
				f.mu.Unlock()
				return timer
			}
			if created > index {
				t.Fatalf("timer %d created while waiting for timer %d", created, index)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for timer %d", index)
		}
	}
}

func TestRouteManagerReconcileObservationUsesEffectiveDesiredSet(t *testing.T) {
	oldHook := peerRouteReconcileHook
	t.Cleanup(func() { peerRouteReconcileHook = oldHook })
	var observed []string
	peerRouteReconcileHook = func(addresses []string, err error) {
		if err != nil {
			t.Errorf("observation error = %v", err)
		}
		observed = append([]string(nil), addresses...)
	}
	manager, _ := newTestRouteManager(t, "tun0")
	manager.SetOwnAddress("198.18.0.23")
	if err := manager.Reconcile([]string{"198.18.0.23", "198.18.0.2"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"198.18.0.2"}; !reflect.DeepEqual(observed, want) {
		t.Fatalf("observed desired routes = %v, want own address excluded %v", observed, want)
	}
}

func TestRouteManagerAddsAndDeletesOnlyOwnedPeers(t *testing.T) {
	manager, recorder := newTestRouteManager(t, "tun0")
	if err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.3"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
		t.Fatal(err)
	}
	added, deleted, _ := recorder.snapshot()
	if want := []string{"198.18.0.2", "198.18.0.3"}; !reflect.DeepEqual(added, want) {
		t.Fatalf("Add calls = %v, want %v", added, want)
	}
	if want := []string{"198.18.0.3"}; !reflect.DeepEqual(deleted, want) {
		t.Fatalf("Delete calls = %v, want %v", deleted, want)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRouteManagerAddsBeforeDeleting(t *testing.T) {
	manager, recorder := newTestRouteManager(t, "tun0")
	if err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.3"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.4"}); err != nil {
		t.Fatal(err)
	}
	_, _, operations := recorder.snapshot()
	want := []string{
		"add 198.18.0.2", "add 198.18.0.3",
		"add 198.18.0.4", "delete 198.18.0.3",
	}
	if !reflect.DeepEqual(operations, want) {
		t.Fatalf("route operations = %v, want %v", operations, want)
	}
}

func TestRouteManagerExcludesOwnAddressAndEmptySnapshotDeletesOnlyOwned(t *testing.T) {
	manager, recorder := newTestRouteManager(t, "tun0")
	manager.SetOwnAddress("198.18.0.2")
	if err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.3"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Reconcile(nil); err != nil {
		t.Fatal(err)
	}
	added, deleted, _ := recorder.snapshot()
	if want := []string{"198.18.0.3"}; !reflect.DeepEqual(added, want) {
		t.Fatalf("Add calls = %v, want %v", added, want)
	}
	if want := []string{"198.18.0.3"}; !reflect.DeepEqual(deleted, want) {
		t.Fatalf("Delete calls = %v, want only the owned peer %v", deleted, want)
	}
}

func TestRouteManagerRejectsInvalidSnapshotWithoutChanges(t *testing.T) {
	manager, recorder := newTestRouteManager(t, "tun0")
	for _, addresses := range [][]string{
		{"198.18.0.2", "not-an-ip", "198.18.0.3"},
		{"198.18.0.2", "198.18.0.2"},
		{"2001:db8::1"},
	} {
		if err := manager.Reconcile(addresses); err == nil {
			t.Fatalf("Reconcile(%v) succeeded, want validation error", addresses)
		}
	}
	added, deleted, _ := recorder.snapshot()
	if len(added) != 0 || len(deleted) != 0 {
		t.Fatalf("invalid snapshots changed routes: added=%v deleted=%v", added, deleted)
	}
}

func TestRouteManagerAddFailureDoesNotBecomeOwned(t *testing.T) {
	installFakePeerRouteTimers(t)
	manager, recorder := newTestRouteManager(t, "tun0")
	addErr := errors.New("add failed")
	recorder.failAdds("198.18.0.2", addErr)
	if err := manager.Reconcile([]string{"198.18.0.2"}); !errors.Is(err, addErr) {
		t.Fatalf("Reconcile error = %v, want %v", err, addErr)
	}
	if err := manager.Reconcile(nil); err != nil {
		t.Fatal(err)
	}
	_, deleted, _ := recorder.snapshot()
	if len(deleted) != 0 {
		t.Fatalf("deleted unowned route after add failure: %v", deleted)
	}
	if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
		t.Fatal(err)
	}
	added, _, _ := recorder.snapshot()
	if want := []string{"198.18.0.2", "198.18.0.2"}; !reflect.DeepEqual(added, want) {
		t.Fatalf("Add calls = %v, want failed add retried by new snapshot %v", added, want)
	}
}

func TestRouteManagerLogsUnsyncedAddressAndError(t *testing.T) {
	logger := logrus.StandardLogger()
	oldHooks := logger.Hooks
	hook := logtest.NewGlobal()
	t.Cleanup(func() { logger.ReplaceHooks(oldHooks) })
	manager, recorder := newTestRouteManager(t, "tun0")
	addErr := errors.New("injected route diagnostic")
	recorder.failAdds("198.18.0.2", addErr)
	if err := manager.Reconcile([]string{"198.18.0.2"}); !errors.Is(err, addErr) {
		t.Fatalf("Reconcile error = %v, want %v", err, addErr)
	}
	for _, entry := range hook.AllEntries() {
		if strings.Contains(entry.Message, "198.18.0.2") && strings.Contains(entry.Message, addErr.Error()) {
			return
		}
	}
	t.Fatalf("no reconciliation log contained unsynced address and error: %#v", hook.AllEntries())
}

func TestRouteManagerForeignRouteIsNeverOwnedOrDeleted(t *testing.T) {
	for _, platform := range []string{"linux", "darwin", "freebsd", "openbsd", "windows"} {
		t.Run(platform, func(t *testing.T) {
			manager, recorder := newTestRouteManager(t, "tun0")
			recorder.preseedForeign("198.18.0.2")
			err := manager.Reconcile([]string{"198.18.0.2"})
			if !errors.Is(err, ErrPeerHostRouteExists) {
				t.Fatalf("Reconcile error = %v, want ErrPeerHostRouteExists", err)
			}
			if !strings.Contains(err.Error(), "198.18.0.2") {
				t.Fatalf("Reconcile error = %q, want unsynced address", err)
			}
			if err := manager.Reconcile(nil); err != nil {
				t.Fatalf("peer removal returned %v", err)
			}
			if err := manager.Close(); err != nil {
				t.Fatalf("Close returned %v", err)
			}
			added, deleted, _ := recorder.snapshot()
			if want := []string{"198.18.0.2"}; !reflect.DeepEqual(added, want) {
				t.Fatalf("Add calls = %v, want one non-destructive probe %v", added, want)
			}
			if len(deleted) != 0 {
				t.Fatalf("foreign route deleted after peer removal or Close: %v", deleted)
			}
		})
	}
}

func TestRouteManagerDeleteFailureRetries(t *testing.T) {
	timers := installFakePeerRouteTimers(t)
	manager, recorder := newTestRouteManager(t, "tun0")
	if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
		t.Fatal(err)
	}
	deleteErr := errors.New("delete failed")
	recorder.failDeletes("198.18.0.2", deleteErr)
	if err := manager.Reconcile(nil); !errors.Is(err, deleteErr) {
		t.Fatalf("Reconcile error = %v, want %v", err, deleteErr)
	}
	timer := timers.wait(t, 0)
	recorder.drainCalls()
	timer.ch <- time.Now()
	recorder.nextCall(t, "delete 198.18.0.2")
	if err := manager.Reconcile(nil); err != nil {
		t.Fatal(err)
	}
	_, deleted, _ := recorder.snapshot()
	if want := []string{"198.18.0.2", "198.18.0.2"}; !reflect.DeepEqual(deleted, want) {
		t.Fatalf("Delete calls = %v, want failed delete and retry %v", deleted, want)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	_, deleted, _ = recorder.snapshot()
	if len(deleted) != 2 {
		t.Fatalf("Close deleted an already removed route: %v", deleted)
	}
}

func TestRouteManagerRetryBackoffIsCapped(t *testing.T) {
	timers := installFakePeerRouteTimers(t)
	manager, recorder := newTestRouteManager(t, "tun0")
	addErr := errors.New("persistent add failure")
	for range 7 {
		recorder.failAdds("198.18.0.2", addErr)
	}
	if err := manager.Reconcile([]string{"198.18.0.2"}); !errors.Is(err, addErr) {
		t.Fatalf("Reconcile error = %v, want %v", err, addErr)
	}
	delays := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second,
		8 * time.Second, 16 * time.Second, 30 * time.Second,
	}
	for attempt, wantDelay := range delays {
		timer := timers.wait(t, attempt)
		if timer.delay != wantDelay {
			t.Fatalf("retry delay %d = %v, want %v", attempt, timer.delay, wantDelay)
		}
		recorder.drainCalls()
		timer.ch <- time.Now()
		recorder.nextCall(t, "add 198.18.0.2")
	}
	last := timers.wait(t, len(delays))
	if last.delay != 30*time.Second {
		t.Fatalf("capped retry delay = %v, want 30s", last.delay)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-last.stopped:
	default:
		t.Fatal("Close did not stop pending retry timer")
	}
}

func TestRouteManagerNewSnapshotReplacesRetry(t *testing.T) {
	timers := installFakePeerRouteTimers(t)
	manager, recorder := newTestRouteManager(t, "tun0")
	addErr := errors.New("add failed")
	recorder.failAdds("198.18.0.2", addErr)
	if err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.3"}); !errors.Is(err, addErr) {
		t.Fatalf("Reconcile error = %v, want %v", err, addErr)
	}
	oldTimer := timers.wait(t, 0)
	if err := manager.Reconcile([]string{"198.18.0.3"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-oldTimer.stopped:
	default:
		t.Fatal("new snapshot did not stop the old retry timer")
	}
	recorder.drainCalls()
	oldTimer.ch <- time.Now()
	if err := manager.Reconcile([]string{"198.18.0.3"}); err != nil {
		t.Fatal(err)
	}
	added, deleted, _ := recorder.snapshot()
	if want := []string{"198.18.0.2", "198.18.0.3"}; !reflect.DeepEqual(added, want) {
		t.Fatalf("stale retry added routes: added=%v, want %v", added, want)
	}
	if len(deleted) != 0 {
		t.Fatalf("new snapshot deleted unexpected routes: %v", deleted)
	}
}

func waitPeerRouteCloseCallers(t *testing.T, want int, release func()) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		got := bytes.Count(buf[:n], []byte("(*PeerRouteManager).Close("))
		if got == want {
			return
		}
		if got > want || time.Now().After(deadline) {
			release()
			t.Fatalf("goroutines inside PeerRouteManager.Close = %d, want %d\n%s", got, want, buf[:n])
		}
		runtime.Gosched()
	}
}

func TestRouteManagerCloseAggregatesErrorsAndJoinsActor(t *testing.T) {
	manager, recorder := newTestRouteManager(t, "tun0")
	if err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.3"}); err != nil {
		t.Fatal(err)
	}
	firstErr, secondErr := errors.New("first cleanup failure"), errors.New("second cleanup failure")
	recorder.failDeletes("198.18.0.2", firstErr)
	recorder.failDeletes("198.18.0.3", secondErr)
	recorder.deleteStarted = make(chan string, 2)
	recorder.deleteGate = make(chan struct{})
	releaseGate := sync.OnceFunc(func() { close(recorder.deleteGate) })
	t.Cleanup(releaseGate)

	const closers = 6
	returned := make(chan error, closers)
	go func() { returned <- manager.Close() }()
	select {
	case address := <-recorder.deleteStarted:
		if address != "198.18.0.2" {
			t.Fatalf("first cleanup delete = %q", address)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not begin route cleanup")
	}
	// Keep the first cleanup blocked until every other caller has observably
	// entered Close. This exercises concurrent joining, not sequential repeats.
	for range closers - 1 {
		go func() { returned <- manager.Close() }()
	}
	waitPeerRouteCloseCallers(t, closers, releaseGate)
	select {
	case err := <-returned:
		t.Fatalf("Close returned before route cleanup completed: %v", err)
	default:
	}
	releaseGate()
	for range closers {
		select {
		case err := <-returned:
			if !errors.Is(err, firstErr) || !errors.Is(err, secondErr) {
				t.Errorf("Close error = %v, want both cleanup failures", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not join the actor")
		}
	}
	_, deleted, _ := recorder.snapshot()
	if want := []string{"198.18.0.2", "198.18.0.3"}; !reflect.DeepEqual(deleted, want) {
		t.Fatalf("concurrent Close calls deleted %v, want each route once", deleted)
	}
	if err := manager.Close(); !errors.Is(err, firstErr) || !errors.Is(err, secondErr) {
		t.Fatalf("repeated Close error = %v, want stable joined error", err)
	}
	if err := manager.Reconcile([]string{"198.18.0.4"}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Reconcile after Close error = %v, want net.ErrClosed", err)
	}
	manager.SetOwnAddress("198.18.0.2")
}

func TestRouteManagerAddPanicCompletesPendingCallers(t *testing.T) {
	manager, _ := newTestRouteManager(t, "tun0")
	addPeerHostRoute = func(string, net.IP) (bool, error) { panic("route add boom") }
	assertRouteManagerPanicDoesNotHang(t, manager, []string{"198.18.0.2"}, "route add boom")
}

func TestRouteManagerPanicCleansPreviouslyOwnedRoutes(t *testing.T) {
	manager, recorder := newTestRouteManager(t, "tun0")
	if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
		t.Fatal(err)
	}
	addPeerHostRoute = func(_ string, address net.IP) (bool, error) {
		if address.String() == "198.18.0.3" {
			panic("later route add boom")
		}
		return recorder.add(address)
	}
	err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.3"})
	var panicErr *lifecycle.PanicError
	if !errors.As(err, &panicErr) || panicErr.Value != "later route add boom" {
		t.Fatalf("Reconcile error = %v, want injected panic", err)
	}
	_, deleted, _ := recorder.snapshot()
	if want := []string{"198.18.0.2"}; !reflect.DeepEqual(deleted, want) {
		t.Fatalf("post-panic cleanup deleted %v, want previously owned route %v", deleted, want)
	}
}

func TestRouteManagerDeletePanicCompletesPendingCallers(t *testing.T) {
	manager, _ := newTestRouteManager(t, "tun0")
	if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
		t.Fatal(err)
	}
	deletePeerHostRoute = func(string, net.IP) error { panic("route delete boom") }
	assertRouteManagerPanicDoesNotHang(t, manager, nil, "route delete boom")
}

func assertRouteManagerPanicDoesNotHang(t *testing.T, manager *PeerRouteManager, addresses []string, want any) {
	t.Helper()
	reconciled := make(chan error, 1)
	go func() { reconciled <- manager.Reconcile(addresses) }()
	var panicErr *lifecycle.PanicError
	select {
	case err := <-reconciled:
		if !errors.As(err, &panicErr) || panicErr.Value != want || panicErr.Worker != "peer-route-manager" || len(panicErr.Stack) == 0 {
			t.Fatalf("Reconcile error = %#v, want original peer-route-manager panic %v", err, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Reconcile remained pending after route panic")
	}
	closed := make(chan error, 1)
	go func() { closed <- manager.Close() }()
	select {
	case err := <-closed:
		if !errors.As(err, &panicErr) || panicErr.Value != want {
			t.Fatalf("Close error = %v, want original route panic", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung after route panic")
	}
	select {
	case err := <-reconciled:
		t.Fatalf("unexpected second Reconcile result: %v", err)
	default:
	}
	if err := manager.Reconcile(addresses); !errors.As(err, &panicErr) || panicErr.Value != want {
		t.Fatalf("Reconcile after panic = %v, want stable terminal panic", err)
	}
}
