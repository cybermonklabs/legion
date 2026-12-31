package storeaudit_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats/processhub"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	hubFull    = "full"
	hubStart   = "start"
	hubMissing = "missing"

	sourceTrace       = "request trace"
	sourceAuditEvents = "audit events"
	sourceSubscriber  = "request subscriber"
	sourceViolations  = "permissions violations"

	streamRequests   = "$JS.API.STREAM."
	consumerRequests = "$JS.API.CONSUMER."
)

type span time.Duration

func (s span) String() string { return time.Duration(s).Round(time.Millisecond).String() }

func (s span) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

type request struct{ verb, store string }

func (r request) String() string { return strings.TrimSpace(r.verb + " " + r.store) }

func (r request) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

func (r request) writes() bool {
	return slices.Contains([]string{"CREATE", "UPDATE", "DELETE", "RESTORE"}, r.verb)
}

type write struct {
	Source   string  `json:"source"`
	Request  request `json:"request"`
	Evidence string  `json:"evidence"`
}

type naming struct {
	Store        string `json:"store"`
	Lines        int    `json:"lines"`
	AfterServing int    `json:"lines_after_serving"`
}

type connection struct {
	CID     uint64    `json:"cid"`
	Name    string    `json:"name"`
	User    string    `json:"authorized_user"`
	Account string    `json:"account"`
	Start   time.Time `json:"start"`
	Member  string    `json:"member"`
}

type sent struct {
	Event  string   `json:"event"`
	Steps  []string `json:"steps"`
	Failed string   `json:"failed,omitempty"`
}

type start struct {
	Began       time.Time      `json:"began"`
	Served      bool           `json:"served"`
	ServedAfter span           `json:"served_after"`
	RanOn       span           `json:"ran_on_after_serving"`
	Unready     []string       `json:"unready,omitempty"`
	Exited      bool           `json:"exited_by_itself"`
	ExitCode    int            `json:"exit_code"`
	Named       []naming       `json:"named_missing"`
	Logged      map[string]int `json:"logged"`
	Subscribed  []string       `json:"durables_with_a_subscriber"`
	Asked       map[string]int `json:"requests_by_store"`
	Writes      []write        `json:"writes"`
	Connections []connection   `json:"connections"`
}

type record struct {
	Account       string            `json:"account"`
	ServerSHA256  string            `json:"nats_server_sha256"`
	ProgramSHA256 string            `json:"program_sha256"`
	BuildTags     string            `json:"program_build_tags"`
	Settings      map[string]string `json:"settings"`
	Fill          []string          `json:"fill"`
	FillWrites    []write           `json:"fill_writes"`
	Held          []string          `json:"held"`
	Events        []sent            `json:"events"`
	Starts        []start           `json:"starts"`
	Faults        []string          `json:"rig_faults"`
	Took          span              `json:"took"`
}

func (r record) asked() []string {
	stores := map[string]bool{}
	for _, start := range r.Starts {
		for store := range start.Asked {
			stores[store] = true
		}
	}
	return slices.Sorted(maps.Keys(stores))
}

func (r record) counted() []string {
	return slices.DeleteFunc(r.asked(), func(store string) bool { return !slices.Contains(r.Held, store) })
}

func (s start) naming(store string) naming {
	if i := slices.IndexFunc(s.Named, func(n naming) bool { return n.Store == store }); i >= 0 {
		return s.Named[i]
	}
	return naming{Store: store}
}

func requestOf(subject string) (request, bool) {
	if rest, ok := strings.CutPrefix(subject, consumerRequests); ok {
		for _, verb := range []string{"INFO", "CREATE", "DURABLE.CREATE"} {
			if names, found := strings.CutPrefix(rest, verb+"."); found {
				store, _, _ := strings.Cut(names, ".")
				return request{verb: "CONSUMER." + verb, store: store}, storeName(store)
			}
		}
		return request{}, false
	}
	rest, ok := strings.CutPrefix(subject, streamRequests)
	if !ok {
		return request{}, false
	}
	if rest == "NAMES" || rest == "LIST" {
		return request{verb: rest}, true
	}
	for _, verb := range []string{"INFO", "CREATE", "UPDATE", "DELETE", "PURGE", "RESTORE", "MSG.GET", "MSG.DELETE"} {
		if store, found := strings.CutPrefix(rest, verb+"."); found {
			return request{verb: verb, store: store}, storeName(store)
		}
	}
	return request{}, false
}

func storeName(name string) bool { return name != "" && !strings.ContainsAny(name, ".*> \t\r\n") }

func tracedRequest(line string) (cid uint64, subject string, err error) {
	prefix, received, incoming := strings.Cut(line, " - <<- [")
	_, client, traced := strings.Cut(prefix, "[TRC] ")
	asks := strings.Contains(received, streamRequests) || strings.Contains(received, consumerRequests)
	if !incoming || !traced || !asks || client == "SYSTEM" || client == "JETSTREAM" || client == "ACCOUNT" {
		return 0, "", nil
	}
	for _, peer := range []string{" - rid:", " - gid:", " - lid:"} {
		if strings.Contains(client, peer) {
			return 0, "", nil
		}
	}
	command, closed := strings.CutSuffix(strings.TrimSpace(received), "]")
	fields := strings.Fields(command)
	_, id, identified := strings.Cut(client, " - cid:")
	id, _, _ = strings.Cut(id, " ")
	cid, err = strconv.ParseUint(id, 10, 64)
	switch {
	case !closed || !identified || err != nil || len(fields) < 2:
		return 0, "", fmt.Errorf("unparseable client request: %s", line)
	case fields[0] != "PUB" && fields[0] != "HPUB" || !strings.HasPrefix(fields[1], "$JS.API."):
		return 0, "", nil
	}
	return cid, fields[1], nil
}

func attribute(line, key string) (string, bool) {
	if strings.HasPrefix(line, "{") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			return "", false
		}
		value, ok := entry[key].(string)
		return value, ok
	}
	_, value, found := strings.Cut(" "+line, " "+key+"=")
	if !found {
		return "", false
	}
	if quoted, err := strconv.QuotedPrefix(value); err == nil {
		value, err = strconv.Unquote(quoted)
		return value, err == nil
	}
	value, _, _ = strings.Cut(strings.TrimSpace(value), " ")
	return value, true
}

func loggedMessage(line string) (string, bool) {
	if message, ok := attribute(line, "msg"); ok || !strings.HasPrefix(line, "{") {
		return message, ok
	}
	return attribute(line, "message")
}

func readOutput(out string, served, cut, answered int, p process) ([]naming, map[string]int) {
	named, logged := map[string]naming{}, map[string]int{}
	offset := 0
	for line := range strings.Lines(out) {
		for _, store := range missingStores(line) {
			n := named[store]
			n.Store, n.Lines = store, n.Lines+1
			if offset >= served {
				n.AfterServing++
			}
			named[store] = n
		}
		if message, ok := loggedMessage(strings.TrimSpace(line)); ok && (slices.Contains(p.success, message) || slices.Contains(p.refused, message) && (offset < cut || offset >= answered)) {
			logged[message]++
		}
		offset += len(line)
	}
	stores := make([]naming, 0, len(named))
	for _, store := range slices.Sorted(maps.Keys(named)) {
		stores = append(stores, named[store])
	}
	return stores, logged
}

type heard struct {
	asked       map[string]int
	writes      []write
	connections []connection
	faults      []string
}

func (h *heard) fault(format string, args ...any) {
	h.faults = append(h.faults, fmt.Sprintf(format, args...))
}

func (h *heard) request(source, subject, evidence string) {
	req, known := requestOf(subject)
	switch {
	case !known && strings.HasPrefix(subject, streamRequests):
		h.fault("the %s holds a request that the rig cannot read: %s (%s)", source, subject, evidence)
	case !known:
	default:
		if source == sourceTrace && req.store != "" {
			h.asked[req.store]++
		}
		if req.writes() {
			h.writes = append(h.writes, write{Source: source, Request: req, Evidence: evidence})
		}
	}
}

func (r *recorder) read(t testing.TB, user string) heard {
	t.Helper()
	r.drain(t)
	h := heard{asked: map[string]int{}}
	c := r.cluster
	connections := c.connections(t)
	h.readConnections(c, connections, user, r.since)
	outputs := c.outputSince(r.marks)
	h.readTrace(c, connections, outputs)
	for _, msg := range received(r.events) {
		h.readAuditEvent(c, msg, r.since)
	}
	for _, msg := range received(r.requests) {
		if !strings.HasPrefix(msg.Reply, rigInbox+".") {
			h.request(sourceSubscriber, msg.Subject, "reply "+msg.Reply)
		}
	}
	for _, line := range c.violations(outputs) {
		_, quoted, _ := strings.Cut(line, "Subject ")
		subject, err := strconv.Unquote(strings.TrimSpace(quoted))
		switch {
		case err == nil:
			h.request(sourceViolations, subject, line)
		case strings.Contains(line, streamRequests):
			h.fault("unparseable publish violation: %s", line)
		}
	}
	r.next()
	return h
}

func (h *heard) readAuditEvent(c *cluster, msg *nats.Msg, since time.Time) {
	var event struct {
		Time    time.Time `json:"timestamp"`
		Subject string    `json:"subject"`
		Server  string    `json:"server"`
		Client  struct {
			Name string `json:"name"`
			User string `json:"user"`
		} `json:"client"`
	}
	if err := json.Unmarshal(msg.Data, &event); err != nil {
		h.fault("unreadable audit event: %v: %s", err, msg.Data)
		return
	}
	if event.Client.User != c.admin.public && !event.Time.Before(since) {
		h.request(sourceAuditEvents, event.Subject, fmt.Sprintf("by %q on %s", event.Client.Name, event.Server))
	}
}

func (h *heard) readConnections(c *cluster, connections []connection, user string, since time.Time) {
	for _, conn := range connections {
		switch {
		case conn.Start.Before(since) || conn.User == c.admin.public:
		case conn.User == user:
			h.connections = append(h.connections, conn)
		case conn.Account == c.account:
			h.fault("connection %d on %s (%q, user %s) is neither the process's nor the rig's", conn.CID, conn.Member, conn.Name, conn.User)
		}
	}
}

func (h *heard) readTrace(c *cluster, connections []connection, outputs []string) {
	type client struct {
		member string
		cid    uint64
	}
	users := map[client]connection{}
	for _, conn := range connections {
		users[client{conn.Member, conn.CID}] = conn
	}
	for i, out := range outputs {
		member := memberName(i)
		for line := range strings.Lines(out) {
			cid, subject, err := tracedRequest(strings.TrimSpace(line))
			if err == nil && subject == "" {
				continue
			}
			conn, known := users[client{member, cid}]
			if err == nil && !known {
				err = errors.New("the server knows no connection of the client")
			}
			switch {
			case err != nil:
				h.fault("the request trace of %s: %v: %s", member, err, strings.TrimSpace(line))
			case conn.Account == c.account && conn.User != c.admin.public:
				h.request(sourceTrace, subject, fmt.Sprintf("%s client %d %q", member, cid, conn.Name))
			}
		}
	}
}

type outcome struct {
	Hub         string                `json:"hub"`
	Lacks       string                `json:"lacks,omitempty"`
	Unset       bool                  `json:"variable_unset,omitempty"`
	Reduced     bool                  `json:"reduced_grant,omitempty"`
	Window      span                  `json:"window"`
	Grant       natsgrant.Permissions `json:"grant"`
	GrantSource string                `json:"grant_source"`
	Problems    []string              `json:"problems"`
	Unnamed     []string              `json:"unnamed"`
	record
}

func (o outcome) label() string {
	parts := []string{o.Hub}
	if o.Lacks != "" {
		parts = append(parts, "without "+o.Lacks)
	}
	if o.Reduced {
		parts = append(parts, "under the reduced grant")
	}
	if o.Unset {
		parts = append(parts, "with the variable unset")
	}
	if o.BuildTags != "" {
		parts = append(parts, "on the build with "+o.BuildTags)
	}
	return strings.Join(parts, " ")
}

func printOutcomes(t testing.TB, p process, outcomes []outcome) {
	t.Helper()
	asked, durables, unnamed := map[string]bool{}, map[string]bool{}, map[string][]string{}
	for _, o := range outcomes {
		for _, store := range o.asked() {
			asked[store] = true
		}
		for _, start := range o.Starts {
			for _, durable := range start.Subscribed {
				durables[durable] = true
			}
		}
		if len(o.Unnamed) > 0 {
			unnamed[o.label()] = o.Unnamed
		}
	}
	printJSON(t, "storeaudit summary", map[string]any{
		"process": p.name, "asked": sortedNames(asked), "unnamed": unnamed, "durables": sortedNames(durables),
	})
	printJSON(t, "storeaudit report", map[string]any{"process": p.name, "floor": p.floor, "runs": outcomes})
}

func sortedNames(names map[string]bool) []string {
	sorted := slices.AppendSeq(make([]string, 0, len(names)), maps.Keys(names))
	slices.Sort(sorted)
	return sorted
}

func printJSON(t testing.TB, title string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the %s: %v", title, err)
	}
	t.Logf("%s %s", title, raw)
	processhub.KeepOutput(t, strings.ReplaceAll(title, " ", "-")+".json", append(raw, '\n'))
}

func TestAnAPISubjectNamesItsRequestAndStore(t *testing.T) {
	for _, row := range []struct {
		subject, want string
		known, writes bool
	}{
		{"$JS.API.STREAM.CREATE.S", "CREATE S", true, true},
		{"$JS.API.STREAM.UPDATE.S", "UPDATE S", true, true},
		{"$JS.API.STREAM.DELETE.S", "DELETE S", true, true},
		{"$JS.API.STREAM.RESTORE.S", "RESTORE S", true, true},
		{"$JS.API.STREAM.PURGE.S", "PURGE S", true, false},
		{"$JS.API.STREAM.INFO.KV_a", "INFO KV_a", true, false},
		{"$JS.API.STREAM.MSG.GET.S", "MSG.GET S", true, false},
		{"$JS.API.STREAM.MSG.DELETE.S", "MSG.DELETE S", true, false},
		{"$JS.API.STREAM.NAMES", "NAMES", true, false},
		{"$JS.API.STREAM.CREATE.", "", false, false},
		{"$JS.API.STREAM.CREATE.a.b", "", false, false},
		{"$JS.API.STREAM.SNAPSHOT.S", "", false, false},
		{"$JS.API.CONSUMER.INFO.S.d", "CONSUMER.INFO S", true, false},
		{"$JS.API.CONSUMER.CREATE.S", "CONSUMER.CREATE S", true, false},
		{"$JS.API.CONSUMER.CREATE.S.d.notifications.>", "CONSUMER.CREATE S", true, false},
		{"$JS.API.CONSUMER.DURABLE.CREATE.S.d", "CONSUMER.DURABLE.CREATE S", true, false},
		{"$JS.API.CONSUMER.MSG.NEXT.S.d", "", false, false},
		{"$JS.API.CONSUMER.DELETE.S.d", "", false, false},
		{"$JS.API.INFO", "", false, false},
	} {
		got, known := requestOf(row.subject)
		if known != row.known || known && (got.String() != row.want || got.writes() != row.writes) {
			t.Errorf("%s reads as %q (known %t, a write %t), want %q (%t, %t)", row.subject, got, known, got.writes(), row.want, row.known, row.writes)
		}
	}
}

func TestARequestIsHeardByItsSource(t *testing.T) {
	for _, row := range []struct {
		name, source, subject string
		asked                 map[string]int
		writes, faults        int
	}{
		{"a read in the trace", sourceTrace, streamRequests + "INFO.KV_a", map[string]int{"KV_a": 1}, 0, 0},
		{"the same read in the audit events", sourceAuditEvents, streamRequests + "INFO.KV_a", nil, 0, 0},
		{"the same read at the subscriber", sourceSubscriber, streamRequests + "INFO.KV_a", nil, 0, 0},
		{"a create in the trace", sourceTrace, streamRequests + "CREATE.KV_a", map[string]int{"KV_a": 1}, 1, 0},
		{"a create in the audit events", sourceAuditEvents, streamRequests + "CREATE.KV_a", nil, 1, 0},
		{"a create at the subscriber", sourceSubscriber, streamRequests + "CREATE.KV_a", nil, 1, 0},
		{"a create that the servers refused", sourceViolations, streamRequests + "CREATE.KV_a", nil, 1, 0},
		{"a list, which names no store", sourceTrace, streamRequests + "NAMES", nil, 0, 0},
		{"a stream request that the rig cannot read", sourceTrace, streamRequests + "LEADER.STEPDOWN.KV_a", nil, 0, 1},
		{"a consumer request that the rig does not count", sourceTrace, consumerRequests + "MSG.NEXT.KV_a.d", nil, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := heard{asked: map[string]int{}}
			h.request(row.source, row.subject, "")
			if !maps.Equal(h.asked, row.asked) || len(h.writes) != row.writes || len(h.faults) != row.faults {
				t.Fatalf("%s in the %s: asked %v, wrote %v, faults %q; want %v, %d and %d", row.subject, row.source, h.asked, h.writes, h.faults, row.asked, row.writes, row.faults)
			}
		})
	}
}

func TestATraceLineGivesTheClientsRequest(t *testing.T) {
	const at = "[1] 2026/12/23 01:00:00.000001 [TRC] "
	for _, row := range []struct {
		name, line, subject string
		cid                 uint64
		bad                 bool
	}{
		{"a publish", at + `127.0.0.1:40001 - cid:9 - "v:go:dispatch" - "RUN1/dispatch/machine" - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "$JS.API.STREAM.NAMES", 9, false},
		{"a publish with a header, over IPv6", at + `[::1]:40001 - cid:12 - <<- [HPUB $JS.API.STREAM.INFO.S _INBOX.x 12 14]`, "$JS.API.STREAM.INFO.S", 12, false},
		{"a consumer's read", at + `127.0.0.1:40001 - cid:9 - <<- [PUB $JS.API.CONSUMER.INFO.S.d _INBOX.x 0]`, "$JS.API.CONSUMER.INFO.S.d", 9, false},
		{"a route's forward", at + `127.0.0.1:40001 - rid:9 - <<- [RMSG RUN1 $JS.API.STREAM.NAMES 2]`, "", 0, false},
		{"the system's own", at + `SYSTEM - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", 0, false},
		{"an outgoing message", at + `127.0.0.1:40001 - cid:9 - ->> [MSG $JS.API.STREAM.NAMES 1 2]`, "", 0, false},
		{"a subscription", at + `127.0.0.1:40001 - cid:9 - <<- [SUB $JS.API.STREAM.> 1]`, "", 0, false},
		{"another subject", at + `127.0.0.1:40001 - cid:9 - <<- [PUB notifications.x 2]`, "", 0, false},
		{"a client with no id", at + `127.0.0.1:40001 - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", 0, true},
		{"a cut line", at + `127.0.0.1:40001 - cid:9 - <<- [PUB $JS.API.STREAM.NAM`, "", 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cid, subject, err := tracedRequest(row.line)
			if cid != row.cid || subject != row.subject || (err != nil) != row.bad {
				t.Fatalf("the line reads as %q of client %d, %v; want %q of %d, an error %t", subject, cid, err, row.subject, row.cid, row.bad)
			}
		})
	}
}

func TestAnOutputGivesEachStoreNamedAndEachWholeMessage(t *testing.T) {
	const failed = `{"time":"2026-12-25T02:31:55Z","severity":"WARNING","message":"sweep failed","error":"x"}` + "\n"
	named := `time=2026-12-25T02:31:51.1Z level=WARN msg="a pass failed" error="` + bus.MissingStore("KV_legion_agents", true, true, nil).Error() + "\"\n"
	before := named +
		`{"time":"2026-12-25T02:31:52Z","level":"INFO","msg":"opened"}` + "\n" +
		`time=2026-12-25T02:31:53Z level=INFO msg="swept got an answer that names no App budget"` + "\n"
	settling := named + `time=2026-12-25T02:31:54Z level=INFO msg=swept hooks=1` + "\n"
	p := process{success: []string{"opened", "swept"}, refused: []string{"sweep failed"}}
	for _, row := range []struct {
		name                             string
		starting, settled, during, after string
		failures                         int
	}{
		{"a failure while the rig sends its events", before, settling, failed, "", 0},
		{"a failure before the serving point", before + failed, settling, "", "", 1},
		{"a failure between the serving point and the events", before, settling + failed, "", "", 1},
		{"a failure after the events", before, settling, failed, failed, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			served := len(row.starting)
			cut := served + len(row.settled)
			stores, logged := readOutput(row.starting+row.settled+row.during+row.after, served, cut, cut+len(row.during), p)
			if want := []naming{{Store: "KV_legion_agents", Lines: 2, AfterServing: 1}}; !slices.Equal(stores, want) {
				t.Errorf("the output names %+v, want %+v", stores, want)
			}
			if logged["opened"] != 1 || logged["swept"] != 1 || logged["sweep failed"] != row.failures {
				t.Errorf("the output logs %v, want 1 opened, 1 swept and %d failures", logged, row.failures)
			}
		})
	}
}
