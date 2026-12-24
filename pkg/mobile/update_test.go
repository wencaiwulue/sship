package mobile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/wencaiwulue/sship/pkg/update"
)

const testAPKHash = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

var testRelease = update.Metadata{
	Tag:     "v1.3.0",
	Version: "v1.3.0+202612071530",
	Assets:  map[string]string{"sship-app_v1.3.0.apk": testAPKHash},
}

// stubRelease replaces the latest-release lookup so no test reaches GitHub.
func stubRelease(t *testing.T, metadata update.Metadata, err error) {
	t.Helper()
	previous := latestRelease
	latestRelease = func(*update.Client) (update.Metadata, error) { return metadata, err }
	t.Cleanup(func() { latestRelease = previous })
}

// stubDownload replaces the download with a local write of body.
func stubDownload(t *testing.T, body string, err error) (calls *[]string) {
	t.Helper()
	previous := downloadAppUpdate
	urls := &[]string{}
	downloadAppUpdate = func(_ context.Context, _ *http.Client, rawURL, destination string, _ update.DownloadProgressFunc) (string, error) {
		*urls = append(*urls, rawURL)
		if err != nil {
			return "", err
		}
		if writeErr := os.WriteFile(destination, []byte(body), 0600); writeErr != nil {
			return "", writeErr
		}
		sum := sha256.Sum256([]byte(body))
		return hex.EncodeToString(sum[:]), nil
	}
	t.Cleanup(func() { downloadAppUpdate = previous })
	return urls
}

func TestCheckAppUpdateOffersNewerReleaseWithChecksum(t *testing.T) {
	stubRelease(t, testRelease, nil)

	got, err := CheckAppUpdate("v1.2.9+202611010000")
	if err != nil {
		t.Fatalf("CheckAppUpdate: %v", err)
	}
	if !got.UpdateAvailable {
		t.Fatal("a newer release must report UpdateAvailable")
	}
	if got.CurrentVersion != "v1.2.9+202611010000" {
		t.Errorf("CurrentVersion = %q", got.CurrentVersion)
	}
	if got.TargetVersion != "v1.3.0+202612071530" {
		t.Errorf("TargetVersion = %q", got.TargetVersion)
	}
	wantURL := "https://github.com/wencaiwulue/sship/releases/download/v1.3.0/sship-app_v1.3.0.apk"
	if got.APKURL != wantURL {
		t.Errorf("APKURL = %q, want %q", got.APKURL, wantURL)
	}
	if got.APKSHA256 != "1111111111111111111111111111111111111111111111111111111111111111" {
		t.Errorf("APKSHA256 = %q", got.APKSHA256)
	}
}

func TestCheckAppUpdateStaysQuietWhenCurrent(t *testing.T) {
	stubRelease(t, testRelease, nil)

	for _, current := range []string{"v1.3.0+202612071530", "v1.3.1", "v1.4.0+202601010000"} {
		got, err := CheckAppUpdate(current)
		if err != nil {
			t.Fatalf("CheckAppUpdate(%q): %v", current, err)
		}
		if got.UpdateAvailable {
			t.Errorf("%q: no update expected, got one targeting %q", current, got.TargetVersion)
		}
		if got.APKSHA256 == "" || got.APKURL == "" {
			t.Errorf("%q: a current install must still carry the release details", current)
		}
	}
}

func TestCheckAppUpdateTreatsUnknownVersionAsOutdated(t *testing.T) {
	stubRelease(t, testRelease, nil)

	// Debug builds report "0.0.0-dev", which is not a release version.
	got, err := CheckAppUpdate("0.0.0-dev")
	if err != nil {
		t.Fatalf("CheckAppUpdate: %v", err)
	}
	if !got.UpdateAvailable {
		t.Fatal("an unparseable current version must report UpdateAvailable")
	}
	if got.CurrentVersion != "0.0.0-dev" {
		t.Errorf("CurrentVersion = %q, want the raw value kept", got.CurrentVersion)
	}
}

func TestCheckAppUpdateRejectsReleaseWithoutAPKChecksum(t *testing.T) {
	stubRelease(t, update.Metadata{Tag: "v1.3.0", Version: "v1.3.0", Assets: map[string]string{
		"sship_v1.3.0_linux_amd64.zip": testAPKHash,
	}}, nil)

	if got, err := CheckAppUpdate("v1.2.0"); err == nil {
		t.Fatalf("a release without an APK hash must not be offered, got %+v", got)
	}
}

func TestCheckAppUpdateRejectsInvalidReleaseVersion(t *testing.T) {
	stubRelease(t, update.Metadata{Tag: "v1.3.0", Version: "latest", Assets: testRelease.Assets}, nil)

	if _, err := CheckAppUpdate("v1.2.0"); err == nil {
		t.Fatal("an unparseable target version must fail instead of offering an update")
	}
}

func TestCheckAppUpdatePropagatesLookupFailure(t *testing.T) {
	stubRelease(t, update.Metadata{}, errors.New("latest release: 503"))

	got, err := CheckAppUpdate("v1.2.0")
	if got != nil || err == nil || err.Error() != "latest release: 503" {
		t.Fatalf("got (%+v, %v), want (nil, lookup error)", got, err)
	}
}

func TestDownloadAppUpdateWritesVerifiedAPKToPrivateCache(t *testing.T) {
	body := "apk-bytes"
	urls := stubDownload(t, body, nil)
	cacheDir := t.TempDir()
	sum := sha256.Sum256([]byte(body))
	appUpdate := &AppUpdate{
		TargetVersion: "v1.3.0",
		APKURL:        "https://github.com/wencaiwulue/sship/releases/download/v1.3.0/sship-app_v1.3.0.apk",
		APKSHA256:     hex.EncodeToString(sum[:]),
	}

	path, err := DownloadAppUpdate(appUpdate, cacheDir)
	if err != nil {
		t.Fatalf("DownloadAppUpdate: %v", err)
	}
	wantDir := filepath.Join(cacheDir, "updates")
	if path != filepath.Join(wantDir, "sship-update.apk") {
		t.Errorf("path = %q", path)
	}
	if len(*urls) != 1 || (*urls)[0] != appUpdate.APKURL {
		t.Errorf("downloaded %v, want exactly %q", *urls, appUpdate.APKURL)
	}
	info, err := os.Stat(wantDir)
	if err != nil {
		t.Fatalf("updates directory: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Errorf("updates directory mode = %v, want a private directory (0700)", info.Mode())
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != body {
		t.Errorf("downloaded content = %q, %v", content, err)
	}
}

func TestDownloadAppUpdateRejectsHashMismatchAndRemovesFile(t *testing.T) {
	stubDownload(t, "tampered-apk", nil)
	cacheDir := t.TempDir()
	appUpdate := &AppUpdate{APKURL: "https://github.com/wencaiwulue/sship/releases/download/v1.3.0/sship-app_v1.3.0.apk", APKSHA256: "0000000000000000000000000000000000000000000000000000000000000000"}

	path, err := DownloadAppUpdate(appUpdate, cacheDir)
	if err == nil || path != "" {
		t.Fatalf("got (%q, %v), want a hash mismatch error", path, err)
	}
	entries, readErr := os.ReadDir(filepath.Join(cacheDir, "updates"))
	if readErr != nil {
		t.Fatalf("updates directory: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("a rejected download must leave no file behind, got %v", entries)
	}
}

func TestDownloadAppUpdateLeavesNoFileAfterDownloadFailure(t *testing.T) {
	stubDownload(t, "", errors.New("download: 503"))
	cacheDir := t.TempDir()
	appUpdate := &AppUpdate{APKURL: "https://github.com/wencaiwulue/sship/releases/download/v1.3.0/sship-app_v1.3.0.apk", APKSHA256: "0000000000000000000000000000000000000000000000000000000000000000"}

	path, err := DownloadAppUpdate(appUpdate, cacheDir)
	if err == nil || path != "" {
		t.Fatalf("got (%q, %v), want the download error", path, err)
	}
	if _, statErr := os.Stat(filepath.Join(cacheDir, "updates", "sship-update.apk")); !os.IsNotExist(statErr) {
		t.Errorf("a failed download must not leave an APK behind (stat error %v)", statErr)
	}
}

func TestDownloadAppUpdateRejectsUnsafeArgumentsBeforeNetworking(t *testing.T) {
	urls := stubDownload(t, "apk-bytes", nil)

	if path, err := DownloadAppUpdate(nil, t.TempDir()); err == nil || path != "" {
		t.Errorf("nil AppUpdate: got (%q, %v), want an error", path, err)
	}
	if path, err := DownloadAppUpdate(&AppUpdate{APKURL: "https://github.com/x.apk", APKSHA256: "00"}, ""); err == nil || path != "" {
		t.Errorf("empty cache directory: got (%q, %v), want an error", path, err)
	}
	if len(*urls) != 0 {
		t.Errorf("invalid arguments must be rejected before any download, got %v", *urls)
	}
}

func TestDownloadAppUpdateRejectsUnofficialURL(t *testing.T) {
	// The real download validates the URL before touching the network.
	previous := downloadAppUpdate
	downloadAppUpdate = update.DownloadFileWithProgress
	t.Cleanup(func() { downloadAppUpdate = previous })
	cacheDir := t.TempDir()

	for _, rawURL := range []string{
		"http://github.com/wencaiwulue/sship/releases/download/v1.3.0/sship-app_v1.3.0.apk",
		"https://evil.example/sship-app_v1.3.0.apk",
	} {
		appUpdate := &AppUpdate{APKURL: rawURL, APKSHA256: "0000000000000000000000000000000000000000000000000000000000000000"}
		if path, err := DownloadAppUpdate(appUpdate, cacheDir); err == nil || path != "" {
			t.Errorf("%s: got (%q, %v), want the URL rejected", rawURL, path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "updates", "sship-update.apk")); !os.IsNotExist(err) {
		t.Errorf("a rejected URL must not leave a file behind (stat error %v)", err)
	}
}

type recordingProgress struct {
	reports []update.DownloadProgress
}

func (r *recordingProgress) OnDownloadProgress(downloaded int64, total int64) {
	r.reports = append(r.reports, update.DownloadProgress{Downloaded: downloaded, Total: total})
}

func TestDownloadAppUpdateWithProgressReportsToTheListener(t *testing.T) {
	content := []byte("apk bytes")
	sum := sha256.Sum256(content)
	previous := downloadAppUpdate
	downloadAppUpdate = func(_ context.Context, _ *http.Client, _, destination string, report update.DownloadProgressFunc) (string, error) {
		if report != nil {
			report(update.DownloadProgress{Downloaded: int64(len(content)), Total: int64(len(content))})
		}
		return hex.EncodeToString(sum[:]), os.WriteFile(destination, content, 0600)
	}
	t.Cleanup(func() { downloadAppUpdate = previous })

	listener := &recordingProgress{}
	appUpdate := &AppUpdate{APKURL: "https://github.com/wencaiwulue/sship/releases/download/v9.9.9/sship-app_v9.9.9.apk", APKSHA256: hex.EncodeToString(sum[:])}
	path, err := DownloadAppUpdateWithProgress(appUpdate, t.TempDir(), listener)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(content) {
		t.Fatalf("downloaded %q, %v", got, err)
	}
	if len(listener.reports) != 1 || listener.reports[0].Downloaded != int64(len(content)) || listener.reports[0].Total != int64(len(content)) {
		t.Fatalf("listener reports = %+v, want one report with the size of the file", listener.reports)
	}
}
