package mobile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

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

// failingLogFile stands in for a disk that fills up: it lets its first write
// through to the real file and fails every write after it.
type failingLogFile struct {
	io.WriteCloser
	wrote int
}

func (f *failingLogFile) Write(p []byte) (int, error) {
	if f.wrote > 0 {
		return 0, errors.New("disk full")
	}
	n, err := f.WriteCloser.Write(p)
	f.wrote += n
	return n, err
}

// blockNextLogFileOpen makes the writer's next open wait until release is
// closed. Later opens, and that one once released, use the real file.
func blockNextLogFileOpen(t *testing.T, entered chan struct{}, release chan struct{}) {
	t.Helper()
	old := openLogFile
	var once sync.Once
	openLogFile = func(dir string) (io.WriteCloser, int, error) {
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-release
		}
		return old(dir)
	}
	restoreLogFileOpener(t, old)
}

// failNextLogFileOpen makes the writer's next open return a file that fails
// every write after its first. The open after it uses the real file.
func failNextLogFileOpen(t *testing.T) {
	t.Helper()
	old := openLogFile
	var once sync.Once
	openLogFile = func(dir string) (io.WriteCloser, int, error) {
		first := false
		once.Do(func() { first = true })
		if !first {
			return old(dir)
		}
		file, size, err := old(dir)
		if err != nil {
			return nil, 0, err
		}
		return &failingLogFile{WriteCloser: file}, size, nil
	}
	restoreLogFileOpener(t, old)
}

// restoreLogFileOpener puts the opener back once the writer has stopped, so
// the goroutine never sees the change.
func restoreLogFileOpener(t *testing.T, old func(dir string) (io.WriteCloser, int, error)) {
	t.Helper()
	t.Cleanup(func() {
		stopLogFileWriter()
		openLogFile = old
	})
}

// waitForLogFile calls step, then asks for a flush, until the file contains
// want, and returns the content. step may be nil.
func waitForLogFile(t *testing.T, path, want string, step func()) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if step != nil {
			step()
		}
		flushLogFilesNow(t)
		if content, err := os.ReadFile(path); err == nil && strings.Contains(string(content), want) {
			return string(content)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not hold %q within 3s:\n%s", filepath.Base(path), want, readLogFile(t, path))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLogFileRecoversAfterFlushErrorOnOpenFile(t *testing.T) {
	dir := startTestLogWriter(t, 2<<20)
	path := filepath.Join(dir, logFileBaseName)
	failNextLogFileOpen(t)

	addLogToRing("kept before the disk filled")
	flushLogFilesNow(t)
	addLogToRing("dropped while the disk was full")
	flushLogFilesNow(t)

	// The writer drops lines until its retry wait is over, so the test keeps
	// logging until one is written to a newly opened file.
	content := waitForLogFile(t, path, "written after the disk recovered", func() {
		addLogToRing("written after the disk recovered")
	})
	for _, want := range []string{"kept before the disk filled", "written after the disk recovered"} {
		if !strings.Contains(content, want) {
			t.Fatalf("the log file lacks %q:\n%s", want, content)
		}
	}
	if strings.Contains(content, "dropped while the disk was full") {
		t.Fatalf("a line dropped during the failure was replayed:\n%s", content)
	}
	if names := LogFiles(); names != path {
		t.Fatalf("LogFiles = %q, want only %q", names, path)
	}
}

func TestLogFileFullQueueDropsLinesWithoutBlocking(t *testing.T) {
	oldQueue := logFileQueueSize
	logFileQueueSize = 1
	dir := startTestLogWriter(t, 2<<20)
	logFileQueueSize = oldQueue
	entered, release := make(chan struct{}), make(chan struct{})
	blockNextLogFileOpen(t, entered, release)

	// The writer takes the first line and waits inside the open, so the one
	// place in the queue is free for the second line only.
	addLogToRing("taken by the writer")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the log file writer did not open the file")
	}
	addLogToRing("kept in the queue")
	start := time.Now()
	addLogToRing("dropped because the queue is full")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("logging blocked for %v while the queue was full", elapsed)
	}
	FlushLogFiles()
	logFileMu.RLock()
	writer := logFileWriterInstance
	logFileMu.RUnlock()
	if got := len(writer.control); got != 1 {
		t.Errorf("the writer holds %d flush requests while busy, want 1", got)
	}
	close(release)

	content := waitForLogFile(t, filepath.Join(dir, logFileBaseName), "kept in the queue", nil)
	if strings.Contains(content, "dropped because the queue is full") {
		t.Fatalf("a line dropped from a full queue reached the file:\n%s", content)
	}
	if !strings.Contains(GetLogs(), "dropped because the queue is full") {
		t.Fatal("the in-memory log lost the line dropped from a full queue")
	}
}
