//go:build e2e

package peer

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"go.uber.org/goleak"
)

func TestE2ERegistrationOverridesForcedIdentityAndAddress(t *testing.T) {
	oldHook := registerRequestHook
	t.Cleanup(func() { registerRequestHook = oldHook })
	t.Setenv("SSHIP_E2E_CLIENT_ID", "forced-client")
	t.Setenv("SSHIP_E2E_PREFERRED_ADDRESS", "198.18.0.77")
	installE2ERegistrationOverrides()
	if registerRequestHook == nil {
		t.Fatal("registration override was not installed")
	}
	request := RegisterRequest{ClientID: "stored-client", PreferredAddress: "198.18.0.2", Share: true}
	registerRequestHook(&request)
	if request.ClientID != "forced-client" || request.PreferredAddress != "198.18.0.77" {
		t.Fatalf("overridden request = %+v", request)
	}
}

func TestE2EReconcileTraceReportsDesiredSetAndCompletion(t *testing.T) {
	oldHook := peerRouteReconcileHook
	t.Cleanup(func() { peerRouteReconcileHook = oldHook })
	logger := log.StandardLogger()
	oldHooks := logger.Hooks
	hook := logtest.NewGlobal()
	t.Cleanup(func() { logger.ReplaceHooks(oldHooks) })
	t.Setenv("SSHIP_E2E_TRACE_RECONCILE", "1")
	installE2EReconcileTrace()
	if peerRouteReconcileHook == nil {
		t.Fatal("reconcile trace was not installed")
	}
	peerRouteReconcileHook([]string{"198.18.0.2"}, nil)
	peerRouteReconcileHook(nil, errors.New("injected observation"))
	messages := hook.AllEntries()
	if len(messages) != 2 ||
		!strings.Contains(messages[0].Message, "addresses=[198.18.0.2] error=<nil>") ||
		!strings.Contains(messages[1].Message, "addresses=[] error=injected observation") {
		t.Fatalf("reconcile trace entries = %#v", messages)
	}
}

func installE2EControlWatcherForTest(t *testing.T) *peerClientFixture {
	t.Helper()
	oldHook := controlStreamHook
	t.Cleanup(func() { controlStreamHook = oldHook })
	controlStreamHook = e2eControlStreamHook
	fixture := newPeerClientFixture(t, Options{ClientID: "e2e-control"}, successfulRegistration)
	if status := waitPeerStatus(t, fixture); status.Err != nil {
		t.Fatalf("registration with control fault watcher: %v", status.Err)
	}
	return fixture
}

func TestE2EControlFaultWatcherClosesOnlyControlAndJoins(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	fixture := installE2EControlWatcherForTest(t)
	_ = waitPeerControl(t, fixture)
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	waitPeerClientDone(t, fixture.client)
	if err := fixture.client.Wait(); !errors.Is(err, ErrPeerSubscription) {
		t.Fatalf("control fault result = %v, want ErrPeerSubscription", err)
	}
	if fixture.clientSession.IsClosed() {
		t.Fatal("control-only fault closed the underlying session")
	}
	for range 2 {
		if err := fixture.client.Close(); !errors.Is(err, ErrPeerSubscription) {
			t.Fatalf("Close after control fault = %v, want terminal subscription cause", err)
		}
	}
}

func TestE2EControlFaultWatcherRepeatedCloseCancelsPendingWatcher(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	fixture := installE2EControlWatcherForTest(t)
	_ = waitPeerControl(t, fixture)
	for range 2 {
		if err := fixture.client.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
