package engine

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	"go.uber.org/goleak"
	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
)

// probeServer is the server side of a tunnel: it reads the probe's stream
// header and query, and answers with the message respond returns. A nil
// respond never answers, like a resolver that is down.
type probeServer struct {
	session *yamux.Session
	targets chan string
	queries chan string
}

func newProbeServer(t *testing.T, respond func(*dns.Msg) *dns.Msg) *probeServer {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	cfg.StreamCloseTimeout = 0
	serverSession, err := yamux.Server(serverConn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	clientSession, err := yamux.Client(clientConn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	fixture := &probeServer{
		session: clientSession,
		targets: make(chan string, 4),
		queries: make(chan string, 4),
	}
	go func() {
		for {
			stream, err := serverSession.Accept()
			if err != nil {
				return
			}
			go func() {
				defer stream.Close()
				proto, id, err := netstack.ReadProxyInfo(stream)
				if err != nil || proto != netstack.ProtoUDP {
					return
				}
				payload, err := netstack.ReadDatagram(stream)
				if err != nil {
					return
				}
				var request dns.Msg
				if request.Unpack(payload) != nil || len(request.Question) != 1 {
					return
				}
				fixture.targets <- netstack.Target(id)
				fixture.queries <- request.Question[0].Name
				if respond == nil {
					_, _ = io.Copy(io.Discard, stream)
					return
				}
				answer, err := respond(&request).Pack()
				if err != nil {
					return
				}
				_ = netstack.WriteDatagram(stream, answer)
				_, _ = io.Copy(io.Discard, stream)
			}()
		}
	}()
	return fixture
}

func TestProbeDNSThroughTunnel(t *testing.T) {
	oldTimeout := connectivityTimeout
	connectivityTimeout = 2 * time.Second
	t.Cleanup(func() { connectivityTimeout = oldTimeout })
	cases := []struct {
		name    string
		respond func(*dns.Msg) *dns.Msg
		want    bool
	}{
		{"successful answer", func(q *dns.Msg) *dns.Msg { return new(dns.Msg).SetReply(q) }, true},
		{"error rcode", func(q *dns.Msg) *dns.Msg {
			reply := new(dns.Msg).SetReply(q)
			reply.Rcode = dns.RcodeServerFailure
			return reply
		}, false},
		// A resolver that echoes the query back is not an answer.
		{"echoed query", func(q *dns.Msg) *dns.Msg { return q }, false},
		{"mismatched id", func(q *dns.Msg) *dns.Msg {
			reply := new(dns.Msg).SetReply(q)
			reply.Id++
			return reply
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := newProbeServer(t, c.respond)
			ctx, cancel := context.WithTimeout(context.Background(), connectivityTimeout)
			defer cancel()
			if got := probeDNS(ctx, server.session, "127.0.0.11"); got != c.want {
				t.Fatalf("probeDNS = %v, want %v", got, c.want)
			}
			select {
			case target := <-server.targets:
				if target != "127.0.0.11:53" {
					t.Fatalf("probe targeted %q, want the resolver on port 53", target)
				}
			default:
				t.Fatal("the probe did not open a stream to the resolver")
			}
			select {
			case name := <-server.queries:
				if name != connectivityProbeName {
					t.Fatalf("probe queried %q, want %q", name, connectivityProbeName)
				}
			default:
				t.Fatal("the probe sent no DNS query")
			}
			// One query, no retry: a second stream must not follow.
			select {
			case target := <-server.targets:
				t.Fatalf("the probe opened a second stream to %q, want one stream per probe", target)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}

// Without a session there is nothing to probe through.
func TestProbeDNSWithoutSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if probeDNS(ctx, nil, "127.0.0.11") {
		t.Fatal("a probe without a session reported success")
	}
}

func TestProbeDNSTimesOutWithoutAnswer(t *testing.T) {
	oldTimeout := connectivityTimeout
	connectivityTimeout = 100 * time.Millisecond
	t.Cleanup(func() { connectivityTimeout = oldTimeout })
	server := newProbeServer(t, nil)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), connectivityTimeout)
	defer cancel()
	if probeDNS(ctx, server.session, "127.0.0.11") {
		t.Fatal("a probe without an answer reported success")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("probe waited %v, want the %v timeout", elapsed, connectivityTimeout)
	}
}

// The runner reports the first successful probe once, an outage after exactly
// connectivityFailures consecutive failures, and recovery on the first later
// success. Nothing else is reported.
func TestRunConnectivityCheckReportsStateChanges(t *testing.T) {
	oldDelay, oldInterval, oldTimeout, oldFailures := connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures
	connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures = 5*time.Millisecond, 5*time.Millisecond, time.Second, 3
	t.Cleanup(func() {
		connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures = oldDelay, oldInterval, oldTimeout, oldFailures
	})
	results := []bool{true, false, false, true, false, false, false, false, true, true}
	var mu sync.Mutex
	var reports []bool
	probe := func(context.Context, *yamux.Session, string) bool {
		mu.Lock()
		defer mu.Unlock()
		if len(results) == 0 {
			return true
		}
		next := results[0]
		results = results[1:]
		return next
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConnectivityCheck(ctx, nil, "127.0.0.11", func(healthy bool) {
			mu.Lock()
			reports = append(reports, healthy)
			mu.Unlock()
		}, probe)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		count := len(reports)
		mu.Unlock()
		if count == 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	// Results: one success, two failures, one success (not an outage), then
	// four failures (an outage), then successes only.
	if len(reports) != 3 || !reports[0] || reports[1] || !reports[2] {
		t.Fatalf("reports = %v, want a healthy report for the first successful probe, then one unhealthy, then one healthy report", reports)
	}
}

// A session that starts with an outage reports nothing until it is confirmed:
// the first successful probe comes after the outage, so it is the recovery and
// the only healthy report.
func TestRunConnectivityCheckReportsNoHealthyBeforeFirstOutage(t *testing.T) {
	oldDelay, oldInterval, oldTimeout, oldFailures := connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures
	connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures = 5*time.Millisecond, 5*time.Millisecond, time.Second, 3
	t.Cleanup(func() {
		connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures = oldDelay, oldInterval, oldTimeout, oldFailures
	})
	results := []bool{false, false, false, true}
	var mu sync.Mutex
	var reports []bool
	probe := func(context.Context, *yamux.Session, string) bool {
		mu.Lock()
		defer mu.Unlock()
		if len(results) == 0 {
			return true
		}
		next := results[0]
		results = results[1:]
		return next
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConnectivityCheck(ctx, nil, "127.0.0.11", func(healthy bool) {
			mu.Lock()
			reports = append(reports, healthy)
			mu.Unlock()
		}, probe)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		count := len(reports)
		mu.Unlock()
		if count >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// More successful probes must not add a report.
	time.Sleep(10 * connectivityInterval)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 2 || reports[0] || !reports[1] {
		t.Fatalf("reports = %v, want exactly one unhealthy then one healthy report", reports)
	}
}

// A nil callback means no probe: the runner must not be started.
func TestConnectivityRunnerRequiresCallback(t *testing.T) {
	// shouldStartConnectivityCheck is the predicate the event loop uses.
	if shouldStartConnectivityCheck(nil, nil) || shouldStartConnectivityCheck(nil, []string{"1.1.1.1"}) {
		t.Fatal("a nil callback must not start the connectivity check")
	}
	if !shouldStartConnectivityCheck(func(bool) {}, []string{"1.1.1.1"}) {
		t.Fatal("a callback with a resolver must start the connectivity check")
	}
	if shouldStartConnectivityCheck(func(bool) {}, nil) {
		t.Fatal("without a resolver address there is nothing to probe")
	}
	// The probe asks the first resolver. One that is not an address would
	// fail every probe and look like an outage that never ends.
	if shouldStartConnectivityCheck(func(bool) {}, []string{"not-an-address", "1.1.1.1"}) {
		t.Fatal("a first resolver that is not an address must not start the connectivity check")
	}
	if !shouldStartConnectivityCheck(func(bool) {}, []string{"1.1.1.1", "not-an-address"}) {
		t.Fatal("only the first resolver is probed; a bad later entry must not stop the check")
	}
}

// startEngineForConnectivity prepares an engine and starts it with one end of
// a net.Pipe as the TUN, as TestDoneWaitsForBlockedFlow does. The tunnel is a
// probeServer whose server side reads every probe and never answers. It also
// returns what Prepare learned about the server.
func startEngineForConnectivity(t *testing.T, cfg Config) (*Engine, Info) {
	t.Helper()
	installSuccessfulPrepare(t)
	server := newProbeServer(t, nil)
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		return server.session, nil
	}
	tunConn, peer := net.Pipe()
	t.Cleanup(func() {
		_ = tunConn.Close()
		_ = peer.Close()
	})
	e := New()
	t.Cleanup(func() { _ = e.Close() })
	info, err := e.Prepare(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := e.Start(Runtime{TUN: tunConn}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return e, info
}

// The engine starts the probe when the session reaches Running and the
// callback was given, and starts nothing without a callback.
func TestEngineStartsConnectivityCheckOnRunning(t *testing.T) {
	oldDelay, oldInterval, oldTimeout := connectivityInitialDelay, connectivityInterval, connectivityTimeout
	connectivityInitialDelay, connectivityInterval, connectivityTimeout = 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		connectivityInitialDelay, connectivityInterval, connectivityTimeout = oldDelay, oldInterval, oldTimeout
	})

	t.Run("callback", func(t *testing.T) {
		// Registered first, so it runs after the fixture cleanups below have
		// closed the sessions and the engine.
		t.Cleanup(func() { goleak.VerifyNone(t) })
		resolvers := make(chan string, 1)
		oldStart := startConnectivityCheck
		startConnectivityCheck = func(actor *lifecycle.Actor, session *yamux.Session, resolver string, notify func(bool)) {
			resolvers <- resolver
			oldStart(actor, session, resolver, notify)
		}
		t.Cleanup(func() { startConnectivityCheck = oldStart })
		reports := make(chan bool, 4)
		e, info := startEngineForConnectivity(t, Config{OnConnectivity: func(healthy bool) {
			reports <- healthy
		}})
		// Three failed probes against a server that never answers.
		select {
		case healthy := <-reports:
			if healthy {
				t.Fatal("the probe reported a healthy tunnel although nothing answered")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the engine did not report the failed probes")
		}
		// The probe asks the first resolver of the prepared configuration.
		select {
		case resolver := <-resolvers:
			if len(info.DNSServers) == 0 || resolver != info.DNSServers[0] {
				t.Fatalf("the probe started with resolver %q, want the first DNS server %v", resolver, info.DNSServers)
			}
		default:
			t.Fatal("the probe was not started")
		}
		if err := e.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})

	t.Run("nil callback", func(t *testing.T) {
		// Registered first, so it runs after the fixture cleanups below have
		// closed the sessions and the engine.
		t.Cleanup(func() { goleak.VerifyNone(t) })
		starts := make(chan string, 4)
		oldStart := startConnectivityCheck
		startConnectivityCheck = func(_ *lifecycle.Actor, _ *yamux.Session, resolver string, _ func(bool)) {
			starts <- resolver
		}
		t.Cleanup(func() { startConnectivityCheck = oldStart })
		e, _ := startEngineForConnectivity(t, Config{})
		time.Sleep(100 * time.Millisecond)
		select {
		case resolver := <-starts:
			t.Fatalf("a nil callback started the connectivity check for %q", resolver)
		default:
		}
		if err := e.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

func TestRunConnectivityCheckStopsWithCancel(t *testing.T) {
	oldDelay := connectivityInitialDelay
	connectivityInitialDelay = time.Hour
	t.Cleanup(func() { connectivityInitialDelay = oldDelay })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConnectivityCheck(ctx, nil, "127.0.0.11", func(bool) {}, func(context.Context, *yamux.Session, string) bool { return true })
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the connectivity check did not stop when its context was cancelled")
	}
}
