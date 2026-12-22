package testnats

// FORCED 126: INFRA-8446's control of rows-md 126 (pull request #4475), a file this overlay adds to
// the tree. In the one subtest forced126Test, the route relays of that subtest's cluster drop each
// routed vote request of a stream's Raft group (subject $NRG.V.S-<group>, server/raft.go's
// raftVoteSubj for a group groupNameForStream names), from the first one they carry until
// forced126Hold has passed since it. Every route between the members runs through these relays
// (StartClusterConfig), and a member of a three-copy stream's group becomes its leader only on a
// vote another member answers its request with, so no member can win the stream's first election
// until the hold ends. After it, the members' next campaigns pass as they would without it. The
// meta group's vote requests ($NRG.V._meta_), a consumer group's ($NRG.V.C-...) and every other
// routed message pass unchanged, and the cluster of every other test gets its route listeners
// unwrapped.

import (
	"bytes"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// forced126Test is the one subtest whose cluster holds its stream's first election.
	forced126Test = "TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream/no_duplicate_window"
	// forced126Hold is how long, from the first vote request of a stream's group, the relays drop
	// those requests: past the 10 s a create through Cluster.JetStream waits (jetStreamWait), and
	// well inside the 2 minutes a create through Cluster.CreateStream waits (createWait).
	forced126Hold = 20 * time.Second
	// forced126Vote starts the subject of each vote request of a stream's Raft group.
	forced126Vote = "$NRG.V.S-"
)

// forced126 is one cluster's hold: when it began, at the first vote request the relays carried, and
// how many requests it dropped.
type forced126 struct {
	mu      sync.Mutex
	began   time.Time
	dropped int
	ended   bool
}

// forced126For is the hold of t's cluster: one in forced126Test, and nil in every other test.
func forced126For(t testing.TB) *forced126 {
	if t.Name() != forced126Test {
		return nil
	}
	return &forced126{}
}

// forced126Routes is listener as a route relay serves it: unchanged with no hold, and with one, each
// connection it accepts filtered both ways (forced126Conn).
func forced126Routes(listener net.Listener, hold *forced126) net.Listener {
	if hold == nil {
		return listener
	}
	return forced126Listener{Listener: listener, hold: hold}
}

// drop reports whether the vote request on subject, seen now, is to be dropped. The first one
// begins the hold and prints the guard line, once.
func (h *forced126) drop(subject []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if h.began.IsZero() {
		h.began = now
		fmt.Println("FORCED 126")
	}
	held := now.Sub(h.began)
	if held >= forced126Hold {
		if !h.ended {
			h.ended = true
			fmt.Printf("forced 126: the hold ended %s after the first vote request, %d dropped; %s passes\n", held.Round(time.Millisecond), h.dropped, subject)
		}
		return false
	}
	h.dropped++
	fmt.Printf("forced 126: dropped %s, %s into the hold\n", subject, held.Round(time.Millisecond))
	return true
}

type forced126Listener struct {
	net.Listener
	hold *forced126
}

func (l forced126Listener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &forced126Conn{Conn: conn, hold: l.hold}, nil
}

// forced126Conn is a route connection a member dialed, as its peer's relay accepted it: Read carries
// what the dialing member sends its peer, and Write what the peer sends it, each direction through
// a filter of its own. The relay reads it on one goroutine and writes it on another, so the two
// directions share nothing but the hold.
type forced126Conn struct {
	net.Conn
	hold *forced126

	sent    forced126Stream
	readBuf []byte
	pending []byte
	readErr error

	received forced126Stream
	writeBuf []byte
}

func (c *forced126Conn) Read(p []byte) (int, error) {
	for len(c.pending) == 0 {
		if c.readErr != nil {
			return 0, c.readErr
		}
		read, err := c.Conn.Read(p)
		c.readBuf = c.sent.filter(c.hold, c.readBuf[:0], p[:read])
		c.pending = c.readBuf
		c.readErr = err
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *forced126Conn) Write(p []byte) (int, error) {
	c.writeBuf = c.received.filter(c.hold, c.writeBuf[:0], p)
	if len(c.writeBuf) > 0 {
		if _, err := c.Conn.Write(c.writeBuf); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// forced126Stream reads one direction of a route connection as nats-server's parser reads a route
// (server/parser.go, server/route.go): a control line ends at its LF, and a routed message's line
// (RMSG, HMSG or LMSG) is followed by as many bytes as its last field says and a CRLF. The account
// comes before the subject unless the route is pinned to one account, so the subject is the first
// or the second argument. Routes between the members are not compressed: each member's default
// compression mode is "accept", and two members that both accept use none
// (server/server.go, selectCompressionMode).
type forced126Stream struct {
	line     []byte
	payload  int
	dropping bool
	broken   bool
}

// filter appends to dst what of piece, the direction's next bytes, the receiving member is to get:
// all of it but each held vote request, line and payload. A control line is passed on once it is
// whole. Once the stream cannot be read, everything is passed on as it comes.
func (s *forced126Stream) filter(hold *forced126, dst, piece []byte) []byte {
	for len(piece) > 0 {
		if s.broken {
			return append(dst, piece...)
		}
		if s.payload > 0 {
			taken := min(s.payload, len(piece))
			if !s.dropping {
				dst = append(dst, piece[:taken]...)
			}
			s.payload -= taken
			piece = piece[taken:]
			continue
		}
		end := bytes.IndexByte(piece, '\n')
		if end < 0 {
			s.line = append(s.line, piece...)
			if len(s.line) > maxControlLine {
				fmt.Printf("forced 126: a route control line runs past %d bytes, so the filter passes the rest of the connection unread\n", maxControlLine)
				s.broken = true
				dst = append(dst, s.line...)
				s.line = nil
			}
			return dst
		}
		s.line = append(s.line, piece[:end+1]...)
		piece = piece[end+1:]
		s.payload, s.dropping, s.broken = s.message(hold)
		if !s.dropping {
			dst = append(dst, s.line...)
		}
		s.line = s.line[:0]
	}
	return dst
}

// message reads the whole control line s.line: how many bytes follow it, whether the hold drops it
// and them, and whether the stream stopped reading as a route.
func (s *forced126Stream) message(hold *forced126) (payload int, dropping, broken bool) {
	fields := bytes.Fields(s.line)
	if len(fields) < 3 {
		return 0, false, false
	}
	switch strings.ToUpper(string(fields[0])) {
	case "RMSG", "HMSG", "LMSG":
	default:
		return 0, false, false
	}
	size, err := strconv.Atoi(string(fields[len(fields)-1]))
	if err != nil || size < 0 {
		fmt.Printf("forced 126: a routed message's size is not a count of bytes, so the filter passes the rest of the connection unread: %q\n", s.line)
		return 0, false, true
	}
	for _, subject := range fields[1:3] {
		if bytes.HasPrefix(subject, []byte(forced126Vote)) {
			return size + len("\r\n"), hold.drop(subject), false
		}
	}
	return size + len("\r\n"), false, false
}
