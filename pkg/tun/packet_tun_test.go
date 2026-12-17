package tun

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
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
