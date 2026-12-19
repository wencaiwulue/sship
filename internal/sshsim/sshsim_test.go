package sshsim

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

const testPassword = "sshsim-test-password"

// startTestServer runs Serve on a fresh loopback port and returns its address.
func startTestServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, testPassword) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Serve = %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after its context ended")
		}
	})
	return listener.Addr().String()
}

func dialTestServer(t *testing.T, password string) *gossh.Client {
	t.Helper()
	client, err := gossh.Dial("tcp", startTestServer(t), &gossh.ClientConfig{
		User:            "tester",
		Auth:            []gossh.AuthMethod{gossh.Password(password)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestServeRunsCommand(t *testing.T) {
	client := dialTestServer(t, testPassword)

	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	output, err := session.Output("echo ok")
	if err != nil {
		t.Fatalf("Output: %v", err)
	}
	if string(output) != "ok\n" {
		t.Fatalf("output = %q", output)
	}
}

func TestServeRunsCommandAfterEnvironmentRequests(t *testing.T) {
	client := dialTestServer(t, testPassword)

	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	// Setenv sends an env request before the exec request.
	if err := session.Setenv("SSHIM_TEST", "1"); err != nil {
		t.Fatalf("Setenv: %v", err)
	}
	output, err := session.Output("echo $SSHIM_TEST")
	if err != nil {
		t.Fatalf("Output: %v", err)
	}
	if string(output) != "1\n" {
		t.Fatalf("output = %q", output)
	}
}

func TestServeReturnsWhenItsListenerCloses(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, testPassword) }()

	_ = listener.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve returned nil after its listener was closed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after its listener was closed")
	}
	if now := runtime.NumGoroutine(); now > before {
		t.Fatalf("goroutines: %d before Serve, %d after it returned", before, now)
	}
}

func TestServeOpensDirectChannel(t *testing.T) {
	client := dialTestServer(t, testPassword)

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			// The echo ends with the connection; a failed copy ends it the same way.
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()

	channel, err := client.Dial("tcp", echo.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer channel.Close()
	if _, err := channel.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	// A direct-tcpip channel does not support deadlines, so the read is bounded
	// by a timer instead.
	reply := make([]byte, 4)
	read := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(channel, reply)
		read <- err
	}()
	select {
	case err := <-read:
		if err != nil {
			t.Fatalf("reading the echo: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reading the echo")
	}
	if string(reply) != "ping" {
		t.Fatalf("reply = %q", reply)
	}
}

func TestServeJoinsRequestDrainersWhenTheContextEnds(t *testing.T) {
	before := runtime.NumGoroutine()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, testPassword) }()

	client, err := gossh.Dial("tcp", listener.Addr().String(), &gossh.ClientConfig{
		User:            "tester",
		Auth:            []gossh.AuthMethod{gossh.Password(testPassword)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		cancel()
		t.Fatalf("Dial: %v", err)
	}
	session, err := client.NewSession()
	if err != nil {
		cancel()
		t.Fatalf("NewSession: %v", err)
	}
	if err := session.Start("sleep 30"); err != nil {
		cancel()
		t.Fatalf("Start: %v", err)
	}
	_, err = client.Dial("tcp", listener.Addr().String())
	if err != nil {
		cancel()
		t.Fatalf("Dial (channel): %v", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after its context ended")
	}
	// The client's own goroutines end when it is closed.
	_ = client.Close()
	for attempt := 0; attempt < 50 && runtime.NumGoroutine() > before; attempt++ {
		time.Sleep(20 * time.Millisecond)
	}
	if now := runtime.NumGoroutine(); now > before {
		t.Fatalf("goroutines: %d before Serve, %d after it returned", before, now)
	}
}

func TestServeReportsExitStatus(t *testing.T) {
	client := dialTestServer(t, testPassword)

	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	err = session.Run("exit 7")
	exitErr, ok := err.(*gossh.ExitError)
	if !ok {
		t.Fatalf("Run = %v (%T), want *gossh.ExitError", err, err)
	}
	if code := exitErr.ExitStatus(); code != 7 {
		t.Fatalf("exit status = %d, want 7", code)
	}
}

func TestServeRejectsWrongPassword(t *testing.T) {
	_, err := gossh.Dial("tcp", startTestServer(t), &gossh.ClientConfig{
		User:            "tester",
		Auth:            []gossh.AuthMethod{gossh.Password("wrong")},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err == nil {
		t.Fatal("Dial with a wrong password succeeded")
	}
}
