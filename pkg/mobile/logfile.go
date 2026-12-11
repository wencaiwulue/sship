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
	logFileMu             sync.RWMutex
	logFileWriterInstance *logFileWriter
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
