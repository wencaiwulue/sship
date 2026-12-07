package cmds

import (
	"context"
	"fmt"
	"os"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/wencaiwulue/sship/pkg/update"
)

// Test seams for release resolution, the archive download and the running
// executable.
var (
	upgradeMetadata = func(ctx context.Context, client *update.Client, target string) (update.Metadata, error) {
		if target == "" {
			return client.Latest(ctx)
		}
		return client.Release(ctx, target)
	}
	upgradeDownload   = update.DownloadFile
	upgradeExecutable = os.Executable
)

// CmdUpgrade replaces this sship executable with an official release. It
// only touches the local executable: no remote server is contacted or
// changed. Same or older targets do nothing, and a build without a formal
// version cannot be compared so it always proceeds.
func CmdUpgrade() *cobra.Command {
	var target string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade this sship executable",
		Long: `Upgrade this sship executable to the latest official stable release, or to the one selected by --version.
Only the local executable is replaced; the remote server is never upgraded.`,
		// A failed upgrade is not a usage mistake; main reports the error.
		SilenceUsage: true,
		// A positional version would otherwise be ignored and "latest" installed.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			client := update.NewClient(update.DefaultBaseURL, nil)
			metadata, err := upgradeMetadata(cmd.Context(), client, target)
			if err != nil {
				return err
			}
			fullVersion := fullClientVersion()
			if current, err := update.ParseVersion(fullVersion); err == nil {
				targetVersion, err := update.ParseVersion(metadata.Version)
				if err != nil {
					return err
				}
				if current.Compare(targetVersion) >= 0 {
					fmt.Fprintf(out, "Current version %s is not older than target %s\n", current.Raw, targetVersion.Raw)
					return nil
				}
			}
			executable, err := upgradeExecutable()
			if err != nil {
				return err
			}
			installer := &update.Installer{Executable: executable, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
			asset := update.AssetName(metadata.Tag, runtime.GOOS, runtime.GOARCH)
			expected, err := metadata.Hash(asset)
			if err != nil {
				return err
			}
			archiveURL := fmt.Sprintf("%s/%s/%s", client.DownloadBaseURL, metadata.Tag, asset)
			if dryRun {
				fmt.Fprintf(out, "Current: %s\nTarget: %s\nAsset: %s\n", fullVersion, metadata.Version, asset)
				return nil
			}
			// The archive lands next to the executable so the installer's
			// replacement stays on one filesystem.
			archive := executable + ".download"
			actual, err := upgradeDownload(cmd.Context(), client.HTTP, archiveURL, archive)
			if err != nil {
				return err
			}
			defer func() { _ = os.Remove(archive) }()
			if actual != expected {
				return fmt.Errorf("archive sha256 mismatch")
			}
			if err := installer.Install(archive, metadata.Version); err != nil {
				return err
			}
			fmt.Fprintf(out, "Upgraded %s to %s\n", fullVersion, metadata.Version)
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "version", "", "target official release tag")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show upgrade plan without downloading or installing")
	return cmd
}
