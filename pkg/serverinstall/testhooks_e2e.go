//go:build e2e

package serverinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

func configureE2ERelease(base, tag string) error {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	tag = strings.TrimSpace(tag)
	releaseConfigError = nil
	if base == "" || tag == "" {
		err := errors.New("incomplete e2e release configuration: both SSHIP_E2E_RELEASE_BASE_URL and SSHIP_E2E_RELEASE_TAG are required")
		releaseConfigError = err
		latestTag = func(context.Context) (string, error) { return "", err }
		return err
	}
	if !strings.HasPrefix(tag, "v") {
		err := fmt.Errorf("invalid e2e release tag %q: must start with v", tag)
		releaseConfigError = err
		latestTag = func(context.Context) (string, error) { return "", err }
		return err
	}
	releaseBaseURL = base
	latestTag = func(context.Context) (string, error) { return tag, nil }
	return nil
}

func init() {
	base, tag := os.Getenv("SSHIP_E2E_RELEASE_BASE_URL"), os.Getenv("SSHIP_E2E_RELEASE_TAG")
	if base == "" && tag == "" {
		return
	}
	_ = configureE2ERelease(base, tag)
}
