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
		})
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

// The runner reports a change only, after exactly connectivityFailures
// consecutive failures, and reports recovery on the first later success.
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
		if count == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 2 || reports[0] || !reports[1] {
		t.Fatalf("reports = %v, want one unhealthy then one healthy report", reports)
	}
}

// A nil callback means no probe: the runner must not be started.
func TestConnectivityRunnerRequiresCallback(t *testing.T) {
	oldDelay := connectivityInitialDelay
	connectivityInitialDelay = time.Hour
	t.Cleanup(func() { connectivityInitialDelay = oldDelay })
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
