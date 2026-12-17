//go:build unix

package testnats

import (
	"errors"
	"fmt"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// primerName is the name of the connection primeReplyPrefix makes. Connections leaves that
// connection out: it is the rig's, and no test made it.
const primerName = "testnats-reply-prefix"

// userInfoRequest is the request for a user's own information that nats-server imports into every
// account from its system account (registerSystemImports, server/events.go:2406-2410 in v2.15.1).
// The server that holds the requesting connection answers it, JetStream or not.
const userInfoRequest = "$SYS.REQ.USER.INFO"

// primeReplyPrefix makes srv's system account make the prefix of the replies to its service
// exports, and subscribe to it, before any client of the test reaches srv: launch calls it after
// outliveResponseTimers and before it sets srv on the Server, while the relay still refuses every
// connection. It sends userInfoRequest from a connection in this process (nats-server's
// InProcessConn), which crosses one of those imports, and waits for the answer, which comes back
// only through that subscription. A server that answers no responders has no such import, and so
// nothing to prime.
//
// This works around a race in nats-server v2.15.1. The first request with a reply through any
// export of the system account makes the account's reply prefix, lets the account's lock go, and
// only then subscribes to the prefix (newServiceReply, server/accounts.go:2504-2522: the lock is
// let go at 2516 and the subscribe is at 2521). Another connection's request that the server takes
// in between gets a reply subject under the prefix, and the answer to it is published before the
// subscription exists: the answer matches nothing and is dropped, and nothing sends it again. Each
// start of a server is a new nats-server with no prefix, so a restart opens the race again. After a
// Stop and Start (CutStream), the clients reconnect together and send their first requests
// together: a session consumers client's read of the stream then waited for its answer to the
// test binary's deadline, where the stream's owner had its answer at once. nats-server v2.15.4 has
// the fix, nats-io/nats-server#8929: concurrent first requests wait for the subscription. When this
// module moves to a release with it, this function goes.
//
// Two kinds of server are left as they are. A server that asks every client for a credential
// (varz's auth_required): the rig holds no credential for it, so its first requester closes the
// race instead, as the account server's first hand-out does (accountServer.url) and
// TestAReloadUnderJetStreamRequestsAnswersEveryOne does. And a member of a cluster (opts, the
// server's options, name a cluster port): a member's prefix must also reach the other members'
// routes before a request through it may be answered by another member, and Cluster.AwaitReady
// makes the prefix on each running member and waits for those routes (replyRoutesReady), after
// every start and stop of a member. The connect and the request are each bounded by end.
func primeReplyPrefix(srv *natsserver.Server, opts *natsserver.Options, end waitEnd) error {
	if opts.Cluster.Port != 0 {
		return nil
	}
	varz, err := srv.Varz(nil)
	if err != nil {
		return fmt.Errorf("read whether the server asks a client for a credential: %w", err)
	}
	if varz.AuthRequired {
		return nil
	}
	conn, err := natsgo.Connect(srv.ClientURL(), natsgo.InProcessServer(srv), natsgo.Name(primerName),
		natsgo.NoReconnect(), natsgo.Timeout(end.left()))
	if err != nil {
		return fmt.Errorf("connect to the server in this process: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Request(userInfoRequest, nil, end.left()); err != nil && !errors.Is(err, natsgo.ErrNoResponders) {
		return fmt.Errorf("request %s: %w", userInfoRequest, err)
	}
	return nil
}
