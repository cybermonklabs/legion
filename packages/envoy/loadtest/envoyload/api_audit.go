package envoyload

// api_audit.go is the JetStream API audit tally of R10.
//
// One connection to each server, as harness-audit, pinned to that server's own URL (no random
// order, no discovered servers, no reconnect), records the server's id at connect and makes one
// subscription, `>` in AUDIT. That one subscription takes the imported advisories of every other
// account, each under its account's name as subject prefix, and the run's own marker on
// $JS.EVENT.ADVISORY.API, in the order its server sent them. A server sends its advisories to the
// subscribers on every server, so the tally takes from each connection only the advisories that
// name that connection's server.
//
// The run checks readiness, then the quiet point, then each step between two /varz reads of
// each server. Drops and disconnects fail the steps they touch. Common finalization stops the
// producers and listeners, collects each listener's Wait, EOFs and flush, and stops the other
// observers that send JetStream API requests. Only then does the run drain, read the system
// account's VARZ answer and send the marker, whose arrival alone closes each server's tally.
// The whole run's advisories must equal the change of api.total within 1%.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	// auditAdvisoryType is the type of a JetStream API audit advisory (JSAPIAuditType).
	auditAdvisoryType = "io.nats.jetstream.advisory.v1.api_audit"
	// auditRestoreResponseType is the type of a stream restore's answer (JSApiStreamRestoreResponseType).
	auditRestoreResponseType = "io.nats.jetstream.api.v1.stream_restore_response"
	// auditNoClient is the client bucket of an advisory with no client: one with no client
	// object, and one whose client is the server's own JetStream (kind JetStream, no name and
	// no user), which is what nats-server v2.15.4 sends for a request it makes itself.
	auditNoClient = "no-client"
	// auditJetStreamKind is the client kind of a request the server makes itself.
	auditJetStreamKind = "JetStream"
	// auditMinimumAdvisories is the fewest advisories a step holds.
	auditMinimumAdvisories = 2000
	// auditStepTolerance and auditWholeRunTolerance bound the difference between the advisories
	// and the change of api.total, of a step and of the whole run.
	auditStepTolerance     = 0.05
	auditWholeRunTolerance = 0.01
	// auditDrainGap is how far apart the drain's two equal reads of api.total lie.
	auditDrainGap = 10 * time.Second
	// auditSubjectsObject is the object of the tally by whole subject, beside results.json.
	auditSubjectsObject = "audit-subjects.json"
)

// The kinds of the tally's failures.
const (
	auditFailReadiness      = "audit-readiness"
	auditFailQuiet          = "audit-quiet"
	auditFailRead           = "audit-read"
	auditFailVolume         = "audit-volume"
	auditFailTotal          = "audit-total"
	auditFailNextPull       = "audit-next-pull"
	auditFailUnknownClient  = "audit-unknown-client"
	auditFailUnknownSubject = "audit-unknown-subject"
	auditFailUnparsed       = "audit-unparsed"
	auditFailDropped        = "audit-dropped"
	auditFailDisconnected   = "audit-disconnected"
	auditFailSubscriptions  = "audit-subscriptions"
	auditFailConnection     = "audit-connection"
	auditFailShutdown       = "audit-shutdown"
	auditFailDrain          = "audit-drain"
	auditFailSystemVarz     = "audit-system-varz"
	auditFailMarker         = "audit-marker"
	auditFailWholeRun       = "audit-whole-run"
)

// The seams of the harness patches of h-v-api-audit's controls (controls/h-v-api-audit-*.patch).
// Each is the production behaviour; a control's patch changes one line of one of them.

// auditIncludeAdvisory is whether the tally takes a server's seq-th advisory (1-based, in the
// order its connection received them). h-v-api-audit-tenth-left-out.patch leaves every tenth out.
func auditIncludeAdvisory(seq uint64, adv AuditAdvisory) bool { return true }

// auditServerStepMultiplier multiplies a server's change of api.total in a step. isBusiest is
// whether the server answered the most calls of the step and at least a third of them.
// h-v-api-audit-busiest-twice.patch adds twice the busiest server's change.
func auditServerStepMultiplier(server string, isBusiest bool, stepIndex int) uint64 { return 1 }

// auditCountNoJSInTotal is whether the advisories of accounts without JetStream count in the
// comparison with api.total. h-v-api-audit-nojs-counted.patch counts them.
func auditCountNoJSInTotal() bool { return false }

// auditHoldDelay is how long the harness's own receive path holds a server's seq-th advisory
// before the tally takes it; later messages of that connection, its marker among them, wait
// behind it. h-v-api-audit-hold-30s.patch and h-v-api-audit-hold-3s.patch hold some.
func auditHoldDelay(adv AuditAdvisory, server string, seq uint64) time.Duration { return 0 }

// auditCloseOnSilenceTimeout, above 0, closes a server's tally after that long with no advisory
// instead of at its marker. 0 waits for the marker alone. h-v-api-audit-close-after-10s.patch
// sets 10 seconds.
func auditCloseOnSilenceTimeout() time.Duration { return 0 }

// AuditAdvisory is one message of an audit connection: an API audit advisory, or a marker.
// ClientBucket is the client the tally files it under: the client's name, auditNoClient for an
// advisory with no client (no client object, or kind JetStream with no name and no user), or ""
// with UnnamedOtherKind for an unnamed client of any other kind, which the tally counts apart and
// reports. ClientKind is the advisory's raw client.kind. ResponseErrorCode and ResponseStatus are
// the err_code and code of the response's error object, read by parsing the response as JSON.
type AuditAdvisory struct {
	ID                string
	Timestamp         time.Time
	Server            string
	Account           string
	Subject           string
	Operation         string
	ExcludedFromCount bool
	ResponseRaw       string
	ResponseErrorCode int
	ResponseStatus    int
	ClientName        string
	ClientUser        string
	ClientKind        string
	ClientBucket      string
	UnnamedOtherKind  bool
	NoJS              bool
	IsMarker          bool
	MarkerToken       string
}

// ParseAuditAdvisory reads one message of an audit connection by its wire subject: AUDIT's own
// $JS.EVENT.ADVISORY.API is a marker, whose token must begin with markerToken; <account>.$JS.EVENT.ADVISORY.API
// is an advisory of that account, NoJS where noJSAccounts names it. An advisory with no subject is
// a clustered stream restore's answer (auditRestoreAnswerOperation). An advisory whose subject no
// committed form matches is returned whole with an empty Operation and an error wrapping
// ErrUnknownAPISubject; any other error returns no advisory.
func ParseAuditAdvisory(wireSubject string, payload []byte, markerToken string, noJSAccounts map[string]bool) (AuditAdvisory, error) {
	if wireSubject == advisorySubject {
		var m struct {
			Marker *string `json:"marker"`
		}
		if err := json.Unmarshal(payload, &m); err != nil || m.Marker == nil || *m.Marker == "" {
			return AuditAdvisory{}, fmt.Errorf("envoyload: a message on %s's own %s is no marker: %q", auditAccount, advisorySubject, payload)
		}
		if !strings.HasPrefix(*m.Marker, markerToken) {
			return AuditAdvisory{}, fmt.Errorf("envoyload: the marker %q is not this run's (%q)", *m.Marker, markerToken)
		}
		return AuditAdvisory{IsMarker: true, MarkerToken: *m.Marker}, nil
	}
	account, ok := strings.CutSuffix(wireSubject, "."+advisorySubject)
	if !ok || account == "" || strings.Contains(account, ".") {
		return AuditAdvisory{}, fmt.Errorf("envoyload: the audit connection took %q, which is neither an account's %s nor the marker", wireSubject, advisorySubject)
	}
	var raw struct {
		Type      string    `json:"type"`
		ID        string    `json:"id"`
		Timestamp time.Time `json:"timestamp"`
		Server    string    `json:"server"`
		Client    *struct {
			Name string `json:"name"`
			User string `json:"user"`
			Kind string `json:"kind"`
		} `json:"client"`
		Subject  string `json:"subject"`
		Response string `json:"response"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return AuditAdvisory{}, fmt.Errorf("envoyload: an advisory of %s does not read: %w", account, err)
	}
	if raw.Type != auditAdvisoryType {
		return AuditAdvisory{}, fmt.Errorf("envoyload: an advisory of %s has type %q, not %s", account, raw.Type, auditAdvisoryType)
	}
	if raw.ID == "" || raw.Server == "" || raw.Timestamp.IsZero() {
		return AuditAdvisory{}, fmt.Errorf("envoyload: the advisory %q of %s lacks its id, server or timestamp", raw.ID, account)
	}
	adv := AuditAdvisory{
		ID: raw.ID, Timestamp: raw.Timestamp, Server: raw.Server, Account: account, Subject: raw.Subject,
		ResponseRaw: raw.Response, NoJS: noJSAccounts[account],
	}
	if raw.Client != nil {
		adv.ClientName, adv.ClientUser, adv.ClientKind = raw.Client.Name, raw.Client.User, raw.Client.Kind
	}
	switch {
	case raw.Client == nil:
		adv.ClientBucket = auditNoClient
	case raw.Client.Name != "":
		adv.ClientBucket = raw.Client.Name
	case raw.Client.Kind == auditJetStreamKind && raw.Client.User == "":
		adv.ClientBucket = auditNoClient
	default:
		adv.UnnamedOtherKind = true
	}
	// The response is a JSON document in a string: its error object is read by parsing it, never
	// by matching the advisory's escaped bytes.
	if strings.Contains(raw.Response, `"error"`) {
		var response struct {
			Error *struct {
				Code    int `json:"code"`
				ErrCode int `json:"err_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw.Response), &response); err != nil {
			return AuditAdvisory{}, fmt.Errorf("envoyload: the advisory %s's response does not read as JSON: %w", raw.ID, err)
		}
		if response.Error != nil {
			adv.ResponseErrorCode, adv.ResponseStatus = response.Error.ErrCode, response.Error.Code
		}
	}
	if raw.Subject == "" {
		op, err := auditRestoreAnswerOperation(raw.ID, raw.Response)
		adv.Operation = op
		return adv, err
	}
	op, excluded, err := ClassifyAPISubject(raw.Subject)
	adv.Operation, adv.ExcludedFromCount = op, excluded
	return adv, err
}

// auditRestoreAnswerOperation is the operation of an advisory with no subject. In a cluster,
// nats-server v2.15.4's stream leader answers a stream restore through processStreamRestore with
// an empty subject (server/jetstream_cluster.go), and that answer counts in api.total like any
// other: the tally files it under STREAM.RESTORE. Any other advisory with no subject is unknown.
func auditRestoreAnswerOperation(id, response string) (string, error) {
	var answer struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(response), &answer); err == nil && answer.Type == auditRestoreResponseType {
		return "STREAM.RESTORE", nil
	}
	return "", fmt.Errorf("envoyload: the advisory %s has no subject and does not answer a stream restore: %w", id, ErrUnknownAPISubject)
}

// ReadAuditWireGzip reads every MSG and HMSG frame of a captured NATS wire stream (a .wire file,
// or a .wire.gz gzip of one) as audit messages, streaming it. INFO, +OK, PING and PONG lines are
// skipped; -ERR, a frame that does not read and a message ParseAuditAdvisory refuses are errors.
func ReadAuditWireGzip(path, markerToken string, noJSAccounts map[string]bool) ([]AuditAdvisory, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("envoyload: %s: %w", path, err)
		}
		defer gz.Close()
		r = gz
	}
	advs, err := readAuditWire(r, markerToken, noJSAccounts)
	if err != nil {
		return nil, fmt.Errorf("envoyload: %s: %w", path, err)
	}
	return advs, nil
}

// readAuditWire reads the advisories of a NATS protocol capture. An error names the line of the
// capture it is on: a MSG or HMSG payload spans lines of its own, so each of its line breaks
// counts.
func readAuditWire(r io.Reader, markerToken string, noJSAccounts map[string]bool) ([]AuditAdvisory, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var advs []AuditAdvisory
	for lineNo := 1; ; lineNo++ {
		line, err := br.ReadString('\n')
		if errors.Is(err, io.EOF) && line == "" {
			return advs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		line = strings.TrimRight(line, "\r\n")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		var subject string
		var hdrLen, total int
		switch strings.ToUpper(fields[0]) {
		case "INFO", "+OK", "PING", "PONG":
			continue
		case "-ERR":
			return nil, fmt.Errorf("line %d: the server answered %s", lineNo, line)
		case "MSG":
			if len(fields) != 4 && len(fields) != 5 {
				return nil, fmt.Errorf("line %d: %q is no MSG frame", lineNo, line)
			}
			subject = fields[1]
			if total, err = strconv.Atoi(fields[len(fields)-1]); err != nil {
				return nil, fmt.Errorf("line %d: %q: %w", lineNo, line, err)
			}
		case "HMSG":
			if len(fields) != 5 && len(fields) != 6 {
				return nil, fmt.Errorf("line %d: %q is no HMSG frame", lineNo, line)
			}
			subject = fields[1]
			if hdrLen, err = strconv.Atoi(fields[len(fields)-2]); err != nil {
				return nil, fmt.Errorf("line %d: %q: %w", lineNo, line, err)
			}
			if total, err = strconv.Atoi(fields[len(fields)-1]); err != nil {
				return nil, fmt.Errorf("line %d: %q: %w", lineNo, line, err)
			}
		default:
			return nil, fmt.Errorf("line %d: %q is no NATS protocol line", lineNo, line)
		}
		if total < 0 || hdrLen < 0 || hdrLen > total {
			return nil, fmt.Errorf("line %d: %q has sizes that do not hold", lineNo, line)
		}
		body := make([]byte, total+2)
		if _, err := io.ReadFull(br, body); err != nil {
			return nil, fmt.Errorf("line %d: the payload of %q: %w", lineNo, line, err)
		}
		if !bytes.Equal(body[total:], []byte("\r\n")) {
			return nil, fmt.Errorf("line %d: the payload of %q does not end its frame", lineNo, line)
		}
		adv, err := ParseAuditAdvisory(subject, body[hdrLen:total], markerToken, noJSAccounts)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		advs = append(advs, adv)
		// The next protocol line follows the payload's last line break.
		lineNo += bytes.Count(body, []byte("\n"))
	}
}

// SlowConsumerEvent is one line of a slow-consumer capture: the subscription (subscribed, with its
// pending limits), each asynchronous error of the client (async_error, with the subscription's
// dropped count so far), and the end (summary, with the delivered and dropped counts).
type SlowConsumerEvent struct {
	At                time.Time `json:"at"`
	Event             string    `json:"event"`
	Subject           string    `json:"subject"`
	ServerID          string    `json:"server_id"`
	PendingMsgsLimit  *int      `json:"pending_msgs_limit"`
	PendingBytesLimit *int      `json:"pending_bytes_limit"`
	Dropped           int64     `json:"dropped"`
	Delivered         int64     `json:"delivered"`
	Error             string    `json:"error"`
	SlowConsumer      bool      `json:"slow_consumer"`
}

// SlowConsumerLog is a slow-consumer capture: its events in order, the summary's dropped and
// delivered counts, and the number of slow-consumer errors.
type SlowConsumerLog struct {
	Events             []SlowConsumerEvent
	Dropped            int64
	Delivered          int64
	SlowConsumerEvents int
}

// ParseSlowConsumerLog reads a slow-consumer capture (testdata/captured/audit/slow-consumer.jsonl):
// one subscribed event first, async_error events whose dropped count never falls and whose slow
// consumer error is nats.go's, and one summary last, which holds at least the last error's count.
func ParseSlowConsumerLog(data []byte) (SlowConsumerLog, error) {
	var log SlowConsumerLog
	var lastDropped int64
	summary := false
	for n, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var ev SlowConsumerEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return SlowConsumerLog{}, fmt.Errorf("envoyload: slow-consumer line %d: %w", n+1, err)
		}
		if summary {
			return SlowConsumerLog{}, fmt.Errorf("envoyload: slow-consumer line %d follows the summary", n+1)
		}
		if ev.At.IsZero() {
			return SlowConsumerLog{}, fmt.Errorf("envoyload: slow-consumer line %d has no time", n+1)
		}
		switch ev.Event {
		case "subscribed":
			if n != 0 || ev.PendingMsgsLimit == nil || ev.PendingBytesLimit == nil || ev.ServerID == "" {
				return SlowConsumerLog{}, fmt.Errorf("envoyload: slow-consumer line %d: a subscription first, with its server and pending limits", n+1)
			}
		case "async_error":
			if ev.SlowConsumer {
				if ev.Error != nats.ErrSlowConsumer.Error() {
					return SlowConsumerLog{}, fmt.Errorf("envoyload: slow-consumer line %d: the error %q is not %q", n+1, ev.Error, nats.ErrSlowConsumer)
				}
				log.SlowConsumerEvents++
			}
			if ev.Dropped < lastDropped {
				return SlowConsumerLog{}, fmt.Errorf("envoyload: slow-consumer line %d: the dropped count fell from %d to %d", n+1, lastDropped, ev.Dropped)
			}
			lastDropped = ev.Dropped
		case "summary":
			if ev.Dropped < lastDropped {
				return SlowConsumerLog{}, fmt.Errorf("envoyload: the summary's dropped count %d is below the last error's %d", ev.Dropped, lastDropped)
			}
			log.Dropped, log.Delivered, summary = ev.Dropped, ev.Delivered, true
		default:
			return SlowConsumerLog{}, fmt.Errorf("envoyload: slow-consumer line %d: event %q", n+1, ev.Event)
		}
		log.Events = append(log.Events, ev)
	}
	if !summary {
		return SlowConsumerLog{}, errors.New("envoyload: the slow-consumer capture has no summary")
	}
	return log, nil
}

// AuditConnState is what an audit connection holds: the server it is pinned to, the server's id
// and the connection's client id at connect, when it connected and any disconnect, every subject
// a subscription was asked for (a refused second one among them), its pending limits, and its
// dropped count and slow-consumer errors.
type AuditConnState struct {
	Server             string
	ServerID           string
	ClientID           uint64
	ConnectedAt        time.Time
	DisconnectedAt     *time.Time
	Subscriptions      []string
	PendingMsgs        int
	PendingBytes       int
	Dropped            int64
	SlowConsumerEvents int64
}

// AuditConn is one audit connection as the engine uses it: PinnedAuditConn, or a test's fake.
type AuditConn interface {
	State() AuditConnState
	// PublishMarker publishes payload on $JS.EVENT.ADVISORY.API through the connection.
	PublishMarker(payload []byte) error
	Close() error
}

// AuditSink takes what an audit connection receives: each message, each drop (the subscription's
// dropped count so far, with the client's error) and an unexpected disconnect.
type AuditSink interface {
	Receive(server, subject string, data []byte)
	ObserveDrops(server string, dropped int64, err error)
	Disconnected(server string, err error)
}

// AuditConnectionConfig is one audit connection: the server's name, its own client URL alone,
// harness-audit's user and password, and the subscription's pending limits (0 keeps nats.go's).
type AuditConnectionConfig struct {
	Server       string
	URL          string
	User         string
	Password     string
	PendingMsgs  int
	PendingBytes int
}

// PinnedAuditConn is an audit connection pinned to its server.
type PinnedAuditConn struct {
	cfg         AuditConnectionConfig
	sink        AuditSink
	nc          *nats.Conn
	serverID    string
	clientID    uint64
	connectedAt time.Time

	mu             sync.Mutex
	sub            *nats.Subscription
	subjects       []string
	disconnectedAt *time.Time
	dropped        int64
	slowEvents     int64
	closing        bool
}

// ConnectPinnedAuditServer connects to cfg.URL alone (nats.DontRandomize,
// nats.IgnoreDiscoveredServers, nats.NoReconnect), refuses a connection that reached a server
// other than cfg.Server, records the server's id and the client id at connect, and makes the
// connection's one subscription, `>`, whose messages, drops and disconnect go to sink.
func ConnectPinnedAuditServer(cfg AuditConnectionConfig, sink AuditSink) (*PinnedAuditConn, error) {
	if cfg.Server == "" || cfg.URL == "" || strings.Contains(cfg.URL, ",") {
		return nil, fmt.Errorf("envoyload: an audit connection names one server and its one URL, not %q at %q", cfg.Server, cfg.URL)
	}
	if sink == nil {
		return nil, fmt.Errorf("envoyload: the audit connection to %s has no sink", cfg.Server)
	}
	if cfg.PendingMsgs == 0 {
		cfg.PendingMsgs = nats.DefaultSubPendingMsgsLimit
	}
	if cfg.PendingBytes == 0 {
		cfg.PendingBytes = nats.DefaultSubPendingBytesLimit
	}
	p := &PinnedAuditConn{cfg: cfg, sink: sink}
	nc, err := nats.Connect(cfg.URL,
		nats.UserInfo(cfg.User, cfg.Password),
		nats.Name(auditConnectionName(cfg.Server)),
		nats.DontRandomize(),
		nats.IgnoreDiscoveredServers(),
		nats.NoReconnect(),
		nats.Timeout(5*time.Second),
		nats.ErrorHandler(p.asyncError),
		nats.DisconnectErrHandler(p.disconnected),
	)
	if err != nil {
		return nil, fmt.Errorf("envoyload: the audit connection to %s at %s: %w", cfg.Server, cfg.URL, err)
	}
	p.nc = nc
	fail := func(err error) (*PinnedAuditConn, error) {
		_ = p.Close()
		return nil, err
	}
	if name := nc.ConnectedServerName(); name != cfg.Server {
		return fail(fmt.Errorf("envoyload: the audit connection to %s at %s reached server %s", cfg.Server, cfg.URL, name))
	}
	p.serverID = nc.ConnectedServerId()
	if p.clientID, err = nc.GetClientID(); err != nil {
		return fail(fmt.Errorf("envoyload: the audit connection to %s has no client id: %w", cfg.Server, err))
	}
	p.connectedAt = time.Now()
	if err := p.Subscribe(">"); err != nil {
		return fail(err)
	}
	if err := nc.Flush(); err != nil {
		return fail(fmt.Errorf("envoyload: the audit connection to %s: %w", cfg.Server, err))
	}
	return p, nil
}

// Subscribe makes the connection's one subscription, `>`. Every subject asked for is recorded, so a
// second subscription, which it refuses, shows in State and fails the tally.
func (p *PinnedAuditConn) Subscribe(subject string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subjects = append(p.subjects, subject)
	if p.sub != nil {
		return fmt.Errorf("envoyload: the audit connection to %s already holds its one subscription, to >: a second, to %q, fails the tally", p.cfg.Server, subject)
	}
	if subject != ">" {
		return fmt.Errorf("envoyload: the audit connection to %s subscribes > alone, not %q", p.cfg.Server, subject)
	}
	sub, err := p.nc.Subscribe(">", p.handle)
	if err != nil {
		return fmt.Errorf("envoyload: the audit connection to %s: %w", p.cfg.Server, err)
	}
	if err := sub.SetPendingLimits(p.cfg.PendingMsgs, p.cfg.PendingBytes); err != nil {
		_ = sub.Unsubscribe()
		return fmt.Errorf("envoyload: the audit connection to %s: pending limits: %w", p.cfg.Server, err)
	}
	p.sub = sub
	return nil
}

func (p *PinnedAuditConn) handle(msg *nats.Msg) { p.sink.Receive(p.cfg.Server, msg.Subject, msg.Data) }

func (p *PinnedAuditConn) asyncError(_ *nats.Conn, _ *nats.Subscription, err error) {
	if !errors.Is(err, nats.ErrSlowConsumer) {
		return
	}
	p.mu.Lock()
	p.slowEvents++
	dropped := p.readDroppedLocked()
	p.mu.Unlock()
	p.sink.ObserveDrops(p.cfg.Server, dropped, err)
}

func (p *PinnedAuditConn) disconnected(_ *nats.Conn, err error) {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return
	}
	if p.disconnectedAt == nil {
		at := time.Now()
		p.disconnectedAt = &at
	}
	p.mu.Unlock()
	p.sink.Disconnected(p.cfg.Server, err)
}

// readDroppedLocked is the subscription's dropped count, kept past its close.
func (p *PinnedAuditConn) readDroppedLocked() int64 {
	if p.sub != nil {
		if n, err := p.sub.Dropped(); err == nil && int64(n) > p.dropped {
			p.dropped = int64(n)
		}
	}
	return p.dropped
}

// State is the connection's state now.
func (p *PinnedAuditConn) State() AuditConnState {
	p.mu.Lock()
	defer p.mu.Unlock()
	var disconnected *time.Time
	if p.disconnectedAt != nil {
		at := *p.disconnectedAt
		disconnected = &at
	}
	return AuditConnState{
		Server: p.cfg.Server, ServerID: p.serverID, ClientID: p.clientID, ConnectedAt: p.connectedAt,
		DisconnectedAt: disconnected, Subscriptions: slices.Clone(p.subjects),
		PendingMsgs: p.cfg.PendingMsgs, PendingBytes: p.cfg.PendingBytes,
		Dropped: p.readDroppedLocked(), SlowConsumerEvents: p.slowEvents,
	}
}

// PublishMarker publishes payload on $JS.EVENT.ADVISORY.API and flushes it.
func (p *PinnedAuditConn) PublishMarker(payload []byte) error {
	if err := p.nc.Publish(advisorySubject, payload); err != nil {
		return err
	}
	return p.nc.Flush()
}

// Close closes the connection; the disconnect it makes is not recorded.
func (p *PinnedAuditConn) Close() error {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return nil
	}
	p.readDroppedLocked()
	p.closing = true
	p.mu.Unlock()
	p.nc.Close()
	return nil
}

// AuditReads are the reads of the audit run: a server's /subsz of an account's advisory subject
// and its /varz by server name, and the system account's $SYS.REQ.SERVER.<id>.VARZ answer.
type AuditReads interface {
	Subsz(ctx context.Context, server, account string) ([]byte, error)
	Varz(ctx context.Context, server string) ([]byte, error)
	SystemVarz(ctx context.Context, serverID string) ([]byte, error)
}

// AuditMonitorReads reads each server's monitor (Monitors, by server name, each a base URL) and
// asks VARZ through System, a connection as harness-sys.
type AuditMonitorReads struct {
	Monitors map[string]string
	Client   *http.Client
	System   *nats.Conn
}

// Subsz reads /subsz?subs=1&test=$JS.EVENT.ADVISORY.API&acc=<account>.
func (r AuditMonitorReads) Subsz(ctx context.Context, server, account string) ([]byte, error) {
	return r.get(ctx, server, "/subsz?subs=1&test="+url.QueryEscape(advisorySubject)+"&acc="+url.QueryEscape(account))
}

// Varz reads /varz.
func (r AuditMonitorReads) Varz(ctx context.Context, server string) ([]byte, error) {
	return r.get(ctx, server, "/varz")
}

// SystemVarz asks $SYS.REQ.SERVER.<serverID>.VARZ.
func (r AuditMonitorReads) SystemVarz(ctx context.Context, serverID string) ([]byte, error) {
	if r.System == nil {
		return nil, errors.New("no connection as harness-sys")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	msg, err := r.System.RequestWithContext(ctx, strings.Replace(sysVarzRequest, "*", serverID, 1), nil)
	if err != nil {
		return nil, err
	}
	return msg.Data, nil
}

func (r AuditMonitorReads) get(ctx context.Context, server, path string) ([]byte, error) {
	base, ok := r.Monitors[server]
	if !ok {
		return nil, fmt.Errorf("no monitor for server %s", server)
	}
	return monitorGet(ctx, r.Client, base, path)
}

// AuditClock is the engine's clock: its time and its waits.
type AuditClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type auditWallClock struct{}

func (auditWallClock) Now() time.Time                         { return time.Now() }
func (auditWallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// AuditShutdown is the common finalization order the audit run shares with every run before
// its drain: StopProducers stops the measured programs and the workload's producers,
// every listener among them, keeping the NATS servers, the audit connections and the shutdown
// capture; AwaitListeners collects each listener's Wait result, both EOFs and its spool flush;
// StopObservers stops each other observer that still sends JetStream API requests. The API calls
// they make fall before the drain, and so inside both totals of the whole run.
type AuditShutdown struct {
	StopProducers  func(context.Context) error
	AwaitListeners func(context.Context) error
	StopObservers  func(context.Context) error
}

// AuditEngineConfig is the audit run: its servers by name, every account of the cluster (for
// readiness), the accounts without JetStream (SYS, and NOJS where the run has it), the program
// map's connection names (each to its program), the client name the tally files each advisory of
// a user of ClientUsers under, whatever name its connection carries (each program generation's
// ordinary and operation users, under that generation's connection name), the run's marker prefix
// (each server's marker is the prefix and the server's name), the reads, the clock (nil: the wall clock),
// StoreObject, which stores each read under audit/<server>/ and the tally by whole subject, and the
// bounds of readiness, the quiet point and the drain, with the interval of their polls.
type AuditEngineConfig struct {
	Servers             []string
	Accounts            []string
	NoJetStreamAccounts []string
	KnownClients        map[string]string
	ClientUsers         map[string]string
	MarkerPrefix        string
	Reads               AuditReads
	Clock               AuditClock
	StoreObject         func(ctx context.Context, name string, data []byte) (ObjectRef, error)
	ReadinessBound      time.Duration
	QuietBound          time.Duration
	DrainBound          time.Duration
	PollInterval        time.Duration
}

// AuditEngine is the audit run's tally. It is the AuditSink of its connections.
type AuditEngine struct {
	cfg     AuditEngineConfig
	clock   AuditClock
	noJS    map[string]bool
	order   []string
	servers map[string]*auditServerState

	mu             sync.Mutex
	ready          bool
	readiness      []AuditReadinessRecord
	quietDone      bool
	lastBoundaryAt time.Time
	steps          []*auditStep
	drainStarted   bool
	drainDone      bool
	failures       []FailureRecord
	subjects       ObjectRef
}

type auditStep struct {
	phase      string
	index      int
	start, end time.Time
	failures   []FailureRecord
}

type auditDropWindow struct {
	from, to time.Time
	dropped  int64
	err      error
}

type auditQueued struct {
	adv       AuditAdvisory
	seq       uint64
	releaseAt time.Time
	held      bool
}

// auditServerState is one server's part of the tally. qmu guards the receive pipeline and foreign
// is atomic; the engine's mu guards the rest.
type auditServerState struct {
	name string

	qmu         sync.Mutex
	seq         uint64
	queue       []auditQueued
	dispatching bool

	// foreign counts the advisories that name another server; Receive adds to it without a lock.
	foreign atomic.Int64

	conn                                         AuditConn
	taken, late, leftOut, unparsed, otherMarkers int64
	unparsedDetail                               string
	// bounds are the server's reads by now: the quiet point, each step's read, the system
	// answer; tallies[k-1] holds the advisories with a timestamp in (bounds[k-1], bounds[k]].
	bounds         []time.Time
	points         []AuditVarzPoint
	tallies        []*auditCounts
	windowOf       []int
	finalSet       bool
	pending        []auditEntry
	before, after  int64
	quiet          *AuditVarzPoint
	drain          AuditDrainRecord
	markerToken    string
	markerAt       *time.Time
	closed         bool
	activity       chan struct{}
	markerCh       chan struct{}
	lastDropAt     time.Time
	lastDropped    int64
	drops          []auditDropWindow
	disconnectedAt *time.Time
}

// NewAuditEngine is the tally of cfg's run.
func NewAuditEngine(cfg AuditEngineConfig) (*AuditEngine, error) {
	switch {
	case len(cfg.Servers) == 0:
		return nil, errors.New("envoyload: the audit run names no server")
	case len(cfg.Accounts) == 0:
		return nil, errors.New("envoyload: the audit run names no account")
	case cfg.Reads == nil || cfg.StoreObject == nil:
		return nil, errors.New("envoyload: the audit run needs its reads and an object store")
	case cfg.MarkerPrefix == "":
		return nil, errors.New("envoyload: the audit run needs a marker prefix")
	}
	if cfg.Clock == nil {
		cfg.Clock = auditWallClock{}
	}
	if cfg.ReadinessBound <= 0 {
		cfg.ReadinessBound = 30 * time.Second
	}
	if cfg.QuietBound <= 0 {
		cfg.QuietBound = 30 * time.Second
	}
	if cfg.DrainBound <= 0 {
		cfg.DrainBound = 90 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Second
	}
	e := &AuditEngine{cfg: cfg, clock: cfg.Clock, noJS: map[string]bool{}, servers: map[string]*auditServerState{}}
	for _, account := range cfg.NoJetStreamAccounts {
		e.noJS[account] = true
	}
	for _, name := range cfg.Servers {
		if name == "" || e.servers[name] != nil {
			return nil, fmt.Errorf("envoyload: the audit run names the server %q twice or empty", name)
		}
		e.servers[name] = &auditServerState{name: name, activity: make(chan struct{}, 1), markerCh: make(chan struct{})}
		e.order = append(e.order, name)
	}
	return e, nil
}

// Attach takes conn as its server's one audit connection.
func (e *AuditEngine) Attach(conn AuditConn) error {
	state := conn.State()
	s := e.servers[state.Server]
	if s == nil {
		return fmt.Errorf("envoyload: an audit connection to %s, which the run lacks", state.Server)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s.conn != nil {
		return fmt.Errorf("envoyload: server %s already has its audit connection", state.Server)
	}
	s.conn, s.lastDropAt = conn, e.clock.Now()
	return nil
}

func (e *AuditEngine) failLocked(kind, detail string) {
	e.failures = append(e.failures, FailureRecord{Kind: kind, Detail: detail})
}

func (e *AuditEngine) fail(kind, detail string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failLocked(kind, detail)
}

func (e *AuditEngine) connOf(server string) AuditConn {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.servers[server].conn
}

func (e *AuditEngine) sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-e.clock.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Receive takes one message of server's connection: a marker, or an advisory, which the tally
// takes only when it names that server, through the hold of the receive path.
func (e *AuditEngine) Receive(server, subject string, data []byte) {
	s := e.servers[server]
	if s == nil {
		return
	}
	receivedAt := e.clock.Now()
	adv, err := ParseAuditAdvisory(subject, data, e.cfg.MarkerPrefix, e.noJS)
	if err != nil && !errors.Is(err, ErrUnknownAPISubject) {
		e.mu.Lock()
		s.unparsed++
		if s.unparsedDetail == "" {
			s.unparsedDetail = err.Error()
		}
		e.mu.Unlock()
		return
	}
	if name, ok := e.cfg.ClientUsers[adv.ClientUser]; ok {
		adv.ClientBucket, adv.UnnamedOtherKind = name, false
	}
	adv.ResponseRaw = ""
	if adv.IsMarker {
		e.enqueue(s, auditQueued{adv: adv, releaseAt: receivedAt})
		return
	}
	if adv.Server != server {
		s.foreign.Add(1)
		return
	}
	s.qmu.Lock()
	s.seq++
	seq := s.seq
	s.qmu.Unlock()
	hold := auditHoldDelay(adv, server, seq)
	e.enqueue(s, auditQueued{adv: adv, seq: seq, releaseAt: receivedAt.Add(hold), held: hold > 0})
}

// enqueue hands item to the tally in its connection's order: at once when nothing is held, else
// behind every held message, each taken at its release.
func (e *AuditEngine) enqueue(s *auditServerState, item auditQueued) {
	s.qmu.Lock()
	if !s.dispatching && !item.held {
		s.qmu.Unlock()
		e.take(s, item)
		return
	}
	s.queue = append(s.queue, item)
	if !s.dispatching {
		s.dispatching = true
		go e.dispatch(s)
	}
	s.qmu.Unlock()
}

func (e *AuditEngine) dispatch(s *auditServerState) {
	for {
		s.qmu.Lock()
		if len(s.queue) == 0 {
			s.dispatching = false
			s.qmu.Unlock()
			return
		}
		item := s.queue[0]
		s.queue[0] = auditQueued{}
		s.queue = s.queue[1:]
		s.qmu.Unlock()
		if wait := item.releaseAt.Sub(e.clock.Now()); wait > 0 {
			<-e.clock.After(wait)
		}
		e.take(s, item)
	}
}

func (e *AuditEngine) take(s *auditServerState, item auditQueued) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if item.adv.IsMarker {
		if s.markerToken == "" || item.adv.MarkerToken != s.markerToken || s.markerAt != nil {
			s.otherMarkers++
			return
		}
		at := e.clock.Now()
		s.markerAt, s.closed = &at, true
		close(s.markerCh)
		return
	}
	if s.closed {
		s.late++
		return
	}
	if !auditIncludeAdvisory(item.seq, item.adv) {
		s.leftOut++
		return
	}
	s.taken++
	select {
	case s.activity <- struct{}{}:
	default:
	}
	s.place(auditEntryOf(item.adv))
}

// auditEntryOf is adv as the tally counts it.
func auditEntryOf(adv AuditAdvisory) auditEntry {
	return auditEntry{
		at: adv.Timestamp, subject: adv.Subject, op: adv.Operation, client: adv.ClientBucket, kind: adv.ClientKind,
		account: adv.Account, noJS: adv.NoJS, next: adv.ExcludedFromCount, unnamed: adv.UnnamedOtherKind,
	}
}

// ObserveDrops records server's subscription's dropped count so far, with the client's error if
// one came. Each rise, and each slow-consumer error, fails every step that overlaps the time since
// the previous observation; no dropped advisory is counted.
func (e *AuditEngine) ObserveDrops(server string, dropped int64, err error) {
	s := e.servers[server]
	if s == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	at := e.clock.Now()
	if dropped > s.lastDropped || err != nil {
		s.drops = append(s.drops, auditDropWindow{from: s.lastDropAt, to: at, dropped: max(dropped-s.lastDropped, 0), err: err})
		s.lastDropped = max(dropped, s.lastDropped)
	}
	s.lastDropAt = at
}

// Disconnected records server's connection's disconnect, which fails every step from it on and,
// before its marker, the run's tally.
func (e *AuditEngine) Disconnected(server string, err error) {
	s := e.servers[server]
	if s == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s.disconnectedAt != nil {
		return
	}
	at := e.clock.Now()
	s.disconnectedAt = &at
	if s.markerAt != nil {
		return
	}
	detail := fmt.Sprintf("the audit connection to %s disconnected at %s, before its marker", server, at.Format(time.RFC3339Nano))
	if err != nil {
		detail += ": " + err.Error()
	}
	e.failLocked(auditFailDisconnected, detail)
}

// timedRead is one read of server's, stored under audit/<server>/<name> before parse reads it.
func (e *AuditEngine) timedRead(ctx context.Context, server, name string, fetch func(context.Context) ([]byte, error), parse func([]byte) error) TimedRead {
	r := TimedRead{StartedAt: e.clock.Now(), Path: name}
	raw, err := fetch(ctx)
	if err == nil && len(bytes.TrimSpace(raw)) == 0 {
		err = errors.New("the read is empty")
	}
	if err == nil {
		var object ObjectRef
		if object, err = e.cfg.StoreObject(ctx, "audit/"+server+"/"+name, raw); err == nil {
			r.Object = &object
		}
	}
	if err == nil {
		err = parse(raw)
	}
	r.finish(e.clock.Now(), err)
	return r
}

// readVarz reads server's /varz as a point of the tally.
func (e *AuditEngine) readVarz(ctx context.Context, server, name string) (AuditVarzPoint, error) {
	var snap VarzSnapshot
	read := e.timedRead(ctx, server, name, func(ctx context.Context) ([]byte, error) { return e.cfg.Reads.Varz(ctx, server) }, func(raw []byte) error {
		v, err := ParseVarz(raw)
		if err != nil {
			return err
		}
		if v.ServerName != server {
			return fmt.Errorf("/varz of %s was answered by %s", server, v.ServerName)
		}
		snap = v
		return nil
	})
	if read.Error != nil {
		return AuditVarzPoint{Read: &read}, fmt.Errorf("server %s's /varz: %s", server, *read.Error)
	}
	return auditVarzPoint(snap, &read), nil
}

func auditVarzPoint(v VarzSnapshot, read *TimedRead) AuditVarzPoint {
	p := AuditVarzPoint{Now: v.Now, APITotal: int64(v.JetStream.Stats.API.Total), Read: read}
	if v.JetStream.Stats.API.InflightPresent {
		inflight := int64(v.JetStream.Stats.API.Inflight)
		p.APIInflight = &inflight
	}
	return p
}

func auditQuiet(p AuditVarzPoint) bool { return p.APIInflight == nil || *p.APIInflight == 0 }

func auditSubszLists(snap SubszSnapshot, clientID uint64) bool {
	return slices.ContainsFunc(snap.Subscriptions, func(s SubszEntry) bool { return s.Account == auditAccount && s.CID == clientID })
}

// CheckReadiness reads each server's /subsz of each account until every answer lists that
// server's audit connection, polling within the readiness bound. The last read of each
// server and account is the record's readiness.
func (e *AuditEngine) CheckReadiness(ctx context.Context) error {
	states := map[string]AuditConnState{}
	for _, name := range e.order {
		conn := e.connOf(name)
		if conn == nil {
			err := fmt.Errorf("envoyload: server %s has no audit connection to list", name)
			e.fail(auditFailReadiness, err.Error())
			return err
		}
		states[name] = conn.State()
	}
	deadline := e.clock.Now().Add(e.cfg.ReadinessBound)
	for attempt := 1; ; attempt++ {
		var records []AuditReadinessRecord
		ready := true
		for _, name := range e.order {
			state := states[name]
			for _, account := range e.cfg.Accounts {
				listed := false
				read := e.timedRead(ctx, name, fmt.Sprintf("subsz-%s-%d.json", account, attempt),
					func(ctx context.Context) ([]byte, error) { return e.cfg.Reads.Subsz(ctx, name, account) },
					func(raw []byte) error {
						snap, err := ParseSubsz(raw)
						if err != nil {
							return err
						}
						if snap.ServerID != state.ServerID {
							return fmt.Errorf("/subsz of %s was answered by server id %s, not %s", name, snap.ServerID, state.ServerID)
						}
						listed = auditSubszLists(snap, state.ClientID)
						return nil
					})
				records = append(records, AuditReadinessRecord{Server: name, Account: account, Listed: listed, Read: read})
				ready = ready && listed && read.Error == nil
			}
		}
		e.mu.Lock()
		e.readiness = records
		e.ready = ready
		e.mu.Unlock()
		if ready {
			return nil
		}
		if !e.clock.Now().Before(deadline) {
			err := fmt.Errorf("envoyload: /subsz did not list every audit connection within %v", e.cfg.ReadinessBound)
			e.fail(auditFailReadiness, err.Error())
			return err
		}
		if err := e.sleep(ctx, e.cfg.PollInterval); err != nil {
			e.fail(auditFailReadiness, err.Error())
			return err
		}
	}
}

// RecordQuietPoint takes each server's first /varz read, before any program that makes JetStream
// API calls starts: it polls within the quiet bound until api.inflight is absent or 0. A
// first read before readiness fails the tally.
func (e *AuditEngine) RecordQuietPoint(ctx context.Context) error {
	e.mu.Lock()
	if e.quietDone {
		e.mu.Unlock()
		return errors.New("envoyload: the audit run already has its quiet point")
	}
	if !e.ready {
		e.failLocked(auditFailReadiness, "the first /varz read came before /subsz of each account listed each server's audit connection")
	}
	e.mu.Unlock()
	deadline := e.clock.Now().Add(e.cfg.QuietBound)
	points := map[string]AuditVarzPoint{}
	var errs []error
	for _, name := range e.order {
		for attempt := 1; ; attempt++ {
			p, err := e.readVarz(ctx, name, fmt.Sprintf("quiet-%d.json", attempt))
			if err == nil {
				points[name] = p
				if auditQuiet(p) {
					break
				}
				err = fmt.Errorf("server %s's /varz shows api.inflight %d", name, *p.APIInflight)
			}
			if !e.clock.Now().Before(deadline) || ctx.Err() != nil {
				e.fail(auditFailQuiet, err.Error())
				errs = append(errs, err)
				break
			}
			_ = e.sleep(ctx, e.cfg.PollInterval)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, name := range e.order {
		p, ok := points[name]
		if !ok {
			continue
		}
		s := e.servers[name]
		s.quiet = &p
		if _, err := s.addBound(p, false); err != nil {
			errs = append(errs, err)
		}
	}
	e.quietDone, e.lastBoundaryAt = true, e.clock.Now()
	return errors.Join(errs...)
}

// CloseStep ends a step: each server's /varz read is the step's second read, and the first
// read of the next. The step's tally is the advisories between each server's two reads by now.
func (e *AuditEngine) CloseStep(ctx context.Context, phase string, index int) error {
	e.mu.Lock()
	if !e.quietDone || e.drainStarted {
		e.mu.Unlock()
		return fmt.Errorf("envoyload: step %s/%d closes outside the steps of the audit run", phase, index)
	}
	st := &auditStep{phase: phase, index: index, start: e.lastBoundaryAt}
	e.steps = append(e.steps, st)
	e.mu.Unlock()
	for _, name := range e.order {
		if conn := e.connOf(name); conn != nil {
			e.ObserveDrops(name, conn.State().Dropped, nil)
		}
	}
	var errs []error
	for _, name := range e.order {
		p, err := e.readVarz(ctx, name, fmt.Sprintf("step-%s-%d.json", phase, index))
		e.mu.Lock()
		s := e.servers[name]
		k := -1
		if err == nil {
			k, err = s.addBound(p, false)
		}
		if err != nil {
			st.failures = append(st.failures, FailureRecord{Kind: auditFailRead, Detail: err.Error()})
			errs = append(errs, err)
		}
		s.windowOf = append(s.windowOf, k)
		e.mu.Unlock()
	}
	e.mu.Lock()
	st.end = e.clock.Now()
	e.lastBoundaryAt = st.end
	e.mu.Unlock()
	return errors.Join(errs...)
}

// DrainAndClose ends the audit run in the common finalization order of shutdown. It then drains
// each server until api.inflight is absent or 0 and api.total is equal at two reads 10 seconds
// apart, within the drain bound. The system account's VARZ answer is its last read. The marker
// sent through its audit connection, and no other event, closes its tally. ctx bounds the whole
// operation. It closes the connections and stores the tally by whole subject.
func (e *AuditEngine) DrainAndClose(ctx context.Context, shutdown AuditShutdown) error {
	e.mu.Lock()
	if e.drainStarted || !e.quietDone {
		e.mu.Unlock()
		return errors.New("envoyload: the audit run drains once, after its quiet point")
	}
	e.drainStarted = true
	e.mu.Unlock()
	var errs []error
	for _, phase := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"stop the producers and listeners", shutdown.StopProducers},
		{"collect each listener's Wait result, EOFs and flush", shutdown.AwaitListeners},
		{"stop the other observers that send JetStream API requests", shutdown.StopObservers},
	} {
		if phase.run == nil {
			continue
		}
		if err := phase.run(ctx); err != nil {
			err = fmt.Errorf("envoyload: the audit run's shutdown: %s: %w", phase.name, err)
			e.fail(auditFailShutdown, err.Error())
			errs = append(errs, err)
		}
	}
	e.drain(ctx)
	for _, name := range e.order {
		if err := e.systemRead(ctx, name); err != nil {
			errs = append(errs, err)
		}
	}
	for _, name := range e.order {
		if err := e.publishMarker(name); err != nil {
			errs = append(errs, err)
		}
	}
	for _, name := range e.order {
		if err := e.awaitMarker(ctx, name); err != nil {
			errs = append(errs, err)
		}
	}
	for _, name := range e.order {
		if conn := e.connOf(name); conn != nil {
			e.ObserveDrops(name, conn.State().Dropped, nil)
			if err := conn.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := e.storeSubjects(ctx); err != nil {
		errs = append(errs, err)
	}
	e.mu.Lock()
	e.drainDone = true
	e.mu.Unlock()
	return errors.Join(errs...)
}

func (e *AuditEngine) drain(ctx context.Context) {
	type state struct {
		prev, last *AuditVarzPoint
		done       bool
		reads      int
	}
	states := map[string]*state{}
	for _, name := range e.order {
		states[name] = &state{}
	}
	deadline := e.clock.Now().Add(e.cfg.DrainBound)
	for {
		pending := false
		for _, name := range e.order {
			st := states[name]
			if st.done {
				continue
			}
			st.reads++
			p, err := e.readVarz(ctx, name, fmt.Sprintf("drain-%d.json", st.reads))
			switch {
			case err != nil:
				st.prev = nil
			case !auditQuiet(p):
				st.prev, st.last = nil, &p
			case st.prev != nil && st.prev.APITotal == p.APITotal && p.Now.Sub(st.prev.Now) >= auditDrainGap:
				st.last, st.done = &p, true
			case st.prev != nil && st.prev.APITotal == p.APITotal:
				st.last = &p
			default:
				st.prev, st.last = &p, &p
			}
			pending = pending || !st.done
		}
		if !pending || !e.clock.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
		if e.sleep(ctx, auditDrainGap) != nil {
			break
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, name := range e.order {
		st, s := states[name], e.servers[name]
		reads := []AuditVarzPoint{}
		if st.prev != nil {
			reads = append(reads, *st.prev)
		}
		if st.last != nil && st.last != st.prev {
			reads = append(reads, *st.last)
		}
		s.drain.Server, s.drain.EqualReads, s.drain.TimedOut = name, reads, !st.done
		if !st.done {
			e.failLocked(auditFailDrain, fmt.Sprintf("server %s's api.inflight and api.total did not settle within %v", name, e.cfg.DrainBound))
		}
	}
}

// systemRead asks the system account for server's VARZ: its answer is the server's last read.
func (e *AuditEngine) systemRead(ctx context.Context, name string) error {
	conn := e.connOf(name)
	if conn == nil {
		err := fmt.Errorf("envoyload: server %s has no audit connection, so no server id to ask VARZ of", name)
		e.fail(auditFailSystemVarz, err.Error())
		return err
	}
	id := conn.State().ServerID
	requested := e.clock.Now()
	var data VarzSnapshot
	read := e.timedRead(ctx, name, "system-varz.json", func(ctx context.Context) ([]byte, error) { return e.cfg.Reads.SystemVarz(ctx, id) }, func(raw []byte) error {
		var answer struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			return err
		}
		v, err := ParseVarz(answer.Data)
		if err != nil {
			return err
		}
		if v.ServerID != id {
			return fmt.Errorf("the system account's VARZ of %s answered for server id %s", id, v.ServerID)
		}
		data = v
		return nil
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.servers[name]
	s.drain.Server = name
	s.drain.SystemVarz.RequestedAt = requested
	if read.Error != nil {
		err := fmt.Errorf("envoyload: server %s's system-account VARZ: %s", name, *read.Error)
		e.failLocked(auditFailSystemVarz, err.Error())
		return err
	}
	answered, now, total := *read.CompletedAt, data.Now, int64(data.JetStream.Stats.API.Total)
	s.drain.SystemVarz.AnsweredAt, s.drain.SystemVarz.Now, s.drain.SystemVarz.APITotal = &answered, &now, &total
	if _, err := s.addBound(auditVarzPoint(data, &read), true); err != nil {
		e.failLocked(auditFailSystemVarz, err.Error())
		return err
	}
	return nil
}

// publishMarker publishes server's marker through its audit connection.
func (e *AuditEngine) publishMarker(name string) error {
	conn := e.connOf(name)
	if conn == nil {
		return nil
	}
	token := e.cfg.MarkerPrefix + name
	payload, err := json.Marshal(map[string]string{"marker": token})
	if err != nil {
		return err
	}
	e.mu.Lock()
	s := e.servers[name]
	at := e.clock.Now()
	s.markerToken, s.drain.Marker.PublishedAt = token, &at
	e.mu.Unlock()
	if err := conn.PublishMarker(payload); err != nil {
		e.mu.Lock()
		defer e.mu.Unlock()
		s.drain.Marker.PublishedAt = nil
		err = fmt.Errorf("envoyload: server %s's marker: %w", name, err)
		e.failLocked(auditFailMarker, err.Error())
		return err
	}
	return nil
}

// awaitMarker waits for server's marker alone: silence does not close the tally, unless
// auditCloseOnSilenceTimeout says so, and then the marker's arrival is still recorded.
func (e *AuditEngine) awaitMarker(ctx context.Context, name string) error {
	e.mu.Lock()
	s := e.servers[name]
	published := s.drain.Marker.PublishedAt != nil
	e.mu.Unlock()
	if !published {
		return nil
	}
	silence := auditCloseOnSilenceTimeout()
	for {
		var timeout <-chan time.Time
		if silence > 0 {
			timeout = e.clock.After(silence)
		}
		select {
		case <-s.markerCh:
			return nil
		case <-s.activity:
		case <-timeout:
			e.mu.Lock()
			s.closed = true
			e.mu.Unlock()
			silence = 0
		case <-ctx.Done():
			err := fmt.Errorf("envoyload: server %s's subscription took no marker: %w", name, ctx.Err())
			e.fail(auditFailMarker, err.Error())
			return err
		}
	}
}

func (e *AuditEngine) storeSubjects(ctx context.Context) error {
	e.mu.Lock()
	counts, _, _, _ := e.wholeLocked()
	e.mu.Unlock()
	data, err := json.Marshal(counts.subjects)
	if err != nil {
		return err
	}
	ref, err := e.cfg.StoreObject(ctx, auditSubjectsObject, data)
	if err != nil {
		return fmt.Errorf("envoyload: %s: %w", auditSubjectsObject, err)
	}
	e.mu.Lock()
	e.subjects = ref
	e.mu.Unlock()
	return nil
}

// AuditVarzPoint is one /varz read of the tally: the server's now and api.total, api.inflight
// where the answer has it, and the read.
type AuditVarzPoint struct {
	Now         time.Time  `json:"now"`
	APITotal    int64      `json:"api_total"`
	APIInflight *int64     `json:"api_inflight"`
	Read        *TimedRead `json:"read,omitempty"`
}

// startedAt is when the point's read began, or the server's now where it keeps no read.
func (p AuditVarzPoint) startedAt() time.Time {
	if p.Read != nil {
		return p.Read.StartedAt
	}
	return p.Now
}

// readAt is when the point's read completed, or the server's now where it keeps no read.
func (p AuditVarzPoint) readAt() time.Time {
	if p.Read != nil && p.Read.CompletedAt != nil {
		return *p.Read.CompletedAt
	}
	return p.Now
}

// AuditPendingLimitsRecord is a subscription's pending limits.
type AuditPendingLimitsRecord struct {
	Msgs  int `json:"msgs"`
	Bytes int `json:"bytes"`
}

// AuditConnectionRecord is one audit connection (audit.connections).
type AuditConnectionRecord struct {
	Server             string                   `json:"server"`
	ServerID           string                   `json:"server_id"`
	ConnectedAt        time.Time                `json:"connected_at"`
	DisconnectedAt     *time.Time               `json:"disconnected_at"`
	Subscriptions      []string                 `json:"subscriptions"`
	PendingLimits      AuditPendingLimitsRecord `json:"pending_limits"`
	Dropped            int64                    `json:"dropped"`
	SlowConsumerEvents int64                    `json:"slow_consumer_events"`
}

// AuditReadinessRecord is one server's /subsz of one account (audit.readiness).
type AuditReadinessRecord struct {
	Server  string    `json:"server"`
	Account string    `json:"account"`
	Listed  bool      `json:"listed"`
	Read    TimedRead `json:"read"`
}

// AuditQuietRecord is one server's quiet-point read (audit.quiet_point).
type AuditQuietRecord struct {
	Server string `json:"server"`
	AuditVarzPoint
}

// AuditTally is a step's tally (results-v1.schema.json, audit_tally). UnknownClients lists the
// client names no program of the map uses and each unnamed client kind other than JetStream, as
// "(unnamed <kind>)"; UnnamedOtherKinds counts those unnamed advisories by kind, and
// UnknownSubjects the advisories whose subject no committed form matches. Observers names apart,
// by client name, the advisories of each connection the map files as an observer's
// (ProgramObserver): its setup and observation requests, which ByClient and every total count, as
// the servers count them, and which no measured program made.
type AuditTally struct {
	ByOperation         map[string]int64 `json:"by_operation"`
	ByClient            map[string]int64 `json:"by_client"`
	ByServer            map[string]int64 `json:"by_server"`
	ByAccount           map[string]int64 `json:"by_account"`
	NoClient            int64            `json:"no_client"`
	NoJetStreamAccounts map[string]int64 `json:"no_jetstream_accounts"`
	NextPulls           int64            `json:"next_pulls"`
	UnknownClients      []string         `json:"unknown_clients"`
	UnnamedOtherKinds   map[string]int64 `json:"unnamed_other_kinds"`
	UnknownSubjects     map[string]int64 `json:"unknown_subjects"`
	Observers           map[string]int64 `json:"observers"`
}

// AuditStepServer is one server's part of a step.
type AuditStepServer struct {
	Server        string         `json:"server"`
	First         AuditVarzPoint `json:"first"`
	Second        AuditVarzPoint `json:"second"`
	APITotalDelta int64          `json:"api_total_delta"`
	Advisories    int64          `json:"advisories"`
}

// AuditStepRecord is one step of the tally (audit.steps). A step passes with no failure.
type AuditStepRecord struct {
	Phase           string            `json:"phase"`
	Index           int               `json:"index"`
	Servers         []AuditStepServer `json:"servers"`
	Advisories      int64             `json:"advisories"`
	APITotalDelta   int64             `json:"api_total_delta"`
	DifferenceRatio *float64          `json:"difference_ratio"`
	MinimumMet      bool              `json:"minimum_met"`
	WithinTolerance bool              `json:"within_tolerance"`
	Tally           AuditTally        `json:"tally"`
	Failures        []FailureRecord   `json:"failures"`
}

// AuditSystemVarz is the system account's VARZ answer of a server.
type AuditSystemVarz struct {
	RequestedAt time.Time  `json:"requested_at"`
	AnsweredAt  *time.Time `json:"answered_at"`
	Now         *time.Time `json:"now"`
	APITotal    *int64     `json:"api_total"`
}

// AuditMarkerRecord is when a server's marker was published and taken.
type AuditMarkerRecord struct {
	PublishedAt *time.Time `json:"published_at"`
	ReceivedAt  *time.Time `json:"received_at"`
}

// AuditDrainRecord is one server's drain (audit.drain).
type AuditDrainRecord struct {
	Server     string            `json:"server"`
	EqualReads []AuditVarzPoint  `json:"equal_reads"`
	SystemVarz AuditSystemVarz   `json:"system_varz"`
	Marker     AuditMarkerRecord `json:"marker"`
	TimedOut   bool              `json:"timed_out"`
}

// AuditWholeRun is the whole run's comparison (audit.whole_run).
type AuditWholeRun struct {
	Advisories      int64    `json:"advisories"`
	APITotalDelta   int64    `json:"api_total_delta"`
	DifferenceRatio *float64 `json:"difference_ratio"`
	WithinTolerance bool     `json:"within_tolerance"`
}

// AuditRecord is the audit record of results.json (results-v1.schema.json, #/$defs/audit), which
// the judge's h-v-api-audit reads.
type AuditRecord struct {
	Connections []AuditConnectionRecord `json:"connections"`
	Readiness   []AuditReadinessRecord  `json:"readiness"`
	QuietPoint  []AuditQuietRecord      `json:"quiet_point"`
	Steps       []AuditStepRecord       `json:"steps"`
	Drain       []AuditDrainRecord      `json:"drain"`
	WholeRun    AuditWholeRun           `json:"whole_run"`
	Subjects    ObjectRef               `json:"subjects"`
}

// Record is the audit record as the tally holds it now; after DrainAndClose it is final.
func (e *AuditEngine) Record() AuditRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := AuditRecord{
		Connections: []AuditConnectionRecord{}, Readiness: append([]AuditReadinessRecord{}, e.readiness...),
		QuietPoint: []AuditQuietRecord{}, Steps: []AuditStepRecord{}, Drain: []AuditDrainRecord{}, Subjects: e.subjects,
	}
	for _, name := range e.order {
		s := e.servers[name]
		if s.conn != nil {
			st := s.conn.State()
			rec.Connections = append(rec.Connections, AuditConnectionRecord{
				Server: name, ServerID: st.ServerID, ConnectedAt: st.ConnectedAt, DisconnectedAt: st.DisconnectedAt,
				Subscriptions: nonNilSlice(st.Subscriptions), PendingLimits: AuditPendingLimitsRecord{Msgs: st.PendingMsgs, Bytes: st.PendingBytes},
				Dropped: st.Dropped, SlowConsumerEvents: st.SlowConsumerEvents,
			})
		}
		if s.quiet != nil {
			rec.QuietPoint = append(rec.QuietPoint, AuditQuietRecord{Server: name, AuditVarzPoint: *s.quiet})
		}
		if e.drainStarted {
			d := s.drain
			d.Server = name
			d.EqualReads = nonNilSlice(d.EqualReads)
			d.Marker.ReceivedAt = s.markerAt
			rec.Drain = append(rec.Drain, d)
		}
	}
	for i := range e.steps {
		rec.Steps = append(rec.Steps, e.stepRecordLocked(i))
	}
	counts, _, delta, problems := e.wholeLocked()
	ratio := auditRatio(counts.advisories, delta)
	rec.WholeRun = AuditWholeRun{
		Advisories: counts.advisories, APITotalDelta: delta, DifferenceRatio: ratio,
		WithinTolerance: len(problems) == 0 && ratio != nil && *ratio <= auditWholeRunTolerance,
	}
	return rec
}

func (e *AuditEngine) stepRecordLocked(i int) AuditStepRecord {
	st := e.steps[i]
	rec := AuditStepRecord{Phase: st.phase, Index: st.index, Servers: []AuditStepServer{}, Failures: append([]FailureRecord{}, st.failures...)}
	type row struct {
		name          string
		first, second AuditVarzPoint
		raw           int64
		counts        *auditCounts
	}
	var rows []row
	var total int64
	for _, name := range e.order {
		s := e.servers[name]
		k := -1
		if i < len(s.windowOf) {
			k = s.windowOf[i]
		}
		if k < 1 {
			rec.Failures = append(rec.Failures, FailureRecord{Kind: auditFailRead, Detail: fmt.Sprintf("server %s has no two /varz reads around the step", name)})
			continue
		}
		r := row{name: name, first: s.points[k-1], second: s.points[k], counts: s.tallies[k-1]}
		if r.raw = r.second.APITotal - r.first.APITotal; r.raw < 0 {
			rec.Failures = append(rec.Failures, FailureRecord{Kind: auditFailTotal, Detail: fmt.Sprintf("server %s's api.total fell from %d to %d", name, r.first.APITotal, r.second.APITotal)})
			r.raw = 0
		}
		total += r.raw
		rows = append(rows, r)
	}
	busiest := -1
	for j, r := range rows {
		if busiest < 0 || r.raw > rows[busiest].raw {
			busiest = j
		}
	}
	merged, byServer := newAuditCounts(), map[string]int64{}
	for j, r := range rows {
		isBusiest := j == busiest && total > 0 && 3*r.raw >= total
		delta := r.raw * int64(auditServerStepMultiplier(r.name, isBusiest, st.index))
		rec.Servers = append(rec.Servers, AuditStepServer{Server: r.name, First: r.first, Second: r.second, APITotalDelta: delta, Advisories: r.counts.advisories})
		rec.Advisories += r.counts.advisories
		rec.APITotalDelta += delta
		merged.merge(r.counts)
		byServer[r.name] = r.counts.advisories
	}
	rec.Tally = merged.tally(byServer, e.cfg.KnownClients)
	rec.checkTotals()
	fail := func(kind, format string, args ...any) {
		rec.Failures = append(rec.Failures, FailureRecord{Kind: kind, Detail: fmt.Sprintf(format, args...)})
	}
	if rec.Tally.NextPulls > 0 {
		fail(auditFailNextPull, "%d $JS.API.CONSUMER.MSG.NEXT. pulls in the tally", rec.Tally.NextPulls)
	}
	if len(rec.Tally.UnknownClients) > 0 {
		fail(auditFailUnknownClient, "client names no program uses: %v", rec.Tally.UnknownClients)
	}
	if len(rec.Tally.UnknownSubjects) > 0 {
		fail(auditFailUnknownSubject, "subjects no committed form matches: %v", slices.Sorted(maps.Keys(rec.Tally.UnknownSubjects)))
	}
	for _, name := range e.order {
		s := e.servers[name]
		for _, d := range s.drops {
			if auditOverlaps(d.from, d.to, st.start, st.end) {
				detail := fmt.Sprintf("the audit connection to %s dropped %d messages between %s and %s", name, d.dropped, d.from.Format(time.RFC3339Nano), d.to.Format(time.RFC3339Nano))
				if d.err != nil {
					detail += ": " + d.err.Error()
				}
				fail(auditFailDropped, "%s", detail)
			}
		}
		if s.disconnectedAt != nil && (st.end.IsZero() || s.disconnectedAt.Before(st.end)) {
			fail(auditFailDisconnected, "the audit connection to %s disconnected at %s", name, s.disconnectedAt.Format(time.RFC3339Nano))
		}
	}
	return rec
}

// checkTotals sets the step's difference ratio, whether it holds the minimum of advisories and
// whether its advisories equal its change of api.total within the step's tolerance, and records
// a failure for the minimum and for the tolerance where the step misses either.
func (r *AuditStepRecord) checkTotals() {
	r.DifferenceRatio = auditRatio(r.Advisories, r.APITotalDelta)
	r.MinimumMet = r.Advisories >= auditMinimumAdvisories
	r.WithinTolerance = r.DifferenceRatio != nil && *r.DifferenceRatio <= auditStepTolerance
	if !r.MinimumMet {
		r.Failures = append(r.Failures, FailureRecord{Kind: auditFailVolume, Detail: fmt.Sprintf("%d advisories, fewer than %d", r.Advisories, auditMinimumAdvisories)})
	}
	if !r.WithinTolerance {
		r.Failures = append(r.Failures, FailureRecord{Kind: auditFailTotal, Detail: fmt.Sprintf("%d advisories against %d calls of api.total, beyond 5%%", r.Advisories, r.APITotalDelta)})
	}
}

// wholeLocked is the whole run's tally, from each server's quiet point to its system-account
// answer: its counts, its advisories by server, the change of api.total, and what keeps it from
// holding.
func (e *AuditEngine) wholeLocked() (*auditCounts, map[string]int64, int64, []string) {
	counts, byServer := newAuditCounts(), map[string]int64{}
	var delta int64
	var problems []string
	for _, name := range e.order {
		s := e.servers[name]
		if s.quiet == nil || len(s.points) == 0 {
			problems = append(problems, fmt.Sprintf("server %s has no quiet-point read", name))
			continue
		}
		if !s.finalSet {
			problems = append(problems, fmt.Sprintf("server %s has no system-account answer", name))
		}
		server := newAuditCounts()
		for _, t := range s.tallies {
			server.merge(t)
		}
		counts.merge(server)
		byServer[name] = server.advisories
		d := s.points[len(s.points)-1].APITotal - s.points[0].APITotal
		if d < 0 {
			problems = append(problems, fmt.Sprintf("server %s's api.total fell across the run", name))
			d = 0
		}
		delta += d
	}
	return counts, byServer, delta, problems
}

// WholeRunTally is the tally of the whole run, from the quiet point to each server's last read.
func (e *AuditEngine) WholeRunTally() AuditTally {
	e.mu.Lock()
	defer e.mu.Unlock()
	counts, byServer, _, _ := e.wholeLocked()
	return counts.tally(byServer, e.cfg.KnownClients)
}

// Failures is every reason the run's tally fails: each step's, each connection's, the drain's,
// the marker's and the whole run's.
func (e *AuditEngine) Failures() []FailureRecord {
	rec := e.Record()
	e.mu.Lock()
	out := append([]FailureRecord{}, e.failures...)
	drainDone := e.drainDone
	_, _, _, problems := e.wholeLocked()
	for _, name := range e.order {
		s := e.servers[name]
		if s.conn == nil {
			out = append(out, FailureRecord{Kind: auditFailConnection, Detail: fmt.Sprintf("server %s has no audit connection", name)})
		}
		if s.unparsed > 0 {
			out = append(out, FailureRecord{Kind: auditFailUnparsed, Detail: fmt.Sprintf("the audit connection to %s took %d messages that do not read, the first: %s", name, s.unparsed, s.unparsedDetail)})
		}
	}
	e.mu.Unlock()
	for _, s := range rec.Steps {
		for _, f := range s.Failures {
			out = append(out, FailureRecord{Kind: f.Kind, Detail: fmt.Sprintf("step %s/%d: %s", s.Phase, s.Index, f.Detail)})
		}
	}
	for _, c := range rec.Connections {
		if !slices.Equal(c.Subscriptions, []string{">"}) {
			out = append(out, FailureRecord{Kind: auditFailSubscriptions, Detail: fmt.Sprintf("the audit connection to %s holds the subscriptions %v, not the one >", c.Server, c.Subscriptions)})
		}
		if c.Dropped > 0 || c.SlowConsumerEvents > 0 {
			out = append(out, FailureRecord{Kind: auditFailDropped, Detail: fmt.Sprintf("the audit connection to %s dropped %d messages with %d slow-consumer errors", c.Server, c.Dropped, c.SlowConsumerEvents)})
		}
	}
	for _, d := range rec.Drain {
		if drainDone && d.Marker.ReceivedAt == nil {
			out = append(out, FailureRecord{Kind: auditFailMarker, Detail: fmt.Sprintf("server %s's subscription took no marker", d.Server)})
		}
	}
	if drainDone {
		for _, p := range problems {
			out = append(out, FailureRecord{Kind: auditFailWholeRun, Detail: p})
		}
		if !rec.WholeRun.WithinTolerance {
			out = append(out, FailureRecord{Kind: auditFailWholeRun, Detail: fmt.Sprintf("the whole run's %d advisories against %d calls of api.total, beyond 1%%", rec.WholeRun.Advisories, rec.WholeRun.APITotalDelta)})
		}
	}
	return out
}

// auditConnCounts are what one connection's receive path did with its messages.
type auditConnCounts struct {
	Taken, Foreign, Late, LeftOut, Unparsed, OtherMarkers, Before, After int64
}

func (e *AuditEngine) connectionCounts(server string) auditConnCounts {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.servers[server]
	return auditConnCounts{Taken: s.taken, Foreign: s.foreign.Load(), Late: s.late, LeftOut: s.leftOut, Unparsed: s.unparsed, OtherMarkers: s.otherMarkers, Before: s.before, After: s.after}
}

// auditEntry is one advisory the tally took, as it counts it.
type auditEntry struct {
	at                                 time.Time
	subject, op, client, kind, account string
	noJS, next, unnamed                bool
}

// addBound adds a read of the server by now: the windows end at it, and the advisories waiting
// for it are placed. It returns the window it ends, or -1 for the first read. final is the system
// answer, past which nothing is placed.
func (s *auditServerState) addBound(p AuditVarzPoint, final bool) (int, error) {
	if n := len(s.bounds); n > 0 && !p.Now.After(s.bounds[n-1]) {
		return -1, fmt.Errorf("server %s's read at %s does not follow its read at %s", s.name, p.Now.Format(time.RFC3339Nano), s.bounds[n-1].Format(time.RFC3339Nano))
	}
	s.bounds, s.points = append(s.bounds, p.Now), append(s.points, p)
	k := len(s.bounds) - 1
	if k > 0 {
		s.tallies = append(s.tallies, newAuditCounts())
	}
	s.finalSet = final
	pending := s.pending
	s.pending = nil
	for _, entry := range pending {
		s.place(entry)
	}
	if k == 0 {
		return -1, nil
	}
	return k, nil
}

// place files an advisory under the window its timestamp lies in.
func (s *auditServerState) place(entry auditEntry) {
	if len(s.bounds) == 0 {
		s.pending = append(s.pending, entry)
		return
	}
	if !entry.at.After(s.bounds[0]) {
		s.before++
		return
	}
	if k := sort.Search(len(s.bounds), func(i int) bool { return !s.bounds[i].Before(entry.at) }); k < len(s.bounds) {
		s.tallies[k-1].add(entry)
		return
	}
	if s.finalSet {
		s.after++
		return
	}
	s.pending = append(s.pending, entry)
}

// auditCounts are the counts of a window, a step or the whole run.
type auditCounts struct {
	advisories, noClient, nextPulls                                  int64
	byOperation, byClient, byAccount, noJS, unnamed, unknownSubjects map[string]int64
	subjects                                                         map[string]int64
}

func newAuditCounts() *auditCounts {
	return &auditCounts{
		byOperation: map[string]int64{}, byClient: map[string]int64{}, byAccount: map[string]int64{}, noJS: map[string]int64{},
		unnamed: map[string]int64{}, unknownSubjects: map[string]int64{}, subjects: map[string]int64{},
	}
}

func (c *auditCounts) add(e auditEntry) {
	c.subjects[e.subject]++
	switch {
	case e.noJS && !auditCountNoJSInTotal():
		c.noJS[e.account]++
		return
	case e.next:
		c.nextPulls++
		return
	}
	c.advisories++
	if e.op == "" {
		c.unknownSubjects[e.subject]++
	} else {
		c.byOperation[e.op]++
	}
	c.byAccount[e.account]++
	switch {
	case e.client == auditNoClient:
		c.noClient++
	case e.unnamed:
		c.unnamed[e.kind]++
	default:
		c.byClient[e.client]++
	}
}

func (c *auditCounts) merge(o *auditCounts) {
	c.advisories += o.advisories
	c.noClient += o.noClient
	c.nextPulls += o.nextPulls
	for _, pair := range []struct{ to, from map[string]int64 }{
		{c.byOperation, o.byOperation}, {c.byClient, o.byClient}, {c.byAccount, o.byAccount}, {c.noJS, o.noJS},
		{c.unnamed, o.unnamed}, {c.unknownSubjects, o.unknownSubjects}, {c.subjects, o.subjects},
	} {
		for k, v := range pair.from {
			pair.to[k] += v
		}
	}
}

// auditUnnamedClient is how UnknownClients names an unnamed client of a kind other than JetStream.
func auditUnnamedClient(kind string) string {
	if kind == "" {
		return "(unnamed, no kind)"
	}
	return "(unnamed " + kind + ")"
}

func (c *auditCounts) tally(byServer map[string]int64, known map[string]string) AuditTally {
	t := AuditTally{
		ByOperation: maps.Clone(c.byOperation), ByClient: maps.Clone(c.byClient), ByServer: maps.Clone(byServer), ByAccount: maps.Clone(c.byAccount),
		NoClient: c.noClient, NoJetStreamAccounts: maps.Clone(c.noJS), NextPulls: c.nextPulls, UnknownClients: []string{},
		UnnamedOtherKinds: maps.Clone(c.unnamed), UnknownSubjects: maps.Clone(c.unknownSubjects), Observers: map[string]int64{},
	}
	for name, n := range c.byClient {
		kind, ok := known[name]
		switch {
		case !ok:
			t.UnknownClients = append(t.UnknownClients, name)
		case kind == ProgramObserver:
			t.Observers[name] = n
		}
	}
	for kind := range c.unnamed {
		t.UnknownClients = append(t.UnknownClients, auditUnnamedClient(kind))
	}
	slices.Sort(t.UnknownClients)
	return t
}

// auditOverlaps is whether (from, to] meets (start, end]; a zero end is a step still running.
func auditOverlaps(from, to, start, end time.Time) bool {
	return to.After(start) && (end.IsZero() || from.Before(end))
}

// auditRatio is |advisories - delta| relative to delta; nil where delta is 0 and advisories are
// not, which no tolerance holds.
func auditRatio(advisories, delta int64) *float64 {
	if delta == 0 {
		if advisories == 0 {
			r := 0.0
			return &r
		}
		return nil
	}
	r := math.Abs(float64(advisories-delta)) / float64(delta)
	return &r
}
