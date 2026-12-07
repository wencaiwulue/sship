package main

import (
	"context"
	"errors"
	_ "net/http/pprof"
	"os"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/wencaiwulue/sship/cmd/sship/cmds"
)

func main() {
	cmd := NewTunnelCommand()
	logrus.SetLevel(logrus.DebugLevel) // Apply() refines per command
	cmd.AddCommand(
		cmds.CmdServer(),
		cmds.CmdClient(),
		cmds.CmdVersion(),
		cmds.CmdUpgrade(),
	)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		logrus.Error(err)
		os.Exit(exitCode(err)) // non-zero exit feeds systemd Restart=on-failure
	}
}

// exitCode maps `sship version --check` outcomes to 1 for a known
// incompatibility and 2 for an unknown version or failed query. Every other
// command failure exits 1.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, cmds.ErrIncompatible):
		return 1
	case errors.Is(err, cmds.ErrUnknown):
		return 2
	default:
		return 1
	}
}

func NewTunnelCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "sship",
		Short: "connect to remote network",
		Long: `
      connect to remote network.
      `,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
}
