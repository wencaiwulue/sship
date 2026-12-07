//go:build e2e

package serverinstall

import (
	"os"
	"strings"
)

func init() {
	if base := strings.TrimRight(os.Getenv("SSHIP_E2E_RELEASE_BASE_URL"), "/"); base != "" {
		releaseBaseURL = base
	}
}
