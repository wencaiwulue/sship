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
	listen := flag.String("listen", "127.0.0.1:2222", "listen address")
	password := flag.String("password", "", "accepted password")
	flag.Parse()
	if *password == "" {
		fmt.Fprintln(os.Stderr, "sshsim: -password must not be empty")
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
