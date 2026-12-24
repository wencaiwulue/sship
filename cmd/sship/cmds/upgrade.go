package cmds

import (
	"context"
	"fmt"
	"io"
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
	upgradeDownload   = update.DownloadFileWithProgress
	upgradeExecutable = os.Executable
	// Whether the command's output is an interactive terminal.
	upgradeIsTerminal = isTerminal
)

// formatSize renders a number of bytes in B, KB or MB with one decimal.
func formatSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// downloadLine is the one line that shows the progress of a download. With
// a known size it shows the percentage and both sizes, otherwise the number
// of bytes received so far.
func downloadLine(version string, downloaded, total int64) string {
	received := formatSize(downloaded)
	if total > 0 {
		percent := downloaded * 100 / total
		if percent > 100 {
			percent = 100
		}
		return fmt.Sprintf("Downloading %s: %d%% (%s / %s)", version, percent, received, formatSize(total))
	}
	return fmt.Sprintf("Downloading %s: %s", version, received)
}

// downloadLineWidth is the width every progress line is padded to.
const downloadLineWidth = 60

// isTerminal reports whether out is an interactive terminal.
func isTerminal(out io.Writer) bool {
	file, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// downloadProgress redraws the one progress line of a terminal. It is nil
// when the output is not a terminal: a script or a log file must not receive
// progress lines.
type downloadProgress struct {
	out     io.Writer
	version string
	// shown tells whether a line was drawn, so that a download which fails
	// before its first report does not leave an empty line behind.
	shown bool
}

// newDownloadProgress returns the progress line of a terminal, or nil when
// out is not a terminal.
func newDownloadProgress(out io.Writer, version string) *downloadProgress {
	if !upgradeIsTerminal(out) {
		return nil
	}
	return &downloadProgress{out: out, version: version}
}

// report draws the line for one progress report.
func (p *downloadProgress) report(d update.DownloadProgress) {
	// The line is padded, so a shorter line does not leave the end of the
	// previous one on the screen.
	line := downloadLine(p.version, d.Downloaded, d.Total)
	for len(line) < downloadLineWidth {
		line += " "
	}
	_, _ = fmt.Fprint(p.out, "\r"+line)
	p.shown = true
}

// closeLine ends the progress line, but only when one was drawn.
func (p *downloadProgress) closeLine() {
	if p != nil && p.shown {
		printOut(p.out, "\n")
	}
}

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
					printOut(out, "Current version %s is not older than target %s\n", current.Raw, targetVersion.Raw)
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
				printOut(out, "Current: %s\nTarget: %s\nAsset: %s\n", fullVersion, metadata.Version, asset)
				return nil
			}
			// The archive lands next to the executable so the installer's
			// replacement stays on one filesystem.
			archive := executable + ".download"
			progress := newDownloadProgress(out, metadata.Tag)
			var report update.DownloadProgressFunc
			if progress != nil {
				report = progress.report
			}
			actual, err := upgradeDownload(cmd.Context(), client.HTTP, archiveURL, archive, report)
			// The last progress report is not the end of the download: the
			// progress line is closed once the download has returned, whether
			// it succeeded or not, so that nothing is printed on that line.
			progress.closeLine()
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
			printOut(out, "Upgraded %s to %s\n", fullVersion, metadata.Version)
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "version", "", "target official release tag")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show upgrade plan without downloading or installing")
	return cmd
}
