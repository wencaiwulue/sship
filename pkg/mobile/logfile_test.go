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
