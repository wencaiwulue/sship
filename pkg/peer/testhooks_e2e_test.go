//go:build e2e

package peer

import (
	"errors"
	"strings"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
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
