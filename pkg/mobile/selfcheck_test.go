package mobile

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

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
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, from, err := echo.ReadFrom(buffer)
			if err != nil {
				return
			}
			// A reply that cannot be sent shows up as the test's own timeout.
			_, _ = echo.WriteTo(buffer[:n], from)
		}
	}()

	sshListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Both servers run until the fixture is cancelled; their error is the
	// reason of that cancellation, and each test checks them through the
	// self-check's result instead.
	go func() { _ = sshsim.Serve(ctx, sshListener, selfCheckPassword) }()

	port := reservePort(t)
	go func() {
		_ = server.Serve(ctx, &config.ServerConfig{
			ListenAddr:      fmt.Sprintf("127.0.0.1:%d", port),
			PeerAddressPool: "198.19.0.0/16",
		})
	}()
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
	_ = listener.Close()
	return int32(port)
}

// reserveUDPPort returns a loopback UDP port number that was free a moment ago.
func reserveUDPPort(t *testing.T) int32 {
	t.Helper()
	listener, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.LocalAddr().(*net.UDPAddr).Port
	_ = listener.Close()
	return int32(port)
}

func waitForServer(t *testing.T, port int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			_ = conn.Close()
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
	in.EchoAddress = fmt.Sprintf("%s:%d", selfCheckEchoHost, reserveUDPPort(t))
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

// udpPacket builds an IPv4/UDP packet with the given ports and payload.
func udpPacket(source, destination uint16, payload []byte) []byte {
	packet := make([]byte, selfCheckHeaderLength+len(payload))
	copy(packet[selfCheckHeaderLength:], payload)
	header.IPv4(packet).Encode(&header.IPv4Fields{
		TTL: 64, Protocol: uint8(udp.ProtocolNumber), TotalLength: uint16(len(packet)),
		SrcAddr: tcpip.AddrFromSlice(net.ParseIP(selfCheckTunnelAddress).To4()), DstAddr: tcpip.AddrFrom4([4]byte{10, 0, 0, 1}),
	})
	header.UDP(packet[header.IPv4MinimumSize:]).Encode(&header.UDPFields{
		SrcPort: source, DstPort: destination, Length: uint16(header.UDPMinimumSize + len(payload)),
	})
	return packet
}

// TestSelfCheckReplyPayloadChecksPorts checks that only a UDP packet from the
// echo port to the self-check's source port counts as a reply.
func TestSelfCheckReplyPayloadChecksPorts(t *testing.T) {
	const echoPort = 53
	payload := []byte{1, 2, 3}
	for name, ports := range map[string]struct{ source, destination uint16 }{
		"echo reply":               {echoPort, selfCheckSourcePort},
		"another source port":      {echoPort + 1, selfCheckSourcePort},
		"another destination port": {echoPort, selfCheckSourcePort + 1},
	} {
		got, err := selfCheckReplyPayload(udpPacket(ports.source, ports.destination, payload), echoPort)
		if ports.source == echoPort && ports.destination == selfCheckSourcePort {
			if err != nil || !bytes.Equal(got, payload) {
				t.Errorf("%s: payload %v, error %v, want the payload and no error", name, got, err)
			}
		} else if err == nil {
			t.Errorf("%s: packet accepted as a reply, want it rejected", name)
		}
	}
}

// TestRunSelfCheckLeavesNoGoroutineBehind runs the self-check down its
// success and error paths and checks that each returns the process to the
// goroutines it started with. The goroutines of the fixture come and go
// between the two snapshots, so the totals say nothing: a leak of as many
// goroutines as the fixture loses would pass. The stacks are compared instead:
// every goroutine of this module that exists after a run must have existed
// before it.
func TestRunSelfCheckLeavesNoGoroutineBehind(t *testing.T) {
	in := startSelfCheckFixture(t)
	unreachableEcho := fmt.Sprintf("%s:%d", selfCheckEchoHost, reserveUDPPort(t))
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
		before := selfCheckGoroutines()
		result := run(in)
		if (result.Error == "") != (name == "success") {
			t.Fatalf("%s: result = %+v", name, result)
		}
		// The server side of the fixture ends its session after the client
		// has gone, so its goroutines may still be leaving here.
		deadline := time.Now().Add(5 * time.Second)
		for left := leakedGoroutines(before); len(left) > 0; left = leakedGoroutines(before) {
			if time.Now().After(deadline) {
				t.Errorf("%s: goroutines of this module that the self-check left behind:\n%s", name, strings.Join(left, "\n"))
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestSelfCheckSessionLimitScalesWithPackets(t *testing.T) {
	oldMargin, oldTimeout := selfCheckSessionMargin, selfCheckReplyTimeout
	selfCheckSessionMargin = 30 * time.Second
	selfCheckReplyTimeout = 10 * time.Second
	t.Cleanup(func() { selfCheckSessionMargin, selfCheckReplyTimeout = oldMargin, oldTimeout })

	if got, want := selfCheckSessionLimit(1), 40*time.Second; got != want {
		t.Fatalf("limit for 1 packet = %s, want %s", got, want)
	}
	if got, want := selfCheckSessionLimit(2000), 20030*time.Second; got != want {
		t.Fatalf("limit for 2000 packets = %s, want %s", got, want)
	}
}

// TestRunSelfCheckReportsItsTimeLimit checks that a run the time limit ends
// says so. An SSH server that accepts the connection and never speaks keeps
// Prepare waiting: the limit (3 s margin + 1 packet x 5 s) ends the run, where
// an unreachable echo alone would end it with the reply timeout of the first
// packet, which is always shorter than the limit.
func TestRunSelfCheckReportsItsTimeLimit(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		var conns []net.Conn
		for {
			conn, err := silent.Accept()
			if err != nil {
				// The listener is closed, so the held connections are released here.
				for _, c := range conns {
					_ = c.Close()
				}
				return
			}
			conns = append(conns, conn)
		}
	}()

	oldMargin, oldTimeout := selfCheckSessionMargin, selfCheckReplyTimeout
	selfCheckSessionMargin = 3 * time.Second
	selfCheckReplyTimeout = 5 * time.Second
	t.Cleanup(func() { selfCheckSessionMargin, selfCheckReplyTimeout = oldMargin, oldTimeout })

	result := RunSelfCheck(&SelfCheckInput{
		Addr:        silent.Addr().String(),
		User:        "tester",
		Password:    selfCheckPassword,
		Port:        reservePort(t),
		EchoAddress: fmt.Sprintf("%s:%d", selfCheckEchoHost, reserveUDPPort(t)),
		Packets:     1,
		Payload:     8,
	})

	if !strings.HasPrefix(result.Error, "the self-check's time limit of 8s ended") {
		t.Fatalf("error = %q, want the time limit of 8s to be reported", result.Error)
	}
}

// selfCheckPackages are the module paths whose goroutines the self-check owns.
var selfCheckPackages = []string{"sship/pkg/engine", "sship/pkg/mobile", "sship/pkg/tun", "sship/pkg/netstack"}

// selfCheckGoroutines returns the stacks of the goroutines that run code of
// this module, without the first line of each stack: the goroutine id in its
// header differs between runs, so the frames alone identify a goroutine. The
// engine asks the SSH test server to dial two public IPv6 addresses to probe
// the remote host's connectivity, and the test server runs that dial without a
// timeout until the fixture is cancelled, so those goroutines outlive every
// self-check whatever the self-check does; they run no code of this module
// and are not in the snapshot.
func selfCheckGoroutines() map[string]bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	own := map[string]bool{}
	for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
		lines := strings.Split(strings.TrimPrefix(stack, "\n"), "\n")
		if len(lines) < 2 || !runsSelfCheckCode(lines[1:]) {
			continue
		}
		own[strings.Join(lines[1:], "\n")] = true
	}
	return own
}

// runsSelfCheckCode reports whether the frames of a stack, given as its lines
// below the header, hold a function of this module outside the test file. A
// frame is a function line followed by its file line; the module is matched
// on the function name because the checkout directory may carry any name.
func runsSelfCheckCode(frames []string) bool {
	for i := 0; i+1 < len(frames); i += 2 {
		file := frames[i+1]
		if !strings.HasPrefix(file, "\t") || strings.Contains(file, "selfcheck_test.go") {
			continue
		}
		for _, pkg := range selfCheckPackages {
			if strings.Contains(frames[i], pkg+".") || strings.Contains(file, pkg+"/") {
				return true
			}
		}
	}
	return false
}

// leakedGoroutines returns the stacks of the module's goroutines that were
// not present in the snapshot taken before a self-check.
func leakedGoroutines(before map[string]bool) []string {
	var left []string
	for stack := range selfCheckGoroutines() {
		if !before[stack] {
			left = append(left, stack)
		}
	}
	return left
}
