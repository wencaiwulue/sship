package cmds

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/wencaiwulue/sship/pkg/update"
)

const (
	upgradeFrom = "v1.3.0+202612071200"
	upgradeTo   = "v1.3.1+202612081200"
)

// upgradeSpy records what `sship upgrade` resolved, downloaded and replaced.
type upgradeSpy struct {
	target     string
	downloads  int
	archiveURL string
	metadata   update.Metadata
	// hash is what the download reports; archive is what it writes.
	hash    string
	archive []byte
	// executable is the path `sship upgrade` believes it is running from.
	executable string
}

// stubUpgradeRoute replaces the three network seams of `sship upgrade` and
// runs it as a v1.3.0 build installed in a temporary directory.
func stubUpgradeRoute(t *testing.T) *upgradeSpy {
	t.Helper()
	spy := &upgradeSpy{}
	oldMetadata, oldDownload, oldExecutable := upgradeMetadata, upgradeDownload, upgradeExecutable
	oldFull, oldVersion := FullVersion, Version
	t.Cleanup(func() {
		upgradeMetadata, upgradeDownload, upgradeExecutable = oldMetadata, oldDownload, oldExecutable
		FullVersion, Version = oldFull, oldVersion
	})
	FullVersion = upgradeFrom
	spy.executable = filepath.Join(t.TempDir(), "sship")
	if err := os.WriteFile(spy.executable, []byte("old binary"), 0700); err != nil {
		t.Fatal(err)
	}
	upgradeMetadata = func(_ context.Context, _ *update.Client, target string) (update.Metadata, error) {
		spy.target = target
		return spy.metadata, nil
	}
	upgradeDownload = func(_ context.Context, _ *http.Client, rawURL, destination string, _ update.DownloadProgressFunc) (string, error) {
		spy.downloads++
		spy.archiveURL = rawURL
		if spy.archive != nil {
			if err := os.WriteFile(destination, spy.archive, 0600); err != nil {
				return "", err
			}
		}
		return spy.hash, nil
	}
	upgradeExecutable = func() (string, error) { return spy.executable, nil }
	return spy
}

func releaseMetadata(t *testing.T, tag, version string, spy *upgradeSpy) {
	t.Helper()
	archive, digest := upgradeArchive(t, version)
	spy.archive = archive
	spy.hash = digest
	spy.metadata = update.Metadata{Tag: tag, Version: version, Assets: map[string]string{}}
	spy.metadata.Assets[update.AssetName(tag, runtime.GOOS, runtime.GOARCH)] = "sha256:" + digest
}

// upgradeArchive builds a release archive whose bin/sship is a shell script
// reporting version, the layout the installer expects.
func upgradeArchive(t *testing.T, version string) ([]byte, string) {
	t.Helper()
	binary := []byte("#!/bin/sh\necho \"Version: " + version + "\"\n")
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	file, err := writer.Create("bin/sship")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(binary); err != nil {
		t.Fatal(err)
	}
	checksums, err := writer.Create("checksums.txt")
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(binary))
	if _, err := fmt.Fprintf(checksums, "%s  bin/sship\n", digest); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes(), fmt.Sprintf("%x", sha256.Sum256(buffer.Bytes()))
}

func runUpgrade(t *testing.T, spy *upgradeSpy, args ...string) (string, error) {
	t.Helper()
	cmd := CmdUpgrade()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	entries, readErr := os.ReadDir(filepath.Dir(spy.executable))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, entry := range entries {
		if entry.Name() != "sship" {
			t.Errorf("upgrade left %q behind", entry.Name())
		}
	}
	return out.String(), err
}

func assertExecutableUnchanged(t *testing.T, spy *upgradeSpy) {
	t.Helper()
	got, err := os.ReadFile(spy.executable)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old binary" {
		t.Fatalf("executable was replaced with %q", got)
	}
}

// Same or older targets neither download nor change the executable; a newer
// build of the same release is still an upgrade.
func TestUpgradeSkipsSameOrOlderTarget(t *testing.T) {
	cases := []struct {
		name        string
		target      string
		wantSkipped bool
	}{
		{"same build", upgradeFrom, true},
		{"older build", "v1.3.0+202612061200", true},
		{"older version", "v1.2.9+202612081200", true},
		{"tag without build", "v1.3.0", true},
		{"newer build of same release", "v1.3.0+202612081200", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spy := stubUpgradeRoute(t)
			releaseMetadata(t, "v1.3.0", c.target, spy)
			out, err := runUpgrade(t, spy)
			if err != nil {
				t.Fatal(err)
			}
			if skipped := strings.Contains(out, "is not older than"); skipped != c.wantSkipped {
				t.Fatalf("output %q: skipped = %v, want %v", out, skipped, c.wantSkipped)
			}
			if c.wantSkipped && spy.downloads != 0 {
				t.Fatalf("downloaded %d archives for a non-newer target", spy.downloads)
			}
			if c.wantSkipped {
				assertExecutableUnchanged(t, spy)
			}
		})
	}
}

// --dry-run resolves the release and shows the plan without downloading or
// writing any installation file.
func TestUpgradeDryRun(t *testing.T) {
	spy := stubUpgradeRoute(t)
	releaseMetadata(t, "v1.3.1", upgradeTo, spy)
	out, err := runUpgrade(t, spy, "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"Current: " + upgradeFrom + "\n", "Target: " + upgradeTo + "\n", "Asset: " + update.AssetName("v1.3.1", runtime.GOOS, runtime.GOARCH) + "\n"} {
		if !strings.Contains(out, line) {
			t.Errorf("output %q lacks %q", out, line)
		}
	}
	if spy.downloads != 0 {
		t.Fatalf("--dry-run downloaded %d archives", spy.downloads)
	}
	assertExecutableUnchanged(t, spy)
}

// --version resolves the named official release.
func TestUpgradeDryRunSelectedVersion(t *testing.T) {
	spy := stubUpgradeRoute(t)
	releaseMetadata(t, "v1.3.1", upgradeTo, spy)
	if _, err := runUpgrade(t, spy, "--version", "v1.3.1", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if spy.target != "v1.3.1" {
		t.Fatalf("resolved target %q, want v1.3.1", spy.target)
	}
}

// An archive whose digest differs from the release metadata is removed and
// never installed.
func TestUpgradeRejectsArchiveHashMismatch(t *testing.T) {
	spy := stubUpgradeRoute(t)
	releaseMetadata(t, "v1.3.1", upgradeTo, spy)
	spy.hash = strings.Repeat("0", 64)
	_, err := runUpgrade(t, spy)
	if err == nil || !strings.Contains(err.Error(), "archive sha256 mismatch") {
		t.Fatalf("archive with wrong digest was accepted: %v", err)
	}
	assertExecutableUnchanged(t, spy)
}

// A verified archive is installed over the running executable from the
// official release storage of the resolved tag.
func TestUpgradeInstallsRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binary is a shell script")
	}
	spy := stubUpgradeRoute(t)
	releaseMetadata(t, "v1.3.1", upgradeTo, spy)
	out, err := runUpgrade(t, spy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Upgraded "+upgradeFrom+" to "+upgradeTo) {
		t.Errorf("output %q does not report the upgrade", out)
	}
	wantURL := fmt.Sprintf("https://github.com/wencaiwulue/sship/releases/download/v1.3.1/%s", update.AssetName("v1.3.1", runtime.GOOS, runtime.GOARCH))
	if spy.archiveURL != wantURL {
		t.Errorf("downloaded %q, want %q", spy.archiveURL, wantURL)
	}
	got, err := os.ReadFile(spy.executable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "#!/bin/sh") || !strings.Contains(string(got), upgradeTo) {
		t.Fatalf("executable was not replaced with the release binary: %q", got)
	}
}

// A target that is not an official release tag, or a positional argument, is
// an error rather than a silent upgrade to another release.
// The real metadata seam rejects the tag before any request is sent.
func TestUpgradeRejectsInvalidArguments(t *testing.T) {
	if _, err := runUpgrade(t, &upgradeSpy{executable: filepath.Join(t.TempDir(), "sship")}, "--version", "latest", "--dry-run"); err == nil || !strings.Contains(err.Error(), "invalid release tag") {
		t.Fatalf("non-release target was accepted: %v", err)
	}
	if _, err := runUpgrade(t, &upgradeSpy{executable: filepath.Join(t.TempDir(), "sship")}, "v1.3.1"); err == nil {
		t.Fatal("positional argument was accepted")
	}
}

func TestDownloadLine(t *testing.T) {
	one := int64(1)
	tests := []struct {
		name              string
		downloaded, total int64
		want              string
	}{
		{"known size", 3*one<<20 + 150*one<<10, 7<<20 + 400*one<<10, "Downloading v1.5.1: 42% (3.1 MB / 7.4 MB)"},
		{"unknown size", 3 * one << 20, 0, "Downloading v1.5.1: 3.0 MB"},
		{"kilobytes", 3 * 512, 0, "Downloading v1.5.1: 1.5 KB"},
		{"bytes", 512, 0, "Downloading v1.5.1: 512 B"},
		{"not above one hundred percent", 2 * one << 20, one << 20, "Downloading v1.5.1: 100% (2.0 MB / 1.0 MB)"},
	}
	for _, test := range tests {
		if got := downloadLine("v1.5.1", test.downloaded, test.total); got != test.want {
			t.Errorf("%s: downloadLine = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestDownloadProgressOnlyForATerminal(t *testing.T) {
	var buffer bytes.Buffer
	if newDownloadProgress(&buffer, "v1.5.1") != nil {
		t.Fatal("a buffer is not a terminal, so no progress must be shown")
	}
	file, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if newDownloadProgress(file, "v1.5.1") != nil {
		t.Fatal("a regular file is not a terminal, so no progress must be shown")
	}
}

// A terminal gets one progress line while the archive downloads. The line is
// closed with a newline whether the download succeeds or fails, so that what
// is printed next starts on its own line.
func TestUpgradeProgressLineEndsWithANewline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binary is a shell script")
	}
	for _, test := range []struct {
		name          string
		downloadFails bool
	}{
		{"successful download", false},
		{"failed download", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			spy := stubUpgradeRoute(t)
			releaseMetadata(t, "v1.3.1", upgradeTo, spy)
			oldTerminal := upgradeIsTerminal
			upgradeIsTerminal = func(io.Writer) bool { return true }
			upgradeDownload = func(_ context.Context, _ *http.Client, _, destination string, report update.DownloadProgressFunc) (string, error) {
				report(update.DownloadProgress{Downloaded: 1 << 20, Total: 2 << 20})
				if test.downloadFails {
					return "", errors.New("network is down")
				}
				if err := os.WriteFile(destination, spy.archive, 0600); err != nil {
					return "", err
				}
				return spy.hash, nil
			}
			t.Cleanup(func() { upgradeIsTerminal = oldTerminal })

			out, err := runUpgrade(t, spy)

			progress := "\rDownloading v1.3.1: 50% (1.0 MB / 2.0 MB)"
			if !strings.Contains(out, progress) {
				t.Errorf("output %q does not show the progress line", out)
			}
			// The line is padded with spaces and closed with a newline.
			closed := regexp.MustCompile(regexp.QuoteMeta(progress) + " *\n")
			if at := closed.FindStringIndex(out); at == nil {
				t.Errorf("output %q does not close the progress line with a newline", out)
			} else if test.downloadFails && strings.Index(out, "network is down") < at[1] {
				t.Errorf("output %q shows the error before the progress line is closed", out)
			}
			if test.downloadFails && (err == nil || !strings.Contains(err.Error(), "network is down")) {
				t.Fatalf("err = %v, want the download error", err)
			}
			if !test.downloadFails && err != nil {
				t.Fatal(err)
			}
		})
	}
}

// When the output is not a terminal, nothing is printed while the archive
// downloads: a script or a log file must stay clean.
func TestUpgradePrintsNothingDuringADownloadOutsideATerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binary is a shell script")
	}
	spy := stubUpgradeRoute(t)
	releaseMetadata(t, "v1.3.1", upgradeTo, spy)
	oldTerminal := upgradeIsTerminal
	upgradeIsTerminal = func(io.Writer) bool { return false }
	upgradeDownload = func(_ context.Context, _ *http.Client, _, destination string, report update.DownloadProgressFunc) (string, error) {
		// Outside a terminal the command passes no report function.
		if report != nil {
			report(update.DownloadProgress{Downloaded: 1 << 20, Total: 2 << 20})
		}
		if err := os.WriteFile(destination, spy.archive, 0600); err != nil {
			return "", err
		}
		return spy.hash, nil
	}
	t.Cleanup(func() { upgradeIsTerminal = oldTerminal })

	out, err := runUpgrade(t, spy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\r") || strings.Contains(out, "Downloading") {
		t.Errorf("output %q shows the download although it is not a terminal", out)
	}
}

// In a terminal, a download that fails before its first progress report
// leaves no empty line behind.
func TestUpgradePrintsNoEmptyLineForADownloadThatFailsAtOnce(t *testing.T) {
	spy := stubUpgradeRoute(t)
	releaseMetadata(t, "v1.3.1", upgradeTo, spy)
	oldTerminal := upgradeIsTerminal
	upgradeIsTerminal = func(io.Writer) bool { return true }
	upgradeDownload = func(_ context.Context, _ *http.Client, _, _ string, _ update.DownloadProgressFunc) (string, error) {
		return "", errors.New("download 404")
	}
	t.Cleanup(func() { upgradeIsTerminal = oldTerminal })

	out, err := runUpgrade(t, spy)
	if err == nil || !strings.Contains(err.Error(), "download 404") {
		t.Fatalf("err = %v, want the download error", err)
	}
	// runUpgrade writes the error to the same buffer: the error line must be
	// the only output, with no empty line before it.
	if out != "Error: download 404\n" {
		t.Errorf("output %q, want only the error for a download that failed at once", out)
	}
}
