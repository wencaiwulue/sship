package tun

import (
	"net"
	"testing"
)

func TestTunConnLocalAddrUsesIPv6WhenIPv4Absent(t *testing.T) {
	want := net.ParseIP("efff:ffff:ffff:ffff:ffff:ffff:ffff:8888")
	conn := newTunConn(nil, 1500, &net.IPAddr{}, &net.IPAddr{IP: want})

	got, ok := conn.LocalAddr().(*net.IPAddr)
	if !ok {
		t.Fatalf("LocalAddr type = %T, want *net.IPAddr", conn.LocalAddr())
	}
	if !got.IP.Equal(want) {
		t.Fatalf("LocalAddr IP = %v, want IPv6 address %v", got.IP, want)
	}
}

func TestTunConnLocalAddrPrefersIPv4WhenPresent(t *testing.T) {
	want := net.ParseIP("223.253.0.1")
	conn := newTunConn(nil, 1500,
		&net.IPAddr{IP: want},
		&net.IPAddr{IP: net.ParseIP("efff:ffff:ffff:ffff:ffff:ffff:ffff:8888")},
	)

	got := conn.LocalAddr().(*net.IPAddr).IP
	if !got.Equal(want) {
		t.Fatalf("LocalAddr IP = %v, want IPv4 address %v", got, want)
	}
}
