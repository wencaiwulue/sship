//go:build e2e

package peer

import (
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	log "github.com/sirupsen/logrus"
)

var e2eControlFault struct {
	mu      sync.Mutex
	control net.Conn
	once    sync.Once
}

func init() {
	if os.Getenv("SSHIP_E2E_CLOSE_CONTROL") != "1" {
		return
	}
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
