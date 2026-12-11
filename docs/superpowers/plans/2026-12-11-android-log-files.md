# Android Log Files Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Save the Android app's log lines to rotating files in the app's private directory so that events from hours ago can still be exported, and let the user share those files.

**Architecture:** The Go log hook that already copies every line into the in-memory ring also hands the line to a supervised background writer in `pkg/mobile`. The writer batches lines into `sship.log`, rotates at 2 MB, keeps three files, and never blocks or fails the caller: when its queue is full or the disk rejects a write it drops lines for the file and retries later. The Kotlin side passes the private directory to Go, asks for a flush when the app goes to the background or the connection state changes, and shares the files through a FileProvider limited to that directory.

**Tech Stack:** Go 1.26, gomobile, Android Kotlin/Compose, Robolectric.

## Global Constraints

- 每一条写入内存日志的记录，同时追加到文件；时间戳使用 UTC、带日期，与内存日志一致。
- 单个文件最大 2 MB，最多保留最近 3 个文件。
- 文件保存在应用私有目录下的 `logs` 子目录，不需要存储权限。
- 写入在后台进行；队列已满或写入失败时只丢弃文件日志，记录日志的代码不得阻塞，VPN 不受影响。失败后每隔一段时间重试，成功后继续写入新日志。
- 要求立即写出时，队列中尚未写出的内容全部写入文件。
- 后台任务在停止时退出；只启动一次，之后用同一目录的调用不产生副作用。
- gomobile 的限制：只有 `[]byte` 可以跨边界，字符串列表用换行连接的字符串传递；返回 `error` 的函数在 Kotlin 里抛出异常。
- Android 的单元测试运行在 JVM 里，不能调用 Go 函数。调用 Go 的代码必须放在单元测试不会执行的路径上。
- 日志页面增加“分享已保存的日志”按钮，通过系统分享面板分享所有保存的日志文件；没有日志文件时按钮不可用。现有的“复制”和“分享”按钮保持不变。
- 其他应用只能通过 FileProvider 读取 `filesDir/logs` 下的文件，访问不到应用的其他文件。
- 遵守 `AGENTS.md`：每个资源有唯一所有者，所有 goroutine 归 supervisor 所有并在关闭时 join，未执行的检查必须标记为未验证。
- 本机没有 Android 工具链；Android 的构建和单元测试以 CI 为准。

---

### Task 1: Background log file writer

**Files:**
- Create: `pkg/mobile/logfile.go`
- Modify: `pkg/mobile/logbuf.go` (the function `addLogToRing`)
- Test: `pkg/mobile/logfile_test.go` (create)

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (used by Task 2, and by `addLogToRing`):
  - variables `logFileMaxBytes` (`int`, `2 << 20`), `logFileKeep` (`int`, `3`), `logFileQueueSize` (`int`, `256`), `logFileRetryWait` (`time.Duration`, `10 * time.Second`)
  - `const logFileBaseName = "sship.log"`
  - `func SetLogDirectory(dir string) error`
  - `func FlushLogFiles()`
  - `func LogFiles() string`
  - `func enqueueLogFile(line string)`
  - for tests: `func flushLogFilesNow()`, `func stopLogFileWriter()`, `var logFileWriterInstance *logFileWriter` guarded by `logFileMu`

- [ ] **Step 1: Write the failing tests**

Create `pkg/mobile/logfile_test.go`:

```go
package mobile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startTestLogWriter points the file writer at a temporary directory with
// small limits, and stops it when the test ends.
func startTestLogWriter(t *testing.T, maxBytes int) string {
	t.Helper()
	oldMax, oldKeep, oldRetry := logFileMaxBytes, logFileKeep, logFileRetryWait
	// The limits are set before the writer starts: it reads them as it runs.
	logFileMaxBytes, logFileKeep, logFileRetryWait = maxBytes, 3, 20*time.Millisecond
	stopLogFileWriter()
	t.Cleanup(func() {
		stopLogFileWriter()
		logFileMaxBytes, logFileKeep, logFileRetryWait = oldMax, oldKeep, oldRetry
	})
	dir := t.TempDir()
	if err := SetLogDirectory(dir); err != nil {
		t.Fatalf("SetLogDirectory: %v", err)
	}
	return dir
}

func readLogFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return string(content)
}

func TestLogFileReceivesEveryRingLine(t *testing.T) {
	dir := startTestLogWriter(t, 2<<20)
	for _, line := range []string{"first line", "second line", "third line"} {
		addLogToRing(line)
	}
	flushLogFilesNow(t)

	content := readLogFile(t, filepath.Join(dir, logFileBaseName))
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("log file has %d lines, want 3:\n%s", len(lines), content)
	}
	for i, want := range []string{"first line", "second line", "third line"} {
		fields := strings.Fields(lines[i])
		if len(fields) < 2 || strings.Join(fields[1:], " ") != want {
			t.Fatalf("line %d = %q, want a UTC timestamp followed by %q", i, lines[i], want)
		}
		if _, err := time.Parse(time.RFC3339, fields[0]); err != nil {
			t.Fatalf("line %d starts with %q, want an RFC 3339 timestamp", i, fields[0])
		}
	}
}

func TestLogFileRotatesAndKeepsThreeFiles(t *testing.T) {
	dir := startTestLogWriter(t, 300)
	// About 60 bytes per line: more than five files' worth.
	for i := 0; i < 30; i++ {
		addLogToRing("rotating line number that is long enough to fill the file")
	}
	flushLogFilesNow(t)

	names := LogFiles()
	if names != strings.Join([]string{
		filepath.Join(dir, "sship.log.2"), filepath.Join(dir, "sship.log.1"), filepath.Join(dir, "sship.log"),
	}, "\n") {
		t.Fatalf("LogFiles = %q, want the current file and the two previous ones", names)
	}
	for _, name := range strings.Split(names, "\n") {
		if size := len(readLogFile(t, name)); size > logFileMaxBytes {
			t.Fatalf("%s holds %d bytes, want at most %d", filepath.Base(name), size, logFileMaxBytes)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sship.log.3")); !os.IsNotExist(err) {
		t.Fatalf("a fourth file was kept: %v", err)
	}
	newest := readLogFile(t, filepath.Join(dir, logFileBaseName))
	if !strings.Contains(newest, "rotating line number") {
		t.Fatalf("newest file has no log lines:\n%s", newest)
	}
}

func TestLogFileWriteFailureDoesNotBlockAndRecovers(t *testing.T) {
	dir := startTestLogWriter(t, 2<<20)
	// A directory in place of the log file makes every write fail.
	if err := os.Mkdir(filepath.Join(dir, logFileBaseName), 0o700); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	addLogToRing("written while the disk rejects writes")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("logging blocked for %v while the disk rejected writes", elapsed)
	}
	if !strings.Contains(GetLogs(), "written while the disk rejects writes") {
		t.Fatal("the in-memory log lost the line that could not be written to the file")
	}
	flushLogFilesNow(t)
	time.Sleep(50 * time.Millisecond)

	// The disk accepts writes again: later lines are written, the dropped one
	// is not replayed.
	if err := os.Remove(filepath.Join(dir, logFileBaseName)); err != nil {
		t.Fatal(err)
	}
	addLogToRing("written after the disk recovered")
	deadline := time.Now().Add(3 * time.Second)
	for {
		flushLogFilesNow(t)
		if content, err := os.ReadFile(filepath.Join(dir, logFileBaseName)); err == nil && strings.Contains(string(content), "written after the disk recovered") {
			if strings.Contains(string(content), "written while the disk rejects writes") {
				t.Fatal("a line dropped during the failure was replayed")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no log line was written after the disk recovered")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLogFileStopDrainsTheQueueAndEnds(t *testing.T) {
	dir := startTestLogWriter(t, 2<<20)
	addLogToRing("queued before stop")
	logFileMu.RLock()
	writer := logFileWriterInstance
	logFileMu.RUnlock()
	stopLogFileWriter()

	content := readLogFile(t, filepath.Join(dir, logFileBaseName))
	if !strings.Contains(content, "queued before stop") {
		t.Fatalf("a queued line was lost on stop:\n%s", content)
	}
	select {
	case <-writer.done:
	default:
		t.Fatal("the writer goroutine did not exit on stop")
	}
}

func TestLogDirectoryIsInstalledOnce(t *testing.T) {
	stopLogFileWriter()
	t.Cleanup(stopLogFileWriter)
	first := t.TempDir()
	if err := SetLogDirectory(first); err != nil {
		t.Fatal(err)
	}
	if err := SetLogDirectory(t.TempDir()); err != nil {
		t.Fatalf("a second call must be a no-op, got %v", err)
	}
	addLogToRing("goes to the first directory")
	flushLogFilesNow(t)
	if !strings.Contains(readLogFile(t, filepath.Join(first, logFileBaseName)), "goes to the first directory") {
		t.Fatal("a later call to SetLogDirectory redirected the log files")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/mobile -run 'TestLogFile|TestLogDirectory' -count=1`
Expected: FAIL to build (`undefined: SetLogDirectory`, `undefined: logFileMaxBytes`).

- [ ] **Step 3: Implement the writer**

Create `pkg/mobile/logfile.go`:

```go
package mobile

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Log file limits. Variables so tests can use small values.
var (
	// logFileMaxBytes is the size at which a new log file is started.
	logFileMaxBytes = 2 << 20
	// logFileKeep is how many log files are kept, the current one included.
	logFileKeep = 3
	// logFileQueueSize bounds the lines waiting for the disk. A full queue
	// drops lines for the file; the in-memory ring keeps them.
	logFileQueueSize = 256
	// logFileRetryWait is how long the writer waits after a failed write.
	logFileRetryWait = 10 * time.Second
)

// logFileBaseName is the current log file; rotated files get ".1", ".2".
const logFileBaseName = "sship.log"

// logFileRequest asks the writer to flush, and to stop when stop is set.
// reply is closed when the request has been handled; it may be nil.
type logFileRequest struct {
	stop  bool
	reply chan struct{}
}

type logFileWriter struct {
	dir     string
	queue   chan string
	control chan logFileRequest
	done    chan struct{}
}

var (
	logFileMu              sync.RWMutex
	logFileWriterInstance  *logFileWriter
)

// SetLogDirectory starts writing log lines to rotating files under dir. The
// first call takes effect; later calls do nothing, whichever directory they
// name, so the directory cannot change under a running writer.
func SetLogDirectory(dir string) error {
	logFileMu.Lock()
	defer logFileMu.Unlock()
	if logFileWriterInstance != nil {
		return nil
	}
	if dir == "" {
		return errors.New("mobile: log directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	writer := &logFileWriter{
		dir:     dir,
		queue:   make(chan string, logFileQueueSize),
		control: make(chan logFileRequest),
		done:    make(chan struct{}),
	}
	logFileWriterInstance = writer
	go writer.run()
	return nil
}

// enqueueLogFile hands one log line to the writer. It never waits: when the
// queue is full the line is left out of the file and stays in the ring.
func enqueueLogFile(line string) {
	logFileMu.RLock()
	writer := logFileWriterInstance
	logFileMu.RUnlock()
	if writer == nil {
		return
	}
	select {
	case writer.queue <- line:
	default:
	}
}

// FlushLogFiles asks the writer to write out the lines it is holding. It
// returns at once and does not wait for the disk.
func FlushLogFiles() {
	logFileMu.RLock()
	writer := logFileWriterInstance
	logFileMu.RUnlock()
	if writer == nil {
		return
	}
	select {
	case writer.control <- logFileRequest{reply: make(chan struct{}, 1)}:
	default:
	}
}

// LogFiles returns the saved log files, oldest first, one path per line.
// The list is a single string because gomobile cannot bind a string slice.
func LogFiles() string {
	logFileMu.RLock()
	writer := logFileWriterInstance
	logFileMu.RUnlock()
	if writer == nil {
		return ""
	}
	var names []string
	for i := logFileKeep - 1; i >= 1; i-- {
		name := filepath.Join(writer.dir, logFileName(i))
		if _, err := os.Stat(name); err == nil {
			names = append(names, name)
		}
	}
	if _, err := os.Stat(filepath.Join(writer.dir, logFileBaseName)); err == nil {
		names = append(names, filepath.Join(writer.dir, logFileBaseName))
	}
	return strings.Join(names, "\n")
}

func logFileName(rotation int) string {
	if rotation == 0 {
		return logFileBaseName
	}
	return logFileBaseName + "." + strconv.Itoa(rotation)
}

// flushLogFilesNow writes out the queued lines and returns when they are on
// disk or were dropped. Tests use it; the app uses FlushLogFiles.
func flushLogFilesNow(t testing.TB) {
	t.Helper()
	logFileMu.RLock()
	writer := logFileWriterInstance
	logFileMu.RUnlock()
	if writer == nil {
		return
	}
	waitFor(t, writer, logFileRequest{reply: make(chan struct{}, 1)})
}

// stopLogFileWriter drains the queue, flushes, ends the writer and waits for
// its goroutine. It is a no-op when no writer is running.
func stopLogFileWriter() {
	logFileMu.Lock()
	writer := logFileWriterInstance
	logFileWriterInstance = nil
	logFileMu.Unlock()
	if writer == nil {
		return
	}
	writer.control <- logFileRequest{stop: true}
	<-writer.done
}

func waitFor(t testing.TB, writer *logFileWriter, request logFileRequest) {
	t.Helper()
	select {
	case writer.control <- request:
	case <-writer.done:
		return
	case <-time.After(5 * time.Second):
		t.Fatalf("the log file writer did not answer a request")
	}
	select {
	case <-request.reply:
	case <-time.After(5 * time.Second):
		t.Fatalf("the log file writer did not finish a request")
	}
}

// run owns the log file. It ends when a stop request arrives, after writing
// what it was holding.
func (w *logFileWriter) run() {
	defer close(w.done)
	sink := &logFileSink{dir: w.dir}
	defer sink.close()
	var retry *time.Timer
	var retryCh <-chan time.Time
	broken := false
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()
	fail := func() {
		broken = true
		if retry != nil {
			retry.Stop()
		}
		retry = time.NewTimer(logFileRetryWait)
		retryCh = retry.C
	}
	for {
		select {
		case <-retryCh:
			retryCh, broken = nil, false
		case request := <-w.control:
			if !broken {
				if err := w.drain(sink); err != nil {
					fail()
				}
			}
			if request.reply != nil {
				close(request.reply)
			}
			if request.stop {
				return
			}
		case line := <-w.queue:
			if broken {
				continue
			}
			if err := sink.append(line); err != nil {
				fail()
				continue
			}
			// Write out the batch once nothing else is waiting.
			if len(w.queue) == 0 {
				if err := sink.flush(); err != nil {
					fail()
				}
			}
		}
	}
}

// drain writes every line that is waiting, then flushes.
func (w *logFileWriter) drain(sink *logFileSink) error {
	for {
		select {
		case line := <-w.queue:
			if err := sink.append(line); err != nil {
				return err
			}
		default:
			return sink.flush()
		}
	}
}

// logFileSink is the open log file. It writes through a small buffer and
// starts a new file at logFileMaxBytes.
type logFileSink struct {
	dir     string
	file    *os.File
	out     *bufio.Writer
	written int
}

func (s *logFileSink) open() error {
	if s.file != nil {
		return nil
	}
	file, err := os.OpenFile(filepath.Join(s.dir, logFileBaseName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	s.file, s.out, s.written = file, bufio.NewWriter(file), int(info.Size())
	return nil
}

func (s *logFileSink) append(line string) error {
	if err := s.open(); err != nil {
		return err
	}
	if s.written > 0 && s.written+len(line)+1 > logFileMaxBytes {
		if err := s.rotate(); err != nil {
			return err
		}
	}
	n, err := s.out.WriteString(line + "\n")
	s.written += n
	return err
}

func (s *logFileSink) flush() error {
	if s.out == nil {
		return nil
	}
	if err := s.out.Flush(); err != nil {
		return err
	}
	if info, err := s.file.Stat(); err == nil {
		s.written = int(info.Size())
	}
	return nil
}

// rotate closes the current file and moves the saved files one step back,
// dropping the oldest beyond logFileKeep.
func (s *logFileSink) rotate() error {
	if err := s.flush(); err != nil {
		return err
	}
	_ = s.file.Close()
	s.file, s.out, s.written = nil, nil, 0
	for i := logFileKeep - 2; i >= 0; i-- {
		_ = os.Rename(filepath.Join(s.dir, logFileName(i)), filepath.Join(s.dir, logFileName(i+1)))
	}
	return s.open()
}

func (s *logFileSink) close() {
	if s.out != nil {
		_ = s.out.Flush()
	}
	if s.file != nil {
		_ = s.file.Close()
		s.file, s.out = nil, nil
	}
}
```

- [ ] **Step 4: Feed every ring line to the writer**

In `pkg/mobile/logbuf.go`, in `addLogToRing`, after the line has been stored in the ring (after the `if ring.count < ringSize { ... return }` block and the overwrite that follows), add:

```go
	enqueueLogFile(entry)
```

Place it so it runs on both branches: store the entry at the end of the function. If the early `return` in the `ring.count < ringSize` branch makes that impossible, restructure the function so both branches fall through to one `enqueueLogFile(entry)` at the end.

- [ ] **Step 5: Run the tests**

Run: `gofmt -w pkg/mobile/logfile.go pkg/mobile/logfile_test.go && go vet ./pkg/mobile && go test ./pkg/mobile -run 'TestLogFile|TestLogDirectory|TestRing' -count=5`
Expected: PASS.

Run: `go test -race ./pkg/mobile -count=3`
Expected: PASS with no race report.

- [ ] **Step 6: Commit**

```bash
git add pkg/mobile/logfile.go pkg/mobile/logfile_test.go pkg/mobile/logbuf.go
git commit -m "feat(mobile): save log lines to rotating files"
```

---

### Task 2: Android wiring, sharing and documentation

> **Corrections made during implementation (the code in this branch is authoritative):** `installLogFiles` also catches `LinkageError`, because a unit test builds the service without the Go library; the state-change hook is installed only when `installLogFiles` succeeds; both flush calls go through `requestLogFlush`, which does nothing without the Go library; and the share button reads the list of saved files from state that the existing IO polling refreshes, not from Go during composition.


**Files:**
- Create: `android/app/src/main/java/dev/sship/app/AppLogs.kt`
- Modify: `android/app/src/main/java/dev/sship/app/MainActivity.kt`
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt` (`onCreate`)
- Modify: `android/app/src/main/java/dev/sship/app/VpnController.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/LogsScreen.kt`
- Create: `android/app/src/main/res/xml/log_paths.xml`
- Modify: `android/app/src/main/AndroidManifest.xml`
- Test: `android/app/src/test/java/dev/sship/app/AppLogsTest.kt` (create)
- Modify: `README.md`, `README_ZH.md`

**Interfaces:**
- Consumes: `Mobile.setLogDirectory(dir)`, `Mobile.flushLogFiles()`, `Mobile.logFiles()` — the gomobile names of `SetLogDirectory`, `FlushLogFiles` and `LogFiles` from Task 1. `setLogDirectory` throws when Go returns an error.
- Produces: `internal fun logDirectory(context: Context): File`, `internal fun installLogFiles(context: Context): Boolean`, `internal fun logFileUris(context: Context, paths: List<String>): List<Uri>`, `internal fun shareLogFilesIntent(uris: List<Uri>): Intent`, `internal fun shareLogFiles(context: Context)`, and `internal var onStateChange: () -> Unit` on `VpnController`.

- [ ] **Step 1: Write the failing Kotlin tests**

Create `android/app/src/test/java/dev/sship/app/AppLogsTest.kt`:

```kotlin
package dev.sship.app

import android.content.Intent
import android.net.Uri
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class AppLogsTest {
    private val context = androidx.test.core.app.ApplicationProvider.getApplicationContext<android.content.Context>()

    @Test
    fun `log files live in a private directory of the app`() {
        assertEquals(File(context.filesDir, "logs"), logDirectory(context))
    }

    @Test
    fun `every saved log file becomes a shareable uri`() {
        val dir = logDirectory(context).apply { mkdirs() }
        val oldest = File(dir, "sship.log.2").apply { writeText("oldest") }
        val newest = File(dir, "sship.log").apply { writeText("newest") }
        try {
            val uris = logFileUris(context, listOf(oldest.absolutePath, "", newest.absolutePath))

            assertEquals(2, uris.size)
            for (uri in uris) {
                assertEquals("content", uri.scheme)
                assertTrue(uri.toString().startsWith("content://${context.packageName}.logs/"))
            }
            val intent = shareLogFilesIntent(uris)
            assertEquals(Intent.ACTION_SEND_MULTIPLE, intent.action)
            assertEquals(2, intent.getParcelableArrayListExtra<Uri>(Intent.EXTRA_STREAM)?.size)
            assertTrue(intent.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION != 0)
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `no log file means nothing to share`() {
        logDirectory(context).deleteRecursively()
        assertTrue(logFileUris(context, listOf("", " ")).isEmpty())
    }
}
```

The Kotlin tests cannot be run locally. Leave them for the Android workflow.

- [ ] **Step 2: Add the Go calls and the share helpers**

Create `android/app/src/main/java/dev/sship/app/AppLogs.kt`:

```kotlin
package dev.sship.app

import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.core.content.FileProvider
import dev.sship.mobile.Mobile
import java.io.File

internal const val LOG_DIRECTORY = "logs"

/** The app's private directory that holds the saved log files. */
internal fun logDirectory(context: Context): File = File(context.filesDir, LOG_DIRECTORY)

/**
 * Starts saving log lines to files. The engine takes the first directory it
 * is given and ignores later calls, so this is safe to call from every entry
 * point: the activity and the VPN service, which Android can start on its
 * own for an always-on VPN. Returns false when the files could not be set up;
 * logging then stays in memory only.
 */
internal fun installLogFiles(context: Context): Boolean =
    try {
        Mobile.setLogDirectory(logDirectory(context).absolutePath)
        true
    } catch (e: Exception) {
        false
    }

/** The saved log files as URIs the system share sheet may read. */
internal fun logFileUris(context: Context, paths: List<String>): List<Uri> =
    paths.filter { it.isNotBlank() }.map { path ->
        FileProvider.getUriForFile(context, "${context.packageName}.logs", File(path))
    }

internal fun shareLogFilesIntent(uris: List<Uri>): Intent =
    Intent(Intent.ACTION_SEND_MULTIPLE).apply {
        type = "text/plain"
        putExtra(Intent.EXTRA_SUBJECT, "sship logs")
        putParcelableArrayListExtra(Intent.EXTRA_STREAM, ArrayList(uris))
        addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    }

/** Opens the system share sheet with every saved log file. */
internal fun shareLogFiles(context: Context) {
    val uris = logFileUris(context, Mobile.logFiles().split('\n'))
    if (uris.isEmpty()) return
    context.startActivity(
        Intent.createChooser(shareLogFilesIntent(uris), "Share sship logs"),
    )
}
```

- [ ] **Step 3: Install the directory and ask for flushes**

In `android/app/src/main/java/dev/sship/app/MainActivity.kt`, add at the start of `onCreate`, directly after `super.onCreate(savedInstanceState)`:

```kotlin
        installLogFiles(applicationContext)
```

and add this method to the class:

```kotlin
    override fun onPause() {
        // The app is going to the background: the system may stop the
        // process at any time, so write out the log lines being held.
        Mobile.flushLogFiles()
        super.onPause()
    }
```

Add `import dev.sship.mobile.Mobile` to the imports of `MainActivity.kt`.

In `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`, in `onCreate`, directly after `super.onCreate()`:

```kotlin
        // The service can be started by the system without the activity.
        installLogFiles(applicationContext)
```

In `android/app/src/main/java/dev/sship/app/VpnController.kt`, add above `update`:

```kotlin
    // Runs whenever the connection state changes. The service installs a
    // hook that asks the engine to write out held log lines, so that a
    // disconnect or a failed reconnect is on disk right away. Unit tests
    // leave it empty because they cannot call into Go.
    internal var onStateChange: () -> Unit = {}
```

and change `update` to:

```kotlin
    internal fun update(s: VpnState) {
        onStateChange()
        _state.value = s
    }
```

In `SshipVpnService.onCreate`, directly below the `installLogFiles` line:

```kotlin
        VpnController.onStateChange = { Mobile.flushLogFiles() }
```

- [ ] **Step 4: Limit file sharing to the log directory**

Create `android/app/src/main/res/xml/log_paths.xml`:

```xml
<?xml version="1.0" encoding="utf-8"?>
<!-- Only the saved log files (filesDir/logs) are shared through the system
     share sheet. No other file of the app is reachable. -->
<paths xmlns:android="http://schemas.android.com/apk/res/android">
    <files-path name="logs" path="logs/" />
</paths>
```

In `android/app/src/main/AndroidManifest.xml`, directly after the existing `<provider>` element for updates, add:

```xml
        <!-- Shares only filesDir/logs (res/xml/log_paths.xml) with the system
             share sheet, for the saved log files. -->
        <provider
            android:name="androidx.core.content.FileProvider"
            android:authorities="${applicationId}.logs"
            android:exported="false"
            android:grantUriPermissions="true">
            <meta-data
                android:name="android.support.FILE_PROVIDER_PATHS"
                android:resource="@xml/log_paths" />
        </provider>
```

- [ ] **Step 5: Add the share button**

In `android/app/src/main/java/dev/sship/app/ui/LogsScreen.kt`, add `import dev.sship.mobile.Mobile` if it is not there yet, and add inside the second `Row`, directly after the existing “Share” `TextButton`:

```kotlin
        TextButton(
            onClick = { shareLogFiles(context) },
            enabled = Mobile.logFiles().isNotEmpty(),
        ) {
            Text("Share saved logs")
        }
```

Add `import dev.sship.app.shareLogFiles` to the imports of `LogsScreen.kt`.

- [ ] **Step 6: Document the behaviour**

In `README.md`, in the Android section after the paragraph that mentions the in-app log view, add:

```markdown
**Saved log files.** The app also writes its log to files in its private
storage, so events from hours ago can still be exported. Up to three files of
2 MB each are kept. On the Logs page, “Share saved logs” sends them through
the system share sheet. The log never contains passwords or key contents, but
it does contain the server address and the assigned peer addresses. The files
are removed when the app is uninstalled.
```

In `README_ZH.md`, at the same place:

```markdown
**日志文件。** 应用还会把日志持续写入自己的私有目录，因此几个小时之前的记录仍然可以导出。最多保留 3 个
文件，每个不超过 2 MB。在日志页面点击“Share saved logs”，可以通过系统分享面板把它们发出去。日志不包含
密码和密钥内容，但包含服务器地址和分配到的 peer 地址。卸载应用时这些文件会被删除。
```

Find the place by searching for `Logs` in the Android section of `README.md` and `日志` in `README_ZH.md`. If neither section mentions the log view, add the paragraph at the end of the Android section.

- [ ] **Step 7: Run the Go gates and record what CI must cover**

Run: `gofmt -l pkg cmd internal; go vet ./... && go test ./... -count=1`
Expected: PASS.

Do not claim the Kotlin changes as verified. Record in the task report that the Android workflow of the pull request compiles them and runs the unit tests, and that the share flow on a device is unverified.

- [ ] **Step 8: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/AppLogs.kt android/app/src/main/java/dev/sship/app/MainActivity.kt android/app/src/main/java/dev/sship/app/SshipVpnService.kt android/app/src/main/java/dev/sship/app/VpnController.kt android/app/src/main/java/dev/sship/app/ui/LogsScreen.kt android/app/src/main/res/xml/log_paths.xml android/app/src/main/AndroidManifest.xml android/app/src/test/java/dev/sship/app/AppLogsTest.kt README.md README_ZH.md
git commit -m "feat(android): save log lines to files and share them"
```
