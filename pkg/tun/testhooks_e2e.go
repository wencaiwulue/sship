//go:build e2e

package tun

import (
	"fmt"
	"os"
	"strings"
	"sync"

	log "github.com/sirupsen/logrus"
)

// installE2ERouteHooks wraps the existing peer host-route command seam. Faults
// are one-shot and run synchronously inside the peer route worker, so retries,
// ownership tracking, panic recovery and cleanup remain production code paths.
func installE2ERouteHooks() {
	original := runHostRouteCommand
	addAddress := os.Getenv("SSHIP_E2E_ROUTE_FAIL_ADD")
	deleteAddress := os.Getenv("SSHIP_E2E_ROUTE_FAIL_DELETE")
	panicAddress := os.Getenv("SSHIP_E2E_WORKER_PANIC")
	traceCleanup := os.Getenv("SSHIP_E2E_TRACE_CLEANUP") == "1"
	var addOnce, deleteOnce, panicOnce sync.Once

	runHostRouteCommand = func(name string, args ...string) (result error) {
		operation, address := e2ePeerRouteOperation(args)
		if traceCleanup && operation == "del" {
			log.Warnf("e2e: deleting peer route %s", address)
		}
		if operation == "add" && address == panicAddress && panicAddress != "" {
			panicOnce.Do(func() {
				log.Warnf("e2e: panicking peer route worker for %s", address)
				panic(fmt.Sprintf("e2e worker panic for %s", address))
			})
		}
		switch {
		case operation == "add" && addAddress != "" && address == addAddress:
			addOnce.Do(func() {
				log.Warnf("e2e: injected route add failure for %s", address)
				result = fmt.Errorf("e2e: injected route add failure for %s", address)
			})
		case operation == "del" && deleteAddress != "" && address == deleteAddress:
			deleteOnce.Do(func() {
				log.Warnf("e2e: injected route delete failure for %s", address)
				result = fmt.Errorf("e2e: injected route delete failure for %s", address)
			})
		}
		if result != nil {
			return result
		}
		return original(name, args...)
	}
}

func e2ePeerRouteOperation(args []string) (operation, address string) {
	if len(args) < 3 || args[0] != "route" || (args[1] != "add" && args[1] != "del") {
		return "", ""
	}
	return args[1], strings.TrimSuffix(args[2], "/32")
}

func init() {
	if os.Getenv("SSHIP_E2E_ROUTE_FAIL_ADD") != "" ||
		os.Getenv("SSHIP_E2E_ROUTE_FAIL_DELETE") != "" ||
		os.Getenv("SSHIP_E2E_WORKER_PANIC") != "" ||
		os.Getenv("SSHIP_E2E_TRACE_CLEANUP") == "1" {
		installE2ERouteHooks()
	}
}
