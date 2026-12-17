package mobile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/tun"
)

// SelfCheckInput names the SSH server, the sship server port and the UDP echo
// address the self-check sends to, and how much data to send.
type SelfCheckInput struct {
	Addr        string
	User        string
	Password    string
	Port        int32
	EchoAddress string
	Packets     int32
	Payload     int32
}

// SelfCheckResult reports what a self-check did. Step is the last step it
// reached and Error is empty when every packet came back.
type SelfCheckResult struct {
	Step       string
	Error      string
	Sent       int64
	Received   int64
	Bytes      int64
	ElapsedMs  int64
	Throughput float64
	// GoSysBytes and GoHeapBytes are int64, not uint64, because gomobile's
	// Objective-C binder does not bind uint64 fields.
	GoSysBytes  int64
	GoHeapBytes int64
	Goroutines  int32
}

const (
	// selfCheckTunnelAddress is the tunnel address of every sship client.
	selfCheckTunnelAddress = "223.253.0.1"
	selfCheckSourcePort    = 40000
	// selfCheckMTU leaves room for the largest packet the self-check sends.
	selfCheckMTU = 1500
	// selfCheckHeaderLength is the size of the IPv4 and UDP headers of every
	// packet the self-check sends.
	selfCheckHeaderLength = header.IPv4MinimumSize + header.UDPMinimumSize
)

// selfCheckReplyTimeout bounds the wait for one echoed packet.
var selfCheckReplyTimeout = 10 * time.Second

// selfCheckSessionMargin is the time allowed for connecting and for the
// final shutdown, on top of one reply timeout per packet.
var selfCheckSessionMargin = 30 * time.Second

// selfCheckSessionLimit returns how long one self-check may take in total:
// the margin plus the per-packet wait for every packet.
func selfCheckSessionLimit(packets int32) time.Duration {
	return selfCheckSessionMargin + time.Duration(packets)*selfCheckReplyTimeout
}

// RunSelfCheck starts the engine with an in-memory TUN device, sends UDP
// packets to the echo server through the tunnel and checks that each one comes
// back unchanged. It always stops the engine before it returns.
func RunSelfCheck(in *SelfCheckInput) *SelfCheckResult {
	result := &SelfCheckResult{Step: "start"}
	if in == nil {
		result.Error = "no input"
		return result
	}
	packets, err := selfCheckPackets(in)
	if err != nil {
		result.Error = err.Error()
		return result
	}

	echoPort, err := selfCheckEchoPort(in.EchoAddress)
	if err != nil {
		result.Error = err.Error()
		return result
	}

	device := tun.NewPacketTUN()
	defer device.Close()
	eng := engine.New()

	limit := selfCheckSessionLimit(in.Packets)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	// reportLimit names the time limit when it ended the run: the engine then
	// closes the session, and the error of a packet still in flight does not
	// say why.
	reportLimit := func(message string) string {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return message
		}
		if message == "" {
			return fmt.Sprintf("the self-check's time limit of %s ended", limit)
		}
		return fmt.Sprintf("the self-check's time limit of %s ended: %s", limit, message)
	}

	result.Step = "prepare"
	_, err = eng.Prepare(ctx, engine.Config{
		SSH: ssh.SshConfig{
			Addr:                     in.Addr,
			User:                     in.User,
			Password:                 in.Password,
			InsecureSkipHostKeyCheck: true,
		},
		Port:          int(in.Port),
		MTU:           selfCheckMTU,
		ClientVersion: "selfcheck",
	}, nil)
	if err != nil {
		result.Error = reportLimit(err.Error())
		return result
	}

	result.Step = "start-engine"
	if err := eng.Start(engine.Runtime{TUN: device.Conn()}); err != nil {
		result.Error = reportLimit(err.Error())
		return result
	}

	// The engine owns the device conn from Start on. Closing the device when
	// the engine stops frees the self-check if the engine dies mid-run. The
	// error of that close is dropped: it only wakes a blocked Inject or Next,
	// and the result reports the engine's own error instead.
	engineStopped := make(chan struct{})
	go func() {
		defer close(engineStopped)
		<-eng.Done()
		_ = device.Close()
	}()

	result.Step = "traffic"
	started := time.Now()
	for _, packet := range packets {
		if err := device.Inject(packet); err != nil {
			result.Error = fmt.Sprintf("sending packet %d: %v", result.Sent+1, err)
			break
		}
		result.Sent++
		reply, err := device.Next(selfCheckReplyTimeout)
		if err != nil {
			result.Error = fmt.Sprintf("waiting for reply %d: %v", result.Sent, err)
			break
		}
		replyPayload, err := selfCheckReplyPayload(reply, echoPort)
		if err != nil {
			result.Error = fmt.Sprintf("reply %d: %v", result.Sent, err)
			break
		}
		if !bytes.Equal(replyPayload, packet[selfCheckHeaderLength:]) {
			result.Error = fmt.Sprintf("reply %d differs from the packet sent (%d payload bytes, want %d)", result.Sent, len(replyPayload), in.Payload)
			break
		}
		result.Received++
		result.Bytes += int64(in.Payload)
	}
	result.Error = reportLimit(result.Error)
	elapsed := time.Since(started)
	result.ElapsedMs = elapsed.Milliseconds()
	if seconds := elapsed.Seconds(); seconds > 0 {
		result.Throughput = float64(result.Bytes*8) / seconds / 1e6
	}

	// Close reports the cancellation it used to stop the engine; that is the
	// normal result and not an error of the self-check.
	if err := eng.Close(); err != nil && !errors.Is(err, context.Canceled) {
		if result.Error == "" {
			result.Error = "stopping the engine: " + err.Error()
		} else {
			result.Error += "; stopping the engine: " + err.Error()
		}
	}
	<-engineStopped

	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	result.GoSysBytes = int64(memory.Sys)
	result.GoHeapBytes = int64(memory.HeapAlloc)
	result.Goroutines = int32(runtime.NumGoroutine())
	if result.Error == "" {
		result.Step = "done"
	}
	return result
}

// selfCheckReplyPayload returns the UDP payload of a packet the tunnel sent
// back from the echo server. An echo reply keeps the payload but not the IP
// header, which the tunnel builds itself, so the ports show who sent the
// packet and only the payload can be compared with what was sent.
func selfCheckReplyPayload(packet []byte, echoPort uint16) ([]byte, error) {
	if len(packet) < header.IPv4MinimumSize+header.UDPMinimumSize {
		return nil, fmt.Errorf("short packet of %d bytes", len(packet))
	}
	ipHeader := header.IPv4(packet)
	if ipHeader.TransportProtocol() != udp.ProtocolNumber {
		return nil, fmt.Errorf("not a UDP packet (protocol %d)", ipHeader.TransportProtocol())
	}
	offset := int(ipHeader.HeaderLength()) + header.UDPMinimumSize
	if offset > len(packet) {
		return nil, fmt.Errorf("UDP header of %d bytes exceeds a packet of %d bytes", offset, len(packet))
	}
	udpHeader := header.UDP(packet[ipHeader.HeaderLength():offset])
	if udpHeader.SourcePort() != echoPort || udpHeader.DestinationPort() != selfCheckSourcePort {
		return nil, fmt.Errorf("UDP %d to %d is not the echo server replying, want %d to %d", udpHeader.SourcePort(), udpHeader.DestinationPort(), echoPort, selfCheckSourcePort)
	}
	return packet[offset:], nil
}

// selfCheckEchoPort returns the UDP port of the echo address.
func selfCheckEchoPort(address string) (uint16, error) {
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		return 0, fmt.Errorf("echo address %q: %w", address, err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("echo port %q: %w", portText, err)
	}
	return uint16(port), nil
}

// selfCheckPackets builds the IPv4/UDP packets the self-check sends. Packet i
// carries Payload bytes that all equal byte(i%251) + 1, so a reply can be
// compared with what was sent.
func selfCheckPackets(in *SelfCheckInput) ([][]byte, error) {
	if in.Packets <= 0 || in.Payload <= 0 {
		return nil, errors.New("packets and payload must be positive")
	}
	if in.Packets > 200000 || in.Payload > 1400 {
		return nil, errors.New("at most 200000 packets and a payload of at most 1400 bytes")
	}
	echoIP, _, err := net.SplitHostPort(in.EchoAddress)
	if err != nil {
		return nil, fmt.Errorf("echo address %q: %w", in.EchoAddress, err)
	}
	echoPort, err := selfCheckEchoPort(in.EchoAddress)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(echoIP).To4()
	if ip == nil {
		return nil, fmt.Errorf("echo address %q is not IPv4", in.EchoAddress)
	}

	headerLength := selfCheckHeaderLength
	source := tcpip.AddrFromSlice(net.ParseIP(selfCheckTunnelAddress).To4())
	destination := tcpip.AddrFromSlice(ip)
	packets := make([][]byte, in.Packets)
	for i := range packets {
		buffer := make([]byte, headerLength+int(in.Payload))
		for j := headerLength; j < len(buffer); j++ {
			buffer[j] = byte(i%251) + 1
		}
		ipHeader := header.IPv4(buffer)
		ipHeader.Encode(&header.IPv4Fields{
			TTL: 64, Protocol: uint8(udp.ProtocolNumber), TotalLength: uint16(len(buffer)), SrcAddr: source, DstAddr: destination,
		})
		ipHeader.SetChecksum(^ipHeader.CalculateChecksum())
		udpHeader := header.UDP(buffer[header.IPv4MinimumSize:])
		udpHeader.Encode(&header.UDPFields{SrcPort: selfCheckSourcePort, DstPort: uint16(echoPort), Length: uint16(header.UDPMinimumSize) + uint16(in.Payload)})
		// CalculateChecksum covers the UDP header only, so the payload's
		// checksum is combined with the pseudo-header's first.
		pseudoHeader := header.PseudoHeaderChecksum(udp.ProtocolNumber, source, destination, uint16(header.UDPMinimumSize)+uint16(in.Payload))
		payloadChecksum := checksum.Checksum(buffer[headerLength:], 0)
		udpHeader.SetChecksum(^udpHeader.CalculateChecksum(checksum.Combine(pseudoHeader, payloadChecksum)))
		packets[i] = buffer
	}
	return packets, nil
}
