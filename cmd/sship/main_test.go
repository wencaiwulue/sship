package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/wencaiwulue/sship/cmd/sship/cmds"
)

// `sship version --check` exits 0 compatible, 1 incompatible and 2 unknown
// or query failure; every other command failure keeps exit code 1.
func TestExitCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"compatible", nil, 0},
		{"incompatible", cmds.ErrIncompatible, 1},
		{"unknown", cmds.ErrUnknown, 2},
		{"query failure", fmt.Errorf("%w: %w", cmds.ErrUnknown, errors.New("exit status 127")), 2},
		{"other failure", errors.New("ssh: handshake failed"), 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := exitCode(c.err); got != c.want {
				t.Fatalf("exitCode(%v) = %d, want %d", c.err, got, c.want)
			}
		})
	}
}
