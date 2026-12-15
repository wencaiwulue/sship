package mobile

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/wencaiwulue/sship/internal/sshsim"
	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/server"
)

const selfCheckPassword = "selfcheck-test-password"

// selfCheckEchoHost addresses the echo listener, which is bound to 127.0.0.1.
// The client stack drops every packet to 127.0.0.0/8 before it reaches the
// tunnel (gVisor's martian filter), so the self-check sends to 0.0.0.0 instead,
// which the server's dial sends to its own host.
const selfCheckEchoHost = "0.0.0.0"

// startSelfCheckFixture runs the SSH test server, an sship server and a UDP
// echo listener on loopback, and returns what RunSelfCheck needs to reach them.
func startSelfCheckFixture(t *testing.T) *SelfCheckInput {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	echo, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { echo.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, from, err := echo.ReadFrom(buffer)
			if err != nil {
				return
			}
			echo.WriteTo(buffer[:n], from)
		}
	}()

	sshListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go sshsim.Serve(ctx, sshListener, selfCheckPassword)

	port := reservePort(t)
	go server.Serve(ctx, &config.ServerConfig{
		ListenAddr:      fmt.Sprintf("127.0.0.1:%d", port),
		PeerAddressPool: "198.19.0.0/16",
	})
	waitForServer(t, port)

	_, echoPort, err := net.SplitHostPort(echo.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	return &SelfCheckInput{
		Addr:        sshListener.Addr().String(),
		User:        "tester",
		Password:    selfCheckPassword,
		Port:        port,
		EchoAddress: net.JoinHostPort(selfCheckEchoHost, echoPort),
		Packets:     200,
		Payload:     256,
	}
}

// reservePort returns a loopback port number that was free a moment ago.
func reservePort(t *testing.T) int32 {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	return int32(port)
}

func waitForServer(t *testing.T, port int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the sship server did not start listening")
}

func TestRunSelfCheckPassesTrafficThroughTunnel(t *testing.T) {
	in := startSelfCheckFixture(t)

	result := RunSelfCheck(in)

	if result.Error != "" {
		t.Fatalf("step %s: %s", result.Step, result.Error)
	}
	if result.Step != "done" {
		t.Fatalf("step = %q, want done", result.Step)
	}
	if result.Sent != int64(in.Packets) || result.Received != int64(in.Packets) {
		t.Fatalf("sent %d, received %d, want %d", result.Sent, result.Received, in.Packets)
	}
	if want := int64(in.Packets) * int64(in.Payload); result.Bytes != want {
		t.Fatalf("bytes = %d, want %d", result.Bytes, want)
	}
	if result.Throughput <= 0 || result.GoSysBytes == 0 || result.GoHeapBytes == 0 || result.Goroutines <= 0 {
		t.Fatalf("missing measurements: %+v", result)
	}
}

func TestRunSelfCheckReportsWrongPassword(t *testing.T) {
	in := startSelfCheckFixture(t)
	in.Password = "wrong"

	result := RunSelfCheck(in)

	if result.Step != "prepare" || result.Error == "" {
		t.Fatalf("result = %+v, want a prepare error", result)
	}
	if result.Received != 0 {
		t.Fatalf("received %d after a failed login", result.Received)
	}
}

func TestRunSelfCheckReportsUnreachableServer(t *testing.T) {
	in := startSelfCheckFixture(t)
	in.Addr = fmt.Sprintf("127.0.0.1:%d", reservePort(t))

	result := RunSelfCheck(in)

	if result.Step != "prepare" || result.Error == "" {
		t.Fatalf("result = %+v, want a prepare error", result)
	}
	if result.Sent != 0 {
		t.Fatalf("sent %d packets to an unreachable server", result.Sent)
	}
}

func TestRunSelfCheckReportsUnreachableEcho(t *testing.T) {
	in := startSelfCheckFixture(t)
	in.EchoAddress = fmt.Sprintf("%s:%d", selfCheckEchoHost, reservePort(t))
	oldTimeout := selfCheckReplyTimeout
	selfCheckReplyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { selfCheckReplyTimeout = oldTimeout })

	result := RunSelfCheck(in)

	if result.Step != "traffic" || result.Error == "" {
		t.Fatalf("result = %+v, want a traffic error", result)
	}
	if result.Sent != 1 || result.Received != 0 {
		t.Fatalf("sent %d, received %d, want 1 and 0", result.Sent, result.Received)
	}
}

func TestRunSelfCheckRejectsBadInput(t *testing.T) {
	for name, in := range map[string]*SelfCheckInput{
		"nil":        nil,
		"no packets": {Addr: "127.0.0.1:1", Password: "x", Packets: 0, Payload: 8},
		"bad echo":   {Addr: "127.0.0.1:1", Password: "x", EchoAddress: "localhost", Packets: 1, Payload: 8},
	} {
		result := RunSelfCheck(in)
		if result.Step != "start" || result.Error == "" {
			t.Errorf("%s: result = %+v, want a start error", name, result)
		}
	}
}

// TestSelfCheckPacketsPassGvisorValidation checks the built packets with
// gVisor's own validators. The stack drops a datagram with a wrong UDP
// checksum without logging anything, which only shows up as a silent timeout.
func TestSelfCheckPacketsPassGvisorValidation(t *testing.T) {
	// An odd payload covers the padding rule of the checksum.
	packets, err := selfCheckPackets(&SelfCheckInput{EchoAddress: "127.0.0.1:53", Packets: 3, Payload: 257})
	if err != nil {
		t.Fatal(err)
	}
	for i, packet := range packets {
		ipHeader := header.IPv4(packet)
		if !ipHeader.IsChecksumValid() {
			t.Errorf("packet %d: IPv4 checksum is invalid", i)
		}
		udpHeader := header.UDP(packet[header.IPv4MinimumSize:])
		payload := packet[header.IPv4MinimumSize+header.UDPMinimumSize:]
		lengthValid, checksumValid := header.UDPValid(
			udpHeader,
			func() uint16 { return checksum.Checksum(payload, 0) },
			uint16(len(payload)),
			header.IPv4ProtocolNumber,
			ipHeader.SourceAddress(),
			ipHeader.DestinationAddress(),
			false,
		)
		if !lengthValid || !checksumValid {
			t.Errorf("packet %d: UDP length valid = %t, checksum valid = %t, want both true", i, lengthValid, checksumValid)
		}
	}
}

// TestRunSelfCheckLeavesNoGoroutineBehind runs the self-check down its
// success and error paths and checks that each returns the process to the
// goroutines it started with.
func TestRunSelfCheckLeavesNoGoroutineBehind(t *testing.T) {
	in := startSelfCheckFixture(t)
	unreachableEcho := net.JoinHostPort(selfCheckEchoHost, fmt.Sprint(reservePort(t)))
	for name, run := range map[string]func(*SelfCheckInput) *SelfCheckResult{
		"prepare error": func(in *SelfCheckInput) *SelfCheckResult {
			saved := in.Password
			in.Password = "wrong"
			defer func() { in.Password = saved }()
			return RunSelfCheck(in)
		},
		"traffic error": func(in *SelfCheckInput) *SelfCheckResult {
			saved := in.EchoAddress
			in.EchoAddress = unreachableEcho
			oldTimeout := selfCheckReplyTimeout
			selfCheckReplyTimeout = 300 * time.Millisecond
			defer func() {
				in.EchoAddress = saved
				selfCheckReplyTimeout = oldTimeout
			}()
			return RunSelfCheck(in)
		},
		"success": RunSelfCheck,
	} {
		before := goroutinesOutsideSshsim()
		result := run(in)
		if (result.Error == "") != (name == "success") {
			t.Fatalf("%s: result = %+v", name, result)
		}
		// The server side of the fixture ends its session after the client
		// has gone, so its goroutines may still be leaving here.
		deadline := time.Now().Add(5 * time.Second)
		for after := goroutinesOutsideSshsim(); len(after) > len(before); after = goroutinesOutsideSshsim() {
			if time.Now().After(deadline) {
				var left []string
				for stack := range after {
					if !before[stack] {
						left = append(left, stack)
					}
				}
				t.Errorf("%s: %d goroutines before the self-check, %d after it returned:\n%s", name, len(before), len(after), strings.Join(left, "\n"))
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// goroutinesOutsideSshsim counts the goroutines of the process other than the
// SSH test server's. The engine asks the SSH server to dial two public IPv6
// addresses to probe the remote host's connectivity, and the test server runs
// that dial without a timeout until the fixture is cancelled, so its
// goroutines outlive every self-check whatever the self-check does.
func goroutinesOutsideSshsim() map[string]bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	own := map[string]bool{}
	for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
		if !strings.Contains(stack, "internal/sshsim.") {
			own[stack] = true
		}
	}
	return own
}
