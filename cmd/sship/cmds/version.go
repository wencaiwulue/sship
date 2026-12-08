package cmds

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/spf13/cobra"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/update"
)

// --ldflags -X
var (
	OsArch    = ""
	BuildTime = ""
	Branch    = ""
	Version   = "latest"
	GitCommit = ""
	// FullVersion is the full build version (vX.Y.Z+YYYYMMDDhhmm). It is only
	// used for compatibility checks; Version stays the release tag that
	// --install-server uses to select a server release. Builds without it
	// fall back to Version.
	FullVersion = ""
)

// ErrIncompatible and ErrUnknown are the two `version --check` outcomes that
// main maps to exit codes 1 and 2.
var (
	ErrIncompatible = errors.New("client and server versions are incompatible")
	ErrUnknown      = errors.New("server version is unknown")
)

// Test seams for the SSH version query.
var (
	versionDialSSH = ssh.DialSshRemote
	versionProbe   = update.CheckServerVersion
)

// fullClientVersion is the version used for compatibility reporting: the full
// build version when the build injected one, otherwise the release tag.
func fullClientVersion() string {
	if FullVersion != "" {
		return FullVersion
	}
	return Version
}

// printOut writes a formatted message to the command's output stream. A failed
// write to command output is not actionable, so the error is ignored.
func printOut(out io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(out, format, args...)
}

// versionUnknown prints a check that could not classify the server and
// returns the error main maps to exit 2.
func versionUnknown(out io.Writer, clientVersion string, err error) error {
	printOut(out, "Client: %s\nServer: \nUnknown: %v\n", clientVersion, err)
	return fmt.Errorf("%w: %w", ErrUnknown, err)
}

func reformatDate(buildTime string) string {
	t, errTime := time.Parse(time.RFC3339Nano, buildTime)
	if errTime == nil {
		return t.Format("2006-01-02 15:04:05")
	}
	return buildTime
}

func CmdVersion() *cobra.Command {
	var check bool
	var sshConf ssh.SshConfig
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print client and server version information",
		Long:  `Print the client version information, or query the server with --check.`,
		// A check result is a verdict, not a usage mistake; main reports the error.
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			fullVersion := fullClientVersion()
			if !check {
				printOut(out, "SSHVPN: CLI\n    Version: %s\n    Release: %s\n    Branch: %s\n    Git commit: %s\n    Built time: %s\n    Built OS/Arch: %s\n    Built Go version: %s\n", fullVersion, Version, Branch, GitCommit, reformatDate(BuildTime), OsArch, runtime.Version())
				return nil
			}
			// The check only queries the server over SSH: no TUN, no VPN and
			// no server installation, so engine and client are never involved.
			// A client without a formal version cannot be compared whatever
			// the server reports, so that is decided before any connection.
			if _, err := update.ParseVersion(fullVersion); err != nil {
				return versionUnknown(out, fullVersion, err)
			}
			cfg := config.DefaultClientConfig()
			cfg.SSH = sshConf
			// Exit 1 is reserved for a known incompatibility; anything that
			// prevents the query, including a missing SSH target, is unknown.
			if err := cfg.Apply(); err != nil {
				return fmt.Errorf("%w: %w", ErrUnknown, err)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			client, err := versionDialSSH(ctx, &cfg.SSH, nil)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrUnknown, err)
			}
			defer client.Close()
			status, err := versionProbe(ctx, client, fullVersion)
			printOut(out, "Client: %s\nServer: %s\n", status.ClientVersion, status.ServerVersion)
			switch {
			case err != nil:
				printOut(out, "Unknown: %v\n", err)
				return fmt.Errorf("%w: %w", ErrUnknown, err)
			case status.Compatibility == update.Compatible:
				printOut(out, "Compatible\n")
				return nil
			case status.Compatibility == update.Incompatible:
				printOut(out, "Incompatible: major/minor versions differ (%s vs %s)\nUpgrade the client and server to compatible versions.\n", update.MajorMinor(status.ClientVersion), update.MajorMinor(status.ServerVersion))
				return ErrIncompatible
			default:
				printOut(out, "Unknown: the server did not report a formal version\n")
				return ErrUnknown
			}
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "query the remote server and check compatibility (exit 0 compatible, 1 incompatible, 2 unknown)")
	addSshFlags(cmd, &sshConf)
	return cmd
}

func init() {
	// Prefer version number inserted at build using --ldflags
	if Version == "" {
		if i, ok := debug.ReadBuildInfo(); ok {
			Version = i.Main.Version
		}
	}
}
