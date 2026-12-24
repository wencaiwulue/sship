# Upgrade Download Progress Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show the progress of an update download in the command line client and in the Android app.

**Architecture:** The shared download function in `pkg/update` reports how many bytes it has written and, when the server states it, the size of the file. The command line turns those reports into one line that it rewrites in place, and only when its output is a terminal. The Android binding passes the reports to the app through a listener interface, and the update row on the settings page shows a percentage and a progress bar.

**Tech Stack:** Go, Cobra, Jetpack Compose (Material 3), Kotlin, gomobile, JUnit 4, Robolectric, GitHub Actions.

**Design:** `docs/superpowers/specs/2026-12-22-upgrade-progress-design.md`.

## Global Constraints

- 下载的安全检查、大小上限、校验和、写入临时文件再改名的做法不得改变。
- `DownloadFile` 和 `DownloadAppUpdate` 的签名不得改变；新功能通过新增函数提供。
- 命令行在输出不是终端时，下载期间不得输出任何内容。
- 界面文字只放在 `values/strings.xml` 和 `values-zh/strings.xml`，两套的键必须一一对应。
- 本机可以编译和测试 Go 代码。Kotlin 和 Android 资源无法在本机编译；这些检查由 Android 工作流在 CI 上完成，报告中必须标记为未验证。
- 遵守 `AGENTS.md` 的 "Change discipline"：行为变化要有回归测试，先写失败的测试。
- 子代理不得推送、合并或创建发布。

---

### Task 1: The download function reports its progress

**Files:**
- Modify: `pkg/update/metadata.go` (the `DownloadFile` function, about line 217)
- Test: `pkg/update/metadata_test.go` (add tests at the end)

**Interfaces:**
- Consumes: nothing from other tasks.
- Produces (used by Tasks 2 and 3):
  - `type DownloadProgress struct { Downloaded int64; Total int64 }` — `Total` is 0 when the size of the file is unknown.
  - `type DownloadProgressFunc func(DownloadProgress)`
  - `func DownloadFileWithProgress(ctx context.Context, client *http.Client, rawURL, destination string, report DownloadProgressFunc) (string, error)` — a nil `report` is allowed.
  - `DownloadFile` keeps its signature and calls `DownloadFileWithProgress` with a nil report.

- [ ] **Step 1: Write the failing tests**

Append to `pkg/update/metadata_test.go`:

```go
func TestDownloadFileWithProgressReportsSizeAndEnd(t *testing.T) {
	content := bytes.Repeat([]byte("a"), 300_000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		_, _ = w.Write(content)
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	var reports []DownloadProgress
	digest, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", filepath.Join(t.TempDir(), "asset.zip"),
		func(p DownloadProgress) { reports = append(reports, p) })
	if err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256(content); digest != hex.EncodeToString(want[:]) {
		t.Fatal("the digest changed with progress reporting on")
	}
	if len(reports) < 2 {
		t.Fatalf("got %d reports, want at least one during the download and one at its end", len(reports))
	}
	if last := reports[len(reports)-1]; last.Downloaded != int64(len(content)) || last.Total != int64(len(content)) {
		t.Fatalf("last report = %+v, want %d of %d bytes", last, len(content), len(content))
	}
	for _, p := range reports {
		if p.Total != int64(len(content)) {
			t.Fatalf("report %+v has the wrong total", p)
		}
	}
}

func TestDownloadFileWithProgressUnknownSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Flushing before the body starts makes the server send it in chunks,
		// so the client is not told its size.
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("sizeless"))
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	var reports []DownloadProgress
	if _, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", filepath.Join(t.TempDir(), "asset.zip"),
		func(p DownloadProgress) { reports = append(reports, p) }); err != nil {
		t.Fatal(err)
	}
	last := reports[len(reports)-1]
	if last.Total != 0 || last.Downloaded != int64(len("sizeless")) {
		t.Fatalf("last report = %+v, want 8 bytes of an unknown size", last)
	}
}

func TestDownloadFileWithProgressReportsAtMostTenTimesASecond(t *testing.T) {
	chunk := bytes.Repeat([]byte("b"), 4096)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 30; i++ {
			_, _ = w.Write(chunk)
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	reported := 0
	if _, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", filepath.Join(t.TempDir(), "asset.zip"),
		func(DownloadProgress) { reported++ }); err != nil {
		t.Fatal(err)
	}
	// The download takes about 300 ms, so at most four reports are expected:
	// three during the download and one at its end. Allow some slack for a
	// slow machine.
	if reported > 8 {
		t.Fatalf("%d reports for a 300 ms download; the reports are not limited to one per 100 ms", reported)
	}
}

func TestDownloadFileWithoutReportStillWorks(t *testing.T) {
	content := []byte("no report")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(content)
	}))
	defer server.Close()
	allowFixtureURL(t, server.URL)

	destination := filepath.Join(t.TempDir(), "asset.zip")
	if _, err := DownloadFileWithProgress(context.Background(), server.Client(),
		server.URL+"/asset.zip", destination, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(destination)
	if err != nil || string(got) != string(content) {
		t.Fatalf("downloaded %q, %v", got, err)
	}
}
```

Add `"bytes"`, `"os"`, `"strconv"` and `"time"` to the import list when the compiler reports them missing.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/update -run 'TestDownloadFileWithProgress|TestDownloadFileWithoutReport' -count=1`
Expected: FAIL to build (`undefined: DownloadProgress`).

- [ ] **Step 3: Implement the progress report**

In `pkg/update/metadata.go`, replace the `DownloadFile` function by:

```go
// DownloadProgress is one report of how far a download has got. Total is
// zero when the server did not state the size of the file.
type DownloadProgress struct {
	Downloaded int64
	Total      int64
}

// DownloadProgressFunc receives the progress of a download. It is called on
// the goroutine that downloads, at most ten times a second and once more at
// the end, so it must return quickly.
type DownloadProgressFunc func(DownloadProgress)

// downloadReportInterval is the shortest time between two progress reports.
const downloadReportInterval = 100 * time.Millisecond

// DownloadFile downloads rawURL into destination and returns the hex SHA-256
// of the written file. See DownloadFileWithProgress.
func DownloadFile(ctx context.Context, client *http.Client, rawURL, destination string) (string, error) {
	return DownloadFileWithProgress(ctx, client, rawURL, destination, nil)
}

// DownloadFileWithProgress downloads rawURL into destination, reports its
// progress to report while it runs (nil is allowed) and returns the hex
// SHA-256 of the written file. The content is streamed to a temporary file
// next to destination and renamed into place, so a failed download leaves an
// existing destination untouched and removes the temporary file.
// The download ignores client.Timeout, which is sized for metadata requests,
// and runs under its own downloadTimeout deadline instead; an earlier caller
// deadline or cancellation still applies and client is left unmodified.
func DownloadFileWithProgress(ctx context.Context, client *http.Client, rawURL, destination string, report DownloadProgressFunc) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	// The copy keeps the caller's transport and redirect policy but drops
	// its overall timeout, which would cut off a large download.
	sender := *client
	sender.Timeout = 0
	resp, err := doValidated(ctx, &sender, rawURL, validateDownloadURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", rawURL, resp.Status)
	}
	// The size counts only when the server states a usable one.
	total := int64(0)
	if resp.ContentLength > 0 && resp.ContentLength <= maxArchiveBytes {
		total = resp.ContentLength
	}
	temporary := destination + ".part"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	var writer io.Writer = io.MultiWriter(file, hash)
	if report != nil {
		writer = &progressWriter{writer: writer, report: report, total: total}
	}
	// Read one byte past the limit so an oversized archive is an error rather
	// than a silent truncation.
	written, copyErr := io.Copy(writer, io.LimitReader(resp.Body, maxArchiveBytes+1))
	if report != nil && copyErr == nil {
		report(DownloadProgress{Downloaded: written, Total: total})
	}
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(temporary)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(temporary)
		return "", closeErr
	}
	if written > maxArchiveBytes {
		_ = os.Remove(temporary)
		return "", fmt.Errorf("download exceeds %d bytes", maxArchiveBytes)
	}
	if err := os.Rename(temporary, destination); err != nil {
		_ = os.Remove(temporary)
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// progressWriter counts what is written and reports it at most once per
// downloadReportInterval.
type progressWriter struct {
	writer     io.Writer
	report     DownloadProgressFunc
	total      int64
	downloaded int64
	lastReport time.Time
}

func (p *progressWriter) Write(data []byte) (int, error) {
	n, err := p.writer.Write(data)
	p.downloaded += int64(n)
	now := time.Now()
	if p.lastReport.IsZero() || now.Sub(p.lastReport) >= downloadReportInterval {
		p.lastReport = now
		p.report(DownloadProgress{Downloaded: p.downloaded, Total: p.total})
	}
	return n, err
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l pkg/update; go vet ./pkg/update && go test -race ./pkg/update -count=1`
Expected: gofmt lists nothing, vet is silent, all tests pass, including the download tests that existed before.

- [ ] **Step 5: Commit**

```bash
git add pkg/update/metadata.go pkg/update/metadata_test.go
git commit -m "feat(update): report the progress of a download"
```

---

### Task 2: The command line shows the progress in a terminal

**Files:**
- Modify: `cmd/sship/cmds/upgrade.go`
- Test: `cmd/sship/cmds/upgrade_test.go`

**Interfaces:**
- Consumes: `update.DownloadProgress`, `update.DownloadProgressFunc`, `update.DownloadFileWithProgress` from Task 1.
- Produces (used only inside the package):
  - `func formatSize(bytes int64) string`
  - `func downloadLine(version string, downloaded, total int64) string`
  - `func isTerminal(out io.Writer) bool`
  - `func progressReporter(out io.Writer, version string) update.DownloadProgressFunc`

- [ ] **Step 1: Write the failing tests**

Append to `cmd/sship/cmds/upgrade_test.go`:

```go
func TestDownloadLine(t *testing.T) {
	one := int64(1)
	tests := []struct {
		name             string
		downloaded, total int64
		want             string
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

func TestProgressReporterOnlyForATerminal(t *testing.T) {
	var buffer bytes.Buffer
	if progressReporter(&buffer, "v1.5.1") != nil {
		t.Fatal("a buffer is not a terminal, so no progress must be shown")
	}
	file, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if progressReporter(file, "v1.5.1") != nil {
		t.Fatal("a regular file is not a terminal, so no progress must be shown")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./cmd/sship/cmds -run 'TestDownloadLine|TestProgressReporterOnlyForATerminal' -count=1`
Expected: FAIL to build (`undefined: downloadLine`).

- [ ] **Step 3: Implement the progress line**

In `cmd/sship/cmds/upgrade.go`, add `"io"` to the imports and add:

```go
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

// progressReporter returns a function that rewrites one line of a terminal
// for every progress report, or nil when out is not a terminal: a script or a
// log file must not receive progress lines.
func progressReporter(out io.Writer, version string) update.DownloadProgressFunc {
	if !isTerminal(out) {
		return nil
	}
	return func(p update.DownloadProgress) {
		_, _ = fmt.Fprint(out, "\r"+downloadLine(version, p.Downloaded, p.Total))
	}
}
```

Then change the download step of the command:

1. Change the test seam at the top of the file to the function that reports progress:
   `upgradeDownload = update.DownloadFileWithProgress`
   and update the stubs of this seam in `upgrade_test.go` to the new signature:
   `func(_ context.Context, _ *http.Client, rawURL, destination string, _ update.DownloadProgressFunc) (string, error)`.
2. Replace the call of the download by:

```go
			report := progressReporter(out, metadata.Tag)
			actual, err := upgradeDownload(cmd.Context(), client.HTTP, archiveURL, archive, report)
```

3. Directly after the call, when the download succeeded and progress was shown, end the progress line:

```go
			if report != nil {
				printOut(out, "\n")
			}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l cmd/sship/cmds; go vet ./cmd/sship/cmds && go test -race ./cmd/sship/cmds -count=1`
Expected: gofmt lists nothing, vet is silent, all tests pass.

- [ ] **Step 5: See the line in a terminal**

Run: `go run ./cmd/sship upgrade --dry-run`
Expected: the plan of the upgrade, without any download. This checks that the command still runs; the progress line itself is seen only during a real download, which the report lists as not verified.

- [ ] **Step 6: Commit**

```bash
git add cmd/sship/cmds/upgrade.go cmd/sship/cmds/upgrade_test.go
git commit -m "feat(cli): show the download progress in a terminal"
```

---

### Task 3: The Android binding passes the progress to the app

**Files:**
- Modify: `pkg/mobile/update.go`
- Test: `pkg/mobile/update_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces (used by Task 4):
  - `type DownloadProgressListener interface { OnDownloadProgress(downloaded int64, total int64) }` in `pkg/mobile`
  - `func DownloadAppUpdateWithProgress(appUpdate *AppUpdate, cacheDir string, listener DownloadProgressListener) (string, error)` — a nil listener is allowed.
  - `DownloadAppUpdate` keeps its signature and calls the new function with a nil listener.

- [ ] **Step 1: Write the failing test**

Append to `pkg/mobile/update_test.go`:

```go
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
	if len(listener.reports) != 1 || listener.reports[0].Downloaded != int64(len(content)) {
		t.Fatalf("listener reports = %+v, want one report with the size of the file", listener.reports)
	}
}
```

Add `update "github.com/wencaiwulue/sship/pkg/update"` to the import list when the compiler reports it missing. The other tests of this file stub `downloadAppUpdate` in the same way, because `pkg/update` accepts only the official download address.

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./pkg/mobile -run TestDownloadAppUpdateWithProgress -count=1`
Expected: FAIL to build (`undefined: DownloadProgressListener`).

- [ ] **Step 3: Implement the binding**

In `pkg/mobile/update.go`, add `"github.com/wencaiwulue/sship/pkg/update"` to the imports when it is missing, change the seam to `downloadAppUpdate = update.DownloadFileWithProgress`, and add:

```go
// DownloadProgressListener receives the progress of an app update download.
// It is called on a mobile-owned goroutine, so implementations must be
// thread-safe (the Kotlin side hops to the main thread).
type DownloadProgressListener interface {
	// OnDownloadProgress reports the bytes received so far and the size of
	// the file, which is 0 when the server did not state it.
	OnDownloadProgress(downloaded int64, total int64)
}

// DownloadAppUpdate downloads the update APK without progress reports.
func DownloadAppUpdate(appUpdate *AppUpdate, cacheDir string) (string, error) {
	return DownloadAppUpdateWithProgress(appUpdate, cacheDir, nil)
}

// DownloadAppUpdateWithProgress downloads the update APK into cacheDir/updates,
// reports its progress to listener (nil is allowed) and returns its path. The
// file must match the release metadata's SHA-256, otherwise the download is
// an error and nothing is left behind.
func DownloadAppUpdateWithProgress(appUpdate *AppUpdate, cacheDir string, listener DownloadProgressListener) (string, error) {
	if appUpdate == nil {
		return "", errors.New("no app update to download")
	}
	if cacheDir == "" {
		return "", errors.New("no cache directory for the app update")
	}
	directory := filepath.Join(cacheDir, "updates")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", err
	}
	destination := filepath.Join(directory, "sship-update.apk")
	client := update.NewClient(update.DefaultBaseURL, nil)
	var report update.DownloadProgressFunc
	if listener != nil {
		report = func(p update.DownloadProgress) {
			listener.OnDownloadProgress(p.Downloaded, p.Total)
		}
	}
	digest, err := downloadAppUpdate(context.Background(), client.HTTP, appUpdate.APKURL, destination, report)
	if err != nil {
		return "", err
	}
	if digest != appUpdate.APKSHA256 {
		_ = os.Remove(destination)
		return "", fmt.Errorf("downloaded app update does not match the release sha256")
	}
	return destination, nil
}
```

Remove the body of the old `DownloadAppUpdate` and keep its doc comment above the new short function. Update the stubs of `downloadAppUpdate` in `pkg/mobile/update_test.go` to the new signature.

- [ ] **Step 4: Run the tests**

Run: `gofmt -l pkg/mobile; go vet ./pkg/mobile && go test -race ./pkg/mobile -count=1`
Expected: gofmt lists nothing, vet is silent, all tests pass.

- [ ] **Step 5: Commit**

```bash
git add pkg/mobile/update.go pkg/mobile/update_test.go
git commit -m "feat(mobile): pass the update download progress to the app"
```

---

### Task 4: The settings page shows the progress

**Files:**
- Modify: `android/app/src/main/java/dev/sship/app/ui/settings/AppUpdateSection.kt`
- Create: `android/app/src/main/java/dev/sship/app/ui/settings/DownloadProgressText.kt`
- Create: `android/app/src/test/java/dev/sship/app/ui/settings/DownloadProgressTextTest.kt`
- Modify: `android/app/src/main/res/values/strings.xml`, `android/app/src/main/res/values-zh/strings.xml`

**Interfaces:**
- Consumes: Task 3 (`dev.sship.mobile.DownloadProgressListener`, `Mobile.downloadAppUpdateWithProgress`).
- Produces: the update row on the settings page shows the progress while a download runs.

- [ ] **Step 1: Add the two texts**

In `android/app/src/main/res/values/strings.xml`, after the entry `downloading`:

```xml
    <string name="download_progress_percent">Downloading… %1$d%%</string>
    <string name="download_progress_bytes">Downloading… %1$s</string>
```

In `android/app/src/main/res/values-zh/strings.xml`, after the entry `downloading`:

```xml
    <string name="download_progress_percent">正在下载… %1$d%%</string>
    <string name="download_progress_bytes">正在下载… %1$s</string>
```

- [ ] **Step 2: Write the failing test**

Create `android/app/src/test/java/dev/sship/app/ui/settings/DownloadProgressTextTest.kt`:

```kotlin
package dev.sship.app.ui.settings

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class DownloadProgressTextTest {

    private val context: Context = ApplicationProvider.getApplicationContext()

    @Test
    fun percentWhenTheSizeIsKnown() {
        assertEquals(
            "Downloading… 42%",
            downloadProgressText(context, downloaded = 3 * 1048576L + 150 * 1024L, total = 7 * 1048576L + 400 * 1024L),
        )
    }

    @Test
    fun sizeWhenTheSizeIsUnknown() {
        assertEquals("Downloading… 3.1 MB", downloadProgressText(context, 3 * 1048576L + 150 * 1024L, 0))
    }

    @Test
    fun unitsFollowTheSize() {
        assertEquals("Downloading… 512 B", downloadProgressText(context, 512, 0))
        assertEquals("Downloading… 1.5 KB", downloadProgressText(context, 1536, 0))
    }

    @Test
    fun neverAboveOneHundredPercent() {
        assertEquals("Downloading… 100%", downloadProgressText(context, 2 * 1048576L, 1048576L))
    }
}
```

This needs the Android SDK and cannot run on the development machine; mark the RED step as not verified and continue.

- [ ] **Step 3: Write the text function**

Create `android/app/src/main/java/dev/sship/app/ui/settings/DownloadProgressText.kt`:

```kotlin
package dev.sship.app.ui.settings

import android.content.Context
import dev.sship.app.R

/** The text shown on the update row while the update is downloading. */
fun downloadProgressText(context: Context, downloaded: Long, total: Long): String =
    if (total > 0) {
        val percent = (downloaded * 100 / total).coerceAtMost(100L)
        context.getString(R.string.download_progress_percent, percent)
    } else {
        context.getString(R.string.download_progress_bytes, sizeLabel(downloaded))
    }

/** A number of bytes in B, KB or MB, with one decimal for KB and MB. */
internal fun sizeLabel(bytes: Long): String = when {
    bytes >= 1L shl 20 -> String.format(java.util.Locale.ROOT, "%.1f MB", bytes.toDouble() / (1L shl 20))
    bytes >= 1L shl 10 -> String.format(java.util.Locale.ROOT, "%.1f KB", bytes.toDouble() / (1L shl 10))
    else -> "$bytes B"
}
```

- [ ] **Step 4: Show the progress on the update row**

In `AppUpdateSection.kt`:

1. Add a small type for one report and the listener that stores it on the main thread:

```kotlin
/** One progress report of the update download. */
internal data class UpdateDownloadProgress(val downloaded: Long, val total: Long)
```

   and inside `AppUpdateSection()`:

```kotlin
    var downloadProgress by remember { mutableStateOf<UpdateDownloadProgress?>(null) }
    // The Go side calls this on its own goroutine; the row is changed on the main thread.
    val downloadListener = remember {
        object : DownloadProgressListener {
            override fun onDownloadProgress(downloaded: Long, total: Long) {
                scope.launch {
                    downloadProgress = UpdateDownloadProgress(downloaded, total)
                }
            }
        }
    }
```

   Add `import dev.sship.mobile.DownloadProgressListener`.

2. In `download(update)`, set `downloadProgress = null` where the other state is reset, call the new download function on the IO thread:

```kotlin
                    Mobile.downloadAppUpdateWithProgress(update, context.cacheDir.absolutePath, downloadListener)
```

   and set `downloadProgress = null` after the download has ended, both when it succeeded and when it failed (before the row shows the result).

3. Where the row is composed (the place that uses `SettingRow` with the button's label), while `downloadProgress != null` show the progress as the row's second line and a progress bar under it:

```kotlin
            downloadProgress?.let { progress ->
                SettingRow(
                    title = stringResource(R.string.app_update),
                    supporting = downloadProgressText(context, progress.downloaded, progress.total),
                    onClick = {},
                )
                if (progress.total > 0) {
                    LinearProgressIndicator(
                        progress = { (progress.downloaded.toFloat() / progress.total).coerceIn(0f, 1f) },
                        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp),
                    )
                } else {
                    LinearProgressIndicator(modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp))
                }
            }
```

   Read the file first: the row that already exists keeps showing the disabled button with "Downloading…". Place the progress text and the bar so that the row shows one status, not two. If the existing row already has a second line for its state, put the progress text there instead of adding a second row, and show only the bar below it.

4. Add the imports for `LinearProgressIndicator`, `mutableStateOf`, `setValue` and `dev.sship.mobile.DownloadProgressListener`.

- [ ] **Step 5: Check what can be checked here**

Kotlin cannot be compiled on this machine. Check by reading and report:

- Both string files have the two new keys, and no key is in one file only.
- Every name used exists: `DownloadProgressListener`, `onDownloadProgress`, `Mobile.downloadAppUpdateWithProgress` (as gomobile names it: the Go function `DownloadAppUpdateWithProgress` with a pointer, string and interface argument).
- The listener stores its report on the main thread.
- The progress state is cleared when the download ends in every path.

- [ ] **Step 6: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/ui/settings android/app/src/test/java/dev/sship/app/ui/settings android/app/src/main/res
git commit -m "feat(android): show the update download progress on the settings page"
```

---

### Task 5: Documentation and final verification

**Files:**
- Modify: `README.md` and `README_ZH.md` (the sections that describe `sship upgrade` and the Android update check)

- [ ] **Step 1: Describe the progress in the READMEs**

Find the sentences that describe the upgrade of the command line client and the update check of the Android app:

```bash
grep -n -i 'upgrade\|升级' README.md | head -20
```

Add one sentence to the command line section: while a terminal is used, the download shows its progress on one line; when the output is redirected, nothing is printed during the download. Add one sentence to the Android section: the Settings page shows the progress of the download and its percentage. `README_ZH.md` is written in Chinese; follow the language and style of the surrounding text.

- [ ] **Step 2: Run the checks that work on this machine**

Run: `gofmt -l pkg cmd; go vet ./... && go test ./... -count=1`
Expected: gofmt lists nothing, vet is silent, all packages pass.

- [ ] **Step 3: Commit**

```bash
git add README.md README_ZH.md
git commit -m "docs: describe the download progress of upgrades"
```

---

## Final verification

The controller runs these after all tasks:

1. The branch compiles and its tests pass in CI: the Test workflow (Go) and the Android workflow (app build, unit tests including the new `DownloadProgressTextTest`, lint).
2. `StringResourcesTest` passes: both string files have the same keys.
3. Not verified by anything in this plan: the progress line in a real terminal and the progress bar on a phone. The final report names both and how to check them: run `sship upgrade` in a terminal on a slow network; on the phone, open Settings and start an update download.
