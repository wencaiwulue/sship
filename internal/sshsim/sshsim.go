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

	gossh "golang.org/x/crypto/ssh"
)

// Serve accepts connections on listener until ctx ends.
func Serve(ctx context.Context, listener net.Listener, password string) error {
	if password == "" {
		listener.Close()
		return errors.New("sshsim: password must not be empty")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		listener.Close()
		return fmt.Errorf("sshsim: generate host key: %w", err)
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		listener.Close()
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
		listener.Close()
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
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.handle(conn) }()
	}
	listener.Close()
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

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	wg    sync.WaitGroup
}

// closeAll closes every accepted connection, including ones still in the SSH
// handshake; handlers then return and the wait group is released.
func (s *server) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		conn.Close()
	}
}

func (s *server) track(conn net.Conn) func() {
	s.mu.Lock()
	s.conns[conn] = struct{}{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		conn.Close()
	}
}

func (s *server) handle(raw net.Conn) {
	untrack := s.track(raw)
	defer untrack()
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
			newChannel.Reject(gossh.UnknownChannelType, "sshsim: unsupported channel type")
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
// the command. Every other request before the exec is refused.
func runSession(ctx context.Context, channel gossh.Channel, requests <-chan *gossh.Request) {
	var env []string
	for request := range requests {
		if request.Type == "env" {
			var payload struct{ Name, Value string }
			if err := gossh.Unmarshal(request.Payload, &payload); err != nil {
				request.Reply(false, nil)
				continue
			}
			env = append(env, payload.Name+"="+payload.Value)
			request.Reply(true, nil)
			continue
		}
		if request.Type != "exec" {
			request.Reply(false, nil)
			continue
		}
		var payload struct{ Command string }
		if err := gossh.Unmarshal(request.Payload, &payload); err != nil {
			request.Reply(false, nil)
			continue
		}
		request.Reply(true, nil)
		runCommand(ctx, channel, payload.Command, env)
		break
	}
	// A session ends when the server closes the channel; a client such as the
	// one in x/crypto/ssh waits for that close even after the exit status.
	channel.Close()
	// Requests the client sends after the exec are drained here rather than in
	// a goroutine, so the client is not blocked on them; the loop ends when
	// the client's close arrives.
	for range requests {
	}
}

func runCommand(ctx context.Context, channel gossh.Channel, commandLine string, env []string) {
	command := exec.CommandContext(ctx, "/bin/sh", "-c", commandLine)
	command.Stdout = channel
	command.Stderr = channel.Stderr()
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
	channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{status}))
}

// forwardTCP connects a direct-tcpip channel, opened with the extra data of
// its channel open message, to its target on this machine and copies data in
// both directions until one side closes.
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
		io.Copy(channel, target)
		channel.CloseWrite()
	}()
	io.Copy(target, channel)
	target.Close()
	wg.Wait()
}
