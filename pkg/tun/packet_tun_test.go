package tun

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestPacketTUNKeepsPacketBoundaries(t *testing.T) {
	device := NewPacketTUN()
	defer device.Close()
	conn := device.Conn()

	first := []byte{1, 1, 1}
	second := []byte{2, 2}
	if err := device.Inject(first); err != nil {
		t.Fatal(err)
	}
	if err := device.Inject(second); err != nil {
		t.Fatal(err)
	}

	buffer := make([]byte, 1500)
	for _, want := range [][]byte{first, second} {
		n, err := conn.Read(buffer)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buffer[:n], want) {
			t.Fatalf("read %v, want %v", buffer[:n], want)
		}
	}

	if _, err := conn.Write([]byte{9, 9}); err != nil {
		t.Fatal(err)
	}
	packet, err := device.Next(time.Second)
	if err != nil || !bytes.Equal(packet, []byte{9, 9}) {
		t.Fatalf("Next = %v, %v", packet, err)
	}
}

func TestPacketTUNReadDeadlineAndClose(t *testing.T) {
	device := NewPacketTUN()
	conn := device.Conn()

	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1500)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Read = %v, want a deadline error", err)
	}

	if err := device.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1500)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Read after Close = %v, want net.ErrClosed", err)
	}
	if _, err := conn.Write([]byte{1}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Write after Close = %v, want net.ErrClosed", err)
	}
	if _, err := device.Next(time.Second); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Next after Close = %v, want net.ErrClosed", err)
	}
	if err := device.Inject([]byte{1}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Inject after Close = %v, want net.ErrClosed", err)
	}
}

func TestPacketTUNRejectsOversizedRead(t *testing.T) {
	device := NewPacketTUN()
	defer device.Close()
	if err := device.Inject(make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	if _, err := device.Conn().Read(make([]byte, 10)); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("Read = %v, want io.ErrShortBuffer", err)
	}
}

func TestPacketTUNReplacedDeadlineDoesNotEndRead(t *testing.T) {
	device := NewPacketTUN()
	conn := device.Conn()

	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)

	errs := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 1500))
		errs <- err
	}()
	_ = device.Close()
	select {
	case err := <-errs:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Read = %v, want net.ErrClosed: the replaced deadline still ended the read", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Read did not return after Close")
	}
}

func TestPacketTUNDeadlineKeepsExpiring(t *testing.T) {
	device := NewPacketTUN()
	defer device.Close()
	conn := device.Conn()

	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetWriteDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := conn.Read(make([]byte, 1500)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("Read %d = %v, want a deadline error", attempt+1, err)
		}
	}
	if _, err := conn.Write([]byte{1}); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Write = %v, want a deadline error after the write deadline passed", err)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 1500))
		errs <- err
	}()
	if err := device.Inject([]byte{7}); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; err != nil {
		t.Fatalf("Read after clearing the deadline = %v, want success", err)
	}
}

// TestPacketTUNConcurrent runs every side of the device against the others,
// with Close called repeatedly while they run. It fails on a panic, an error
// other than net.ErrClosed and os.ErrDeadlineExceeded, or a packet that no
// test payload produced.
func TestPacketTUNConcurrent(t *testing.T) {
	device := NewPacketTUN()
	conn := device.Conn()

	payloads := [][]byte{{1}, {2, 2}, {3, 3, 3}, {4, 4, 4, 4}, {5, 5, 5, 5, 5}}
	known := make(map[string]bool, len(payloads))
	for _, payload := range payloads {
		known[string(payload)] = true
	}

	// checkErr and checkPacket run on the worker goroutines, so they report
	// with Error instead of Fatal.
	checkErr := func(op string, err error) {
		if err == nil || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		t.Errorf("%s returned %v, want nil, net.ErrClosed or os.ErrDeadlineExceeded", op, err)
	}
	checkPacket := func(op string, packet []byte) {
		if !known[string(packet)] {
			t.Errorf("%s returned packet %v, which is not one of the test payloads", op, packet)
		}
	}

	const workers = 4
	stop := make(chan struct{})
	var wg sync.WaitGroup
	worker := func(name string, loop func(iteration int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for iteration := 0; ; iteration++ {
				select {
				case <-stop:
					return
				default:
				}
				loop(iteration)
			}
		}()
	}

	for i := 0; i < workers; i++ {
		worker("Inject", func(iteration int) {
			checkErr("Inject", device.Inject(payloads[iteration%len(payloads)]))
		})
	}
	for i := 0; i < workers; i++ {
		worker("Next", func(iteration int) {
			packet, err := device.Next(2 * time.Millisecond)
			checkErr("Next", err)
			if err == nil {
				checkPacket("Next", packet)
			}
		})
	}
	for i := 0; i < workers; i++ {
		buffer := make([]byte, 1500)
		worker("Read", func(iteration int) {
			checkErr("SetReadDeadline", conn.SetReadDeadline(time.Now().Add(2*time.Millisecond)))
			n, err := conn.Read(buffer)
			checkErr("Read", err)
			if err == nil {
				checkPacket("Read", buffer[:n])
			}
		})
	}
	for i := 0; i < workers; i++ {
		worker("Write", func(iteration int) {
			payload := payloads[iteration%len(payloads)]
			n, err := conn.Write(payload)
			checkErr("Write", err)
			if err == nil && n != len(payload) {
				t.Errorf("Write wrote %d bytes, want %d", n, len(payload))
			}
		})
	}
	for i := 0; i < workers; i++ {
		worker("Close", func(int) {
			checkErr("Close", device.Close())
		})
	}

	// The workers stop on the signal alone; the pause only sets how long they
	// overlap, so the result does not depend on it.
	time.Sleep(20 * time.Millisecond)
	close(stop)

	checkErr("Close after the workers stopped", device.Close())
	returned := make(chan struct{})
	go func() {
		wg.Wait()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("workers did not return within 5s of the stop signal")
	}
}

func TestPacketTUNStartsNoGoroutineForADeadline(t *testing.T) {
	device := NewPacketTUN()
	conn := device.Conn()
	before := runtime.NumGoroutine()

	if err := conn.SetReadDeadline(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetWriteDeadline(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := device.Close(); err != nil {
		t.Fatal(err)
	}
	if now := runtime.NumGoroutine(); now != before {
		t.Fatalf("goroutines: %d before the deadlines, %d after Close", before, now)
	}
}
