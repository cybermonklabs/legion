//go:build unix

package testnats

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// IngressPublish is one nonempty PUB or HPUB that a server's parser read whole from a client
// connection, at At on the test host's clock: the moment before the server routes it.
type IngressPublish struct {
	Server  string
	Client  uint64
	At      time.Time
	Subject string
	Header  natsgo.Header
	Data    []byte
}

type ingressCommand struct {
	subject string
	header  int
	size    int
}

// ClientIngress records, on one server, each nonempty client publish whose subject has one of its
// prefixes (RecordClientPublishes).
type ClientIngress struct {
	natsserver.Logger
	server   string
	prefixes []string
	mu       sync.Mutex
	pending  map[uint64]ingressCommand
	records  []IngressPublish
	err      error
}

// RecordClientPublishes must precede the clients it observes: nats-server caches its trace flag
// when each connection starts. It installs only on this private server, never the shared server.
// The v2.15.4 parser calls traceMsg only after MSG_END_N consumes the complete payload and CRLF,
// immediately before processInboundMsg (server/parser.go:509-538); a PUB trace alone is no ingest.
// Nonmatching payloads and CONNECT traces are discarded rather than copied into the server log.
func (s *Server) RecordClientPublishes(t testing.TB, prefixes ...string) *ClientIngress {
	t.Helper()
	if len(prefixes) == 0 {
		t.Fatal("testnats: ingress recording requires an explicit fixture subject prefix")
	}
	for _, prefix := range prefixes {
		if prefix == "" {
			t.Fatal("testnats: an empty ingress prefix would retain unrelated payloads")
		}
	}
	srv := s.natsServer()
	if srv == nil {
		t.Fatal("testnats: cannot record ingress on a stopped server")
	}
	opts, err := serverOptions(s.configPath, s.args, s.store, s.host, s.authentication, startSettings{
		keepMonitorHost: s.keepMonitorHost, keepShortFirstPing: s.keepShortFirstPing,
	})
	if err != nil {
		t.Fatalf("testnats: read the private server's logging options: %v", err)
	}
	if opts.TraceHeaders || opts.MaxTracedMsgLen > 0 {
		t.Fatal("testnats: ingress recording requires complete, untruncated payload traces")
	}
	previous := srv.Logger()
	if _, installed := previous.(*ClientIngress); installed || previous != s.log {
		t.Fatal("testnats: ingress recording requires the private server's original logger")
	}
	r := &ClientIngress{Logger: previous, server: srv.ID(), prefixes: slices.Clone(prefixes), pending: map[uint64]ingressCommand{}}
	srv.SetLoggerV2(r, opts.Debug, true, false)
	t.Cleanup(func() { srv.SetLoggerV2(previous, opts.Debug, opts.Trace, false) })
	return r
}

// Publishes is every publish recorded so far, in the order the server parsed them, and fails t if
// a trace could not be read.
func (r *ClientIngress) Publishes(t testing.TB) []IngressPublish {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		t.Fatalf("testnats: server %s's client-ingress trace: %v", r.server, r.err)
	}
	return slices.Clone(r.records)
}

func (r *ClientIngress) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil {
		r.err = err
	}
}

// Tracef takes nats-server's client traces, whose format begins with the client's label
// ("<addr> - cid:<n>", then its quoted name and user once CONNECT is read, client.go 2516-2550)
// and whose operation follows the label's " - ".
func (r *ClientIngress) Tracef(format string, args ...any) {
	if !strings.Contains(format, " - cid:") {
		return
	}
	at := time.Now()
	line := fmt.Sprintf(format, args...)
	_, client, _ := strings.Cut(line, " - cid:")
	digits := strings.IndexFunc(client, func(c rune) bool { return c < '0' || c > '9' })
	if digits <= 0 {
		r.fail(fmt.Errorf("a client trace names no cid: %.80q", line))
		return
	}
	cid, err := strconv.ParseUint(client[:digits], 10, 64)
	if err != nil {
		r.fail(fmt.Errorf("a client trace names no cid: %.80q", line))
		return
	}
	_, operation, ok := strings.Cut(client[digits:], " - <<- ")
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if payload, ok := strings.CutPrefix(operation, "MSG_PAYLOAD: ["); ok {
		command, found := r.pending[cid]
		delete(r.pending, cid)
		if !found {
			return
		}
		payload = strings.TrimSuffix(payload, "]")
		decoded, err := strconv.Unquote(payload)
		if err != nil || len(decoded) != command.size {
			r.err = fmt.Errorf("client %d's complete payload could not be decoded at its declared size", cid)
			return
		}
		var header natsgo.Header
		if command.header > 0 {
			header, err = natsgo.DecodeHeadersMsg([]byte(decoded[:command.header]))
			if err != nil {
				r.err = fmt.Errorf("client %d's HPUB header could not be decoded", cid)
				return
			}
		}
		r.records = append(r.records, IngressPublish{Server: r.server, Client: cid, At: at, Subject: command.subject,
			Header: header, Data: []byte(decoded[command.header:])})
		return
	}
	fields := strings.Fields(strings.Trim(operation, "[]"))
	if len(fields) < 3 || fields[0] != "PUB" && fields[0] != "HPUB" {
		return
	}
	delete(r.pending, cid)
	if !slices.ContainsFunc(r.prefixes, func(prefix string) bool { return strings.HasPrefix(fields[1], prefix) }) {
		return
	}
	command := ingressCommand{subject: fields[1]}
	command.size, err = strconv.Atoi(fields[len(fields)-1])
	if err == nil && fields[0] == "HPUB" && len(fields) >= 4 {
		command.header, err = strconv.Atoi(fields[len(fields)-2])
	}
	if err != nil || command.header < 0 || command.size < command.header {
		r.err = fmt.Errorf("client %d's publish command has invalid sizes", cid)
		return
	}
	if command.size == 0 {
		return
	}
	r.pending[cid] = command
}
