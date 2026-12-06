package netstack

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

// Protocol byte written as the first byte of every tunnel stream.
const (
	ProtoTCP byte = 0x01
	ProtoUDP byte = 0x02
)

// MaxDatagram is the largest UDP datagram carried on a tunnel stream.
const MaxDatagram = 65535

// Target returns the "ip:port" this flow is trying to reach.
func Target(id stack.TransportEndpointID) string {
	return net.JoinHostPort(id.LocalAddress.String(), strconv.Itoa(int(id.LocalPort)))
}

// WriteProxyInfo writes the per-stream header:
//
//	[proto:1][localPort:2 BE][remotePort:2 BE][len(localAddr):1][localAddr][len(remoteAddr):1][remoteAddr]
func WriteProxyInfo(w io.Writer, proto byte, id stack.TransportEndpointID) error {
	if proto != ProtoTCP && proto != ProtoUDP {
		return fmt.Errorf("unknown protocol byte %#x", proto)
	}
	var hdr [7]byte
	hdr[0] = proto
	binary.BigEndian.PutUint16(hdr[1:3], id.LocalPort)
	binary.BigEndian.PutUint16(hdr[3:5], id.RemotePort)
	hdr[5] = byte(id.LocalAddress.Len())
	hdr[6] = byte(id.RemoteAddress.Len())
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := w.Write(id.LocalAddress.AsSlice()); err != nil {
		return err
	}
	_, err := w.Write(id.RemoteAddress.AsSlice())
	return err
}

// ReadProxyInfo parses the header written by WriteProxyInfo.
func ReadProxyInfo(r io.Reader) (proto byte, id stack.TransportEndpointID, err error) {
	var first [1]byte
	if _, err = io.ReadFull(r, first[:]); err != nil {
		return 0, stack.TransportEndpointID{}, fmt.Errorf("read header: %w", err)
	}
	proto = first[0]
	if proto != ProtoTCP && proto != ProtoUDP {
		return 0, stack.TransportEndpointID{}, fmt.Errorf("unknown protocol byte %#x", proto)
	}
	id, err = ReadProxyInfoBody(r, proto)
	if err != nil {
		return 0, stack.TransportEndpointID{}, err
	}
	return proto, id, nil
}

// ReadProxyInfoBody reads the six bytes and addresses that follow an
// already-consumed protocol byte.
func ReadProxyInfoBody(r io.Reader, proto byte) (stack.TransportEndpointID, error) {
	var hdr [6]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return stack.TransportEndpointID{}, fmt.Errorf("read header: %w", err)
	}
	if hdr[4] != 4 && hdr[4] != 16 {
		return stack.TransportEndpointID{}, fmt.Errorf("invalid local address length %d", hdr[4])
	}
	if hdr[5] != 4 && hdr[5] != 16 {
		return stack.TransportEndpointID{}, fmt.Errorf("invalid remote address length %d", hdr[5])
	}
	var id stack.TransportEndpointID
	id.LocalPort = binary.BigEndian.Uint16(hdr[0:2])
	id.RemotePort = binary.BigEndian.Uint16(hdr[2:4])
	local := make([]byte, hdr[4])
	if _, err := io.ReadFull(r, local); err != nil {
		return stack.TransportEndpointID{}, fmt.Errorf("read local addr: %w", err)
	}
	remote := make([]byte, hdr[5])
	if _, err := io.ReadFull(r, remote); err != nil {
		return stack.TransportEndpointID{}, fmt.Errorf("read remote addr: %w", err)
	}
	id.LocalAddress = tcpip.AddrFromSlice(local)
	id.RemoteAddress = tcpip.AddrFromSlice(remote)
	return id, nil
}
