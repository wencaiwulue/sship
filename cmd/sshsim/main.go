// Command sshsim runs an SSH test server for tests and CI.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/wencaiwulue/sship/internal/sshsim"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:2222", "listen address, which must be on loopback (127.0.0.1:port or [::1]:port)")
	password := flag.String("password", "", "accepted password")
	flag.Parse()
	if *password == "" {
		fmt.Fprintln(os.Stderr, "sshsim: -password must not be empty")
		os.Exit(2)
	}
	if err := loopbackListenAddr(*listen); err != nil {
		fmt.Fprintln(os.Stderr, "sshsim:", err)
		os.Exit(2)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sshsim:", err)
		os.Exit(1)
	}
	fmt.Println("sshsim: listening on", listener.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := sshsim.Serve(ctx, listener, *password); err != nil {
		fmt.Fprintln(os.Stderr, "sshsim:", err)
		os.Exit(1)
	}
}

// loopbackListenAddr reports an error unless address listens on loopback. The
// server runs shell commands for anyone who has the password and forwards
// TCP connections to any address, so it must not be reachable from other
// machines. A name counts only when every address it resolves to is loopback.
func loopbackListenAddr(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("-listen must be a loopback address (127.0.0.1:port or [::1]:port), got %s: %w", address, err)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return fmt.Errorf("-listen must be a loopback address (127.0.0.1:port or [::1]:port), got %s", address)
		}
		return nil
	}
	addrs, err := net.LookupHost(host)
	if err != nil {
		return fmt.Errorf("-listen must be a loopback address (127.0.0.1:port or [::1]:port), got %s: %w", address, err)
	}
	for _, addr := range addrs {
		if !net.ParseIP(addr).IsLoopback() {
			return fmt.Errorf("-listen must be a loopback address (127.0.0.1:port or [::1]:port), got %s: %s resolves to %s", address, host, addr)
		}
	}
	return nil
}
