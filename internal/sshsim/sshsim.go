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

	s := &server{ctx: ctx, config: config, conns: map[net.Conn]struct{}{}}
	go func() {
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

	go gossh.DiscardRequests(requests)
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
				forwardTCP(s.ctx, channel, extra, channelRequests)
			}()
		default:
			newChannel.Reject(gossh.UnknownChannelType, "sshsim: unsupported channel type")
		}
	}
}

// runSession runs the command of the first exec request and reports its exit
// status. Every other request is refused.
func runSession(ctx context.Context, channel gossh.Channel, requests <-chan *gossh.Request) {
	defer channel.Close()
	request, ok := <-requests
	if !ok {
		return
	}
	if request.Type != "exec" {
		request.Reply(false, nil)
		gossh.DiscardRequests(requests)
		return
	}
	var payload struct{ Command string }
	if err := gossh.Unmarshal(request.Payload, &payload); err != nil {
		request.Reply(false, nil)
		return
	}
	request.Reply(true, nil)
	go gossh.DiscardRequests(requests)

	command := exec.CommandContext(ctx, "/bin/sh", "-c", payload.Command)
	command.Stdout = channel
	command.Stderr = channel.Stderr()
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
func forwardTCP(ctx context.Context, channel gossh.Channel, extra []byte, requests <-chan *gossh.Request) {
	defer channel.Close()
	go gossh.DiscardRequests(requests)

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
	target, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(payload.Addr, fmt.Sprint(payload.Port)))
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
