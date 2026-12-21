// Package sshsim is a small SSH server for tests and CI. It accepts a single
// password, runs shell commands and forwards TCP connections to local
// addresses. It has no host key policy and no user database, so it must only
// listen on loopback.
package sshsim

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sync"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// Serve accepts connections on listener until ctx ends. It closes listener
// before it returns.
func Serve(ctx context.Context, listener net.Listener, password string) error {
	// Serve closes the listener on every return path. The error of that close
	// is dropped: the path either already reports why Serve stopped, or the
	// listener was closed by the watcher, and nothing else can be done.
	closeListener := func() { _ = listener.Close() }
	if password == "" {
		closeListener()
		return errors.New("sshsim: password must not be empty")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		closeListener()
		return fmt.Errorf("sshsim: generate host key: %w", err)
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		closeListener()
		return fmt.Errorf("sshsim: host key signer: %w", err)
	}
	config := &gossh.ServerConfig{
		PasswordCallback: func(meta gossh.ConnMetadata, attempt []byte) (*gossh.Permissions, error) {
			if meta.User() != "" && subtle.ConstantTimeCompare(attempt, []byte(password)) == 1 {
				return nil, nil
			}
			return nil, fmt.Errorf("sshsim: password rejected for %q", meta.User())
		},
	}
	config.AddHostKey(signer)

	// The watcher is joined before Serve returns, so it must observe the child
	// context rather than the caller's.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &server{ctx: ctx, config: config, conns: map[net.Conn]struct{}{}}
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		<-ctx.Done()
		closeListener()
		s.closeAll()
	}()

	var acceptErr error
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			acceptErr = fmt.Errorf("sshsim: accept: %w", err)
			break
		}
		if !s.register(conn) {
			// The shutdown has started: nothing would close this connection.
			_ = conn.Close()
			continue
		}
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.handle(conn) }()
	}
	closeListener()
	s.closeAll()
	cancel()
	<-watcherDone
	s.wg.Wait()
	return acceptErr
}

// server owns the accepted connections and their goroutines.
type server struct {
	ctx    context.Context
	config *gossh.ServerConfig

	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	closing bool
	wg      sync.WaitGroup
}

// closeAll closes every accepted connection, including ones still in the SSH
// handshake, and refuses the ones Accept may still return; handlers then
// return and the wait group is released. It reports nothing: Serve reports why
// the server stopped, and a close that fails still ends the handler through
// the untrack of the connection.
func (s *server) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = true
	for conn := range s.conns {
		_ = conn.Close()
	}
}

// register adds a connection the accept loop has just returned. It shares
// the lock with closeAll, so a shutdown that runs between Accept and this call
// either closes the connection itself or makes this call refuse it; a
// connection can never be left open with nothing left to close it.
func (s *server) register(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.conns[conn] = struct{}{}
	return true
}

// untrack forgets a connection whose handler has returned, and frees the
// socket: the close of an SSH connection is not what ends its handler.
func (s *server) untrack(conn net.Conn) {
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
	_ = conn.Close()
}

// handle serves one registered connection. Its caller has registered the
// connection with register; this function removes it when it returns.
func (s *server) handle(raw net.Conn) {
	defer s.untrack(raw)
	_, channels, requests, err := gossh.NewServerConn(raw, s.config)
	if err != nil {
		return
	}

	s.discardRequests(requests)
	for newChannel := range channels {
		switch newChannel.ChannelType() {
		case "session":
			channel, channelRequests, err := newChannel.Accept()
			if err != nil {
				continue
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				runSession(s.ctx, channel, channelRequests)
			}()
		case "direct-tcpip":
			channel, channelRequests, err := newChannel.Accept()
			if err != nil {
				continue
			}
			extra := newChannel.ExtraData()
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.forwardTCP(channel, extra, channelRequests)
			}()
		default:
			// A client that no longer reads the rejection sees the channel fail instead.
			_ = newChannel.Reject(gossh.UnknownChannelType, "sshsim: unsupported channel type")
		}
	}
}

// discardRequests drains requests until the library closes them. It is
// registered with the wait group so Serve does not return before it ends.
func (s *server) discardRequests(requests <-chan *gossh.Request) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		gossh.DiscardRequests(requests)
	}()
}

// runSession runs the command of the first exec request and reports its exit
// status. Clients such as OpenSSH send env requests first; they are applied to
// the command. Every other request before the exec is refused. A reply that
// cannot be sent is dropped: the client has gone, and its channel then fails
// on its own.
func runSession(ctx context.Context, channel gossh.Channel, requests <-chan *gossh.Request) {
	var env []string
	for request := range requests {
		if request.Type == "env" {
			var payload struct{ Name, Value string }
			if err := gossh.Unmarshal(request.Payload, &payload); err != nil {
				_ = request.Reply(false, nil)
				continue
			}
			env = append(env, payload.Name+"="+payload.Value)
			_ = request.Reply(true, nil)
			continue
		}
		if request.Type != "exec" {
			_ = request.Reply(false, nil)
			continue
		}
		var payload struct{ Command string }
		if err := gossh.Unmarshal(request.Payload, &payload); err != nil {
			_ = request.Reply(false, nil)
			continue
		}
		_ = request.Reply(true, nil)
		runCommand(ctx, channel, payload.Command, env)
		break
	}
	// A session ends when the server closes the channel; a client such as the
	// one in x/crypto/ssh waits for that close even after the exit status. The
	// error of the close is dropped: the exit status was sent, and a client
	// that no longer reads it is gone.
	_ = channel.Close()
	// Requests the client sends after the exec are drained here rather than in
	// a goroutine, so the client is not blocked on them; the loop ends when
	// the client's close arrives.
	for range requests {
	}
}

func runCommand(ctx context.Context, channel gossh.Channel, commandLine string, env []string) {
	// Cancelling ends the shell, but not a program the shell started in the
	// background: that program keeps the command's output open, and the wait
	// for it would keep the session, and so Serve, from ending. WaitDelay
	// bounds that wait; afterwards the output is closed and the wait returns.
	const outputWaitLimit = 2 * time.Second
	command := exec.CommandContext(ctx, "/bin/sh", "-c", commandLine)
	command.Stdout = channel
	command.Stderr = channel.Stderr()
	command.WaitDelay = outputWaitLimit
	if len(env) > 0 {
		command.Env = append(os.Environ(), env...)
	}
	err := command.Run()
	status := uint32(0)
	if exit, ok := err.(*exec.ExitError); ok {
		status = uint32(exit.ExitCode())
	} else if err != nil {
		status = 255
	}
	// The exit status is the last message of the session; a client that no
	// longer reads it cannot be told.
	_, _ = channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{status}))
}

// forwardTCP connects a direct-tcpip channel, opened with the extra data of
// its channel open message, to its target on this machine and copies data in
// both directions until one side closes. A copy ends with an error whenever
// either side goes away, which is how a forward ends; the errors are dropped,
// since the channel is torn down either way and nothing is left to report to.
func (s *server) forwardTCP(channel gossh.Channel, extra []byte, requests <-chan *gossh.Request) {
	defer channel.Close()
	s.discardRequests(requests)

	// The payload carries the target and the originator address; both must be
	// parsed, since Unmarshal rejects trailing bytes.
	var payload struct {
		Addr       string
		Port       uint32
		OriginAddr string
		OriginPort uint32
	}
	if err := gossh.Unmarshal(extra, &payload); err != nil {
		return
	}
	target, err := (&net.Dialer{}).DialContext(s.ctx, "tcp", net.JoinHostPort(payload.Addr, fmt.Sprint(payload.Port)))
	if err != nil {
		return
	}
	defer target.Close()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(channel, target)
		_ = channel.CloseWrite()
	}()
	_, _ = io.Copy(target, channel)
	_ = target.Close()
	wg.Wait()
}
