//go:build e2e

package peer

import (
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	log "github.com/sirupsen/logrus"
)

var e2eControlFault struct {
	mu      sync.Mutex
	control net.Conn
	once    sync.Once
}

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

func init() {
	if os.Getenv("SSHIP_E2E_CLIENT_ID") != "" || os.Getenv("SSHIP_E2E_PREFERRED_ADDRESS") != "" {
		installE2ERegistrationOverrides()
	}
	if os.Getenv("SSHIP_E2E_CLOSE_CONTROL") == "1" {
		controlStreamHook = func(control net.Conn) {
			e2eControlFault.mu.Lock()
			e2eControlFault.control = control
			e2eControlFault.mu.Unlock()
			e2eControlFault.once.Do(func() {
				signals := make(chan os.Signal, 1)
				signal.Notify(signals, syscall.SIGUSR1)
				go func() {
					<-signals
					signal.Stop(signals)
					e2eControlFault.mu.Lock()
					selected := e2eControlFault.control
					e2eControlFault.mu.Unlock()
					if selected == nil {
						log.Error("e2e: control interruption requested without a control stream")
						return
					}
					log.Warn("e2e: closing peer control stream")
					_ = closeClientStream(selected)
				}()
			})
		}
	}
	if os.Getenv("SSHIP_E2E_TRACE_RECONCILE") == "1" {
		installE2EReconcileTrace()
	}
}
