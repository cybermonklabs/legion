//go:build unix

package testnats

import "testing"

// A lone server this rig starts holds its system account's reply wildcard, _R_.<prefix>.>, before
// any client reaches it, at its start and again after a restart, which starts a new nats-server
// with a prefix of its own (primeReplyPrefix). So two clients whose first requests reach the server
// together, as both clients of a cut do once the server is back (CutStream), each get the answer:
// without the wildcard, the answer to the second request can be published before nats-server has
// subscribed to the prefix it handed out, and is dropped. The record of the server's connections
// names no connection, since the rig's own priming connection is no test's (Connections).
func TestALoneServerHoldsItsReplyWildcardBeforeAnyClientReachesIt(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	wildcard := func(when string) string {
		t.Helper()
		wildcards, err := replyWildcards(server.natsServer())
		if err != nil {
			t.Fatalf("read the reply wildcards of the server's system account %s: %v", when, err)
		}
		if len(wildcards) != 1 {
			t.Fatalf("%s, before any client reached it, the server's system account holds the reply wildcards %v, want one", when, wildcards)
		}
		return wildcards[0]
	}
	first := wildcard("at its start")
	if conns := server.Connections(t); len(conns) != 0 {
		t.Fatalf("the server's record of its connections at its start lists %d, want none: %+v", len(conns), conns)
	}
	server.Stop(t)
	server.Start(t)
	if again := wildcard("after a restart"); again == first {
		t.Fatalf("after a restart the server's reply wildcard is %s, the one it held before; want the new server's own", again)
	}
	if conns := server.Connections(t); len(conns) != 0 {
		t.Fatalf("the server's record of its connections after a restart lists %d, want none: %+v", len(conns), conns)
	}
}
