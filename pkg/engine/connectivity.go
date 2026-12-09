package engine

import (
	"context"
	"net/netip"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/pkg/netstack"
)

// Connectivity check timings. Variables so tests and the e2e build can
// shorten them.
var (
	// connectivityInitialDelay keeps the first probe away from session start-up.
	connectivityInitialDelay = 30 * time.Second
	// connectivityInterval is the wait between two probes.
	connectivityInterval = 60 * time.Second
	// connectivityTimeout bounds one probe's wait for the DNS answer.
	connectivityTimeout = 5 * time.Second
	// connectivityFailures is how many consecutive failed probes make the
	// tunnel count as not working.
	connectivityFailures = 3
)

// connectivityProbeName is the one name the check resolves. It is reserved
// for documentation and always exists; the check only asks the server's
// resolver for it and contacts nothing else.
const connectivityProbeName = "example.com."

// probeSource is the client address the probe writes into the stream header.
// The server uses only the target address for ordinary egress.
var probeSource = netip.MustParseAddr("223.253.0.1")

// connectivityProbe is the test seam for one probe.
type connectivityProbe func(ctx context.Context, session *yamux.Session, resolver string) bool

// runConnectivityCheck probes until ctx is done and reports state changes
// through notify: false once after connectivityFailures consecutive failures,
// true once when a later probe succeeds. It never touches the session.
func runConnectivityCheck(ctx context.Context, session *yamux.Session, resolver string, notify func(bool), probe connectivityProbe) {
	healthy := true
	failures := 0
	timer := time.NewTimer(connectivityInitialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		probeCtx, cancel := context.WithTimeout(ctx, connectivityTimeout)
		ok := probe(probeCtx, session, resolver)
		cancel()
		if ok {
			failures = 0
			if !healthy {
				healthy = true
				notify(true)
			}
		} else {
			failures++
			if healthy && failures >= connectivityFailures {
				healthy = false
				notify(false)
			}
		}
		timer.Reset(connectivityInterval)
	}
}

// probeDNS sends one DNS query for connectivityProbeName to the server's
// resolver through the tunnel, on the same path as the applications' own
// name resolution. It reports whether a successful answer came back before
// ctx ends. One query, no retry: the next probe is the retry.
func probeDNS(ctx context.Context, session *yamux.Session, resolver string) bool {
	resolverAddr, err := netip.ParseAddr(resolver)
	if err != nil || session == nil {
		return false
	}
	query := new(dns.Msg)
	query.SetQuestion(connectivityProbeName, dns.TypeA)
	query.Id = dns.Id()
	payload, err := query.Pack()
	if err != nil {
		return false
	}
	stream, err := session.Open()
	if err != nil {
		return false
	}
	defer stream.Close()
	id := stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(resolverAddr.AsSlice()),
		LocalPort:     53,
		RemoteAddress: tcpip.AddrFromSlice(probeSource.AsSlice()),
	}
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoUDP, id); err != nil {
		return false
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(deadline)
	}
	if err := netstack.WriteDatagram(stream, payload); err != nil {
		return false
	}
	answer, err := netstack.ReadDatagram(stream)
	if err != nil {
		return false
	}
	var reply dns.Msg
	if err := reply.Unpack(answer); err != nil {
		return false
	}
	return reply.Response && reply.Id == query.Id && reply.Rcode == dns.RcodeSuccess
}
