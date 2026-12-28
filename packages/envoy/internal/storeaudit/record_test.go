package storeaudit_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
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
	ProgramSHA256 string            `json:"program_sha256"`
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

func readOutput(out string, served int, messages []string) ([]naming, map[string]int) {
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
		offset += len(line)
		if message, ok := attribute(strings.TrimSpace(line), "msg"); ok && slices.Contains(messages, message) {
			logged[message]++
		}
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
	Hub      string   `json:"hub"`
	Lacks    string   `json:"lacks,omitempty"`
	Unset    bool     `json:"variable_unset,omitempty"`
	Reduced  bool     `json:"reduced_grant,omitempty"`
	Window   span     `json:"window"`
	Problems []string `json:"problems"`
	Unnamed  []string `json:"unnamed"`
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
		"process": p.name, "asked": slices.Sorted(maps.Keys(asked)), "unnamed": unnamed, "durables": slices.Sorted(maps.Keys(durables)),
	})
	printJSON(t, "storeaudit report", map[string]any{"process": p.name, "floor": p.floor, "runs": outcomes})
}

func printJSON(t testing.TB, title string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the %s: %v", title, err)
	}
	t.Logf("%s %s", title, raw)
	keepOutput(t, strings.ReplaceAll(title, " ", "-")+".json", append(raw, '\n'))
}

func keepOutput(t testing.TB, name string, content []byte) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return
	}
	name = strings.NewReplacer("/", "_", " ", "-").Replace(t.Name() + "." + name)
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
		t.Errorf("keep %s: %v", name, err)
	}
}

func lastLines(out string, n int) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
