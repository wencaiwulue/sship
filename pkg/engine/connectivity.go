package engine

import (
	"context"
	"net/netip"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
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

// shouldStartConnectivityCheck reports whether the event loop starts the
// probe: it needs someone to report to and a first resolver it can address.
// A resolver that is not an address would fail every probe, and every session
// would then reconnect once and warn until it ends.
func shouldStartConnectivityCheck(notify func(bool), dnsServers []string) bool {
	if notify == nil || len(dnsServers) == 0 {
		return false
	}
	_, err := netip.ParseAddr(dnsServers[0])
	return err == nil
}

// startConnectivityCheck starts the probe as a supervised worker of the
// engine's actor. It ends when the actor's context is cancelled and is joined
// by the actor before Done closes. A variable only so tests can replace it
// to observe the handoff; tests that swap it must not run in parallel.
var startConnectivityCheck = func(actor *lifecycle.Actor, session *yamux.Session, resolver string, notify func(bool)) {
	if !actor.Go("connectivity-check", func(ctx context.Context) {
		runConnectivityCheck(ctx, session, resolver, notify, probeDNS)
	}) {
		log.Debugf("connectivity check not started: engine is closing")
	}
}

// runConnectivityCheck probes until ctx is done and reports through notify:
// false once after connectivityFailures consecutive failures, true on the
// first success after that, and true once on the first successful probe of
// the run. That first report tells the owner that this session is healthy,
// so it ends an outage that a reconnect fixed even when nobody reported a
// recovery. It never touches the session.
//
// notify runs synchronously on the probe worker's goroutine, so a slow notify
// delays the next probe. It must return promptly, and it must not call the
// engine's Close synchronously: that would wait for this worker, which
// cannot finish while notify is running.
func runConnectivityCheck(ctx context.Context, session *yamux.Session, resolver string, notify func(bool), probe connectivityProbe) {
	healthy := true
	failures := 0
	reported := false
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
			if !healthy || !reported {
				healthy = true
				reported = true
				notify(true)
			}
		} else {
			failures++
			if healthy && failures >= connectivityFailures {
				healthy = false
				reported = true
				notify(false)
			}
		}
		timer.Reset(connectivityInterval)
	}
}

// probeDNS sends one DNS query for connectivityProbeName to the server's
// resolver through the tunnel, on the same path as the applications' own
// name resolution. It reports whether a successful answer came back before
// ctx ends. One query, no retry: the next probe is the retry. A stalled
// tunnel can hold the probe in session.Open until yamux's write timeout ends,
// which is beyond the probe timeout.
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
	// Open has no deadline of its own, so the probe timeout is checked here.
	if ctx.Err() != nil {
		return false
	}
	// The deadline covers the header write too: a stalled tunnel must not make
	// it wait longer than the probe timeout.
	if deadline, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(deadline)
	}
	id := stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(resolverAddr.AsSlice()),
		LocalPort:     53,
		RemoteAddress: tcpip.AddrFromSlice(probeSource.AsSlice()),
	}
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoUDP, id); err != nil {
		return false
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
