//go:build e2e

package peer

import (
	"context"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/internal/lifecycle"
)

// installE2EReconcileTrace observes production reconciliation synchronously.
// It never changes the desired set, errors, retries, or route ownership.
func installE2EReconcileTrace() {
	peerRouteReconcileHook = func(addresses []string, err error) {
		log.Warnf("e2e: peer route reconcile complete addresses=[%s] error=%v", strings.Join(addresses, ","), err)
	}
}

// installE2ERegistrationOverrides changes only the outgoing registration in an
// e2e process. No lease files or production configuration defaults are changed.
func installE2ERegistrationOverrides() {
	clientID := os.Getenv("SSHIP_E2E_CLIENT_ID")
	preferredAddress := os.Getenv("SSHIP_E2E_PREFERRED_ADDRESS")
	registerRequestHook = func(request *RegisterRequest) {
		if clientID != "" {
			request.ClientID = clientID
		}
		if preferredAddress != "" {
			request.PreferredAddress = preferredAddress
		}
	}
}

func e2eControlStreamHook(actor *lifecycle.Actor, control net.Conn) error {
	signalCtx, stop := signal.NotifyContext(actor.Context(), syscall.SIGUSR1)
	if !actor.Go("e2e-control-fault-signal", func(ctx context.Context) {
		defer stop()
		select {
		case <-ctx.Done():
			return
		case <-signalCtx.Done():
			if ctx.Err() != nil {
				return
			}
			log.Warn("e2e: closing peer control stream")
			_ = closeClientStream(control)
		}
	}) {
		stop()
		return net.ErrClosed
	}
	return nil
}

func init() {
	if os.Getenv("SSHIP_E2E_CLIENT_ID") != "" || os.Getenv("SSHIP_E2E_PREFERRED_ADDRESS") != "" {
		installE2ERegistrationOverrides()
	}
	if os.Getenv("SSHIP_E2E_CLOSE_CONTROL") == "1" {
		controlStreamHook = e2eControlStreamHook
	}
	if os.Getenv("SSHIP_E2E_TRACE_RECONCILE") == "1" {
		installE2EReconcileTrace()
	}
}
