package storeaudit_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
)

var moduleRoot = filepath.Join("..", "..")

const (
	authAccount = "AUTH"
	hubAccount  = "HUB"
	sysAccount  = "$SYS"
)

type cluster struct {
	*processhub.Hub
	name         string
	began, ready time.Time
	mu           sync.Mutex
	accounts     []*runAccount
	sysSeed      string
}

type runAccount struct {
	name, seed, public string
	used               bool
}

const electionBound = 12 * time.Second

func startCluster(t testing.TB, name string, runs int) *cluster {
	t.Helper()
	c := &cluster{name: name, began: time.Now()}
	keys := testnats.NewCalloutKeys(t)
	hubSeed, hubKey := testnats.User(t)
	sysSeed, sysKey := testnats.User(t)
	c.sysSeed = sysSeed
	statics := []string{keys.ServicePublic, hubKey, sysKey}
	everything := `permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } }`
	accounts := []string{
		fmt.Sprintf(`  %q {
    users = [ { nkey: %q, permissions: { publish: { allow: ["$SYS._INBOX.>"] }, subscribe: { allow: ["$SYS.REQ.USER.AUTH"] } } } ]
  }`, authAccount, keys.ServicePublic),
		fmt.Sprintf("  %q {\n    jetstream: enabled\n    users = [ { nkey: %q, %s } ]\n  }", hubAccount, hubKey, everything),
		fmt.Sprintf("  %q {\n    users = [ { nkey: %q, %s } ]\n  }", sysAccount, sysKey, everything),
	}
	for i := range runs {
		seed, public := testnats.User(t)
		name := fmt.Sprintf("RUN%02d", i+1)
		c.accounts = append(c.accounts, &runAccount{name: name, seed: seed, public: public})
		statics = append(statics, public)
		accounts = append(accounts, fmt.Sprintf("  %q {\n    jetstream: enabled\n    users = [ { nkey: %q, %s } ]\n  }", name, public, everything))
	}
	quoted := make([]string, len(statics))
	for i, key := range statics {
		quoted[i] = fmt.Sprintf("%q", key)
	}
	authorization := fmt.Sprintf(`accounts {
%s
}
trace: true
max_traced_msg_len: 1
max_closed_clients: 100000
authorization {
  timeout: %d
  auth_callout {
    issuer: %q
    account: %q
    auth_users: [ %s ]
    xkey: %q
  }
}
`, strings.Join(accounts, "\n"), testnats.CalloutAuthTimeout, keys.IssuerPublic, authAccount, strings.Join(quoted, ", "), keys.XKeyPublic)
	c.Hub = processhub.Start(t, processhub.Config{
		Binaries:      processhub.FindBinaries(t, moduleRoot),
		Name:          name,
		Keys:          keys,
		Authorization: authorization,
		AdminSeed:     hubSeed,
		ElectionBound: electionBound,
	})
	c.ready = time.Now()
	return c
}

func (c *cluster) requireProductionLimits(t testing.TB, acc *runAccount) {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	msg, err := conn.Request("$JS.API.INFO", nil, 30*time.Second)
	if err != nil {
		t.Fatalf("read %s's JetStream account info: %v", acc.name, err)
	}
	var info struct {
		Limits map[string]any `json:"limits"`
	}
	if err := json.Unmarshal(msg.Data, &info); err != nil || len(info.Limits) == 0 {
		t.Fatalf("%s's JetStream account info %s: %v", acc.name, msg.Data, err)
	}
	for limit, value := range info.Limits {
		if limit == "max_bytes_required" {
			if value != false {
				t.Fatalf("%s's JetStream requires max_bytes on each stream, which production's account does not: %s", acc.name, msg.Data)
			}
			continue
		}
		if value != float64(-1) {
			t.Fatalf("%s's JetStream limit %s is %v, where production's account has none (-1): %s", acc.name, limit, value, msg.Data)
		}
	}
}

func (c *cluster) account(t testing.TB) *runAccount {
	t.Helper()
	c.mu.Lock()
	var acc *runAccount
	following := false
	for _, a := range c.accounts {
		switch {
		case acc == nil && !a.used:
			a.used, acc = true, a
		case !a.used:
			following = true
		}
	}
	c.mu.Unlock()
	if acc == nil {
		t.Fatalf("the cluster holds %d run accounts, and every one has a run", len(c.accounts))
	}
	c.requireProductionLimits(t, acc)
	marks := c.outputMarks()
	var reserved map[string]uint64
	if following {
		reserved = c.reservedStorage(t)
	}
	t.Cleanup(func() {
		if t.Failed() {
			for i, member := range c.Members {
				out := member.Output.String()
				t.Logf("the last %d lines of member n%d's output since %s's run took its account:\n%s", memberLogLines, i+1, acc.name, lastLines(out[min(marks[i], len(out)):], memberLogLines))
			}
		}
		if following {
			c.clearAccount(t, acc, reserved)
		}
	})
	return acc
}

const memberLogLines = 50000

func (c *cluster) reservedStorage(t testing.TB) map[string]uint64 {
	t.Helper()
	reserved := map[string]uint64{}
	for i := range c.Monitors {
		var info struct {
			ID       string `json:"server_id"`
			Reserved uint64 `json:"reserved_storage"`
		}
		if err := c.Monitor(i, "/jsz", &info); err != nil {
			t.Fatalf("read n%d's /jsz: %v", i+1, err)
		}
		reserved[info.ID] = info.Reserved
	}
	return reserved
}

func (c *cluster) clearAccount(t testing.TB, acc *runAccount, before map[string]uint64) {
	t.Helper()
	sys, err := testnats.ConnectSeed(t, c.URLs[0], c.sysSeed, nats.Name("storeaudit system"))
	if err != nil {
		t.Fatalf("connect to n1 as the system user: %v", err)
	}
	defer sys.Close()
	statsz := make(chan *nats.Msg, 1<<10)
	if _, err := sys.ChanSubscribe("$SYS.SERVER.*.STATSZ", statsz); err != nil {
		t.Fatalf("subscribe the members' STATSZ: %v", err)
	}
	if err := sys.Flush(); err != nil {
		t.Fatal(err)
	}
	waiting := map[string]bool{}
	for id, reserved := range c.reservedStorage(t) {
		if reserved > before[id] {
			waiting[id] = true
		}
	}
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range listNames(t, conn, "$JS.API.STREAM.NAMES", 30*time.Second) {
		if err := js.DeleteStream(name); err != nil {
			t.Errorf("delete %s's stream %s: %v", acc.name, name, err)
		}
	}
	testwait.Until(t, "a STATSZ without "+acc.name+"'s reserve from each member that held it", func() ([]string, bool) {
		for read := false; !read; {
			select {
			case msg := <-statsz:
				var stats struct {
					Server struct {
						ID string `json:"id"`
					} `json:"server"`
					Stats struct {
						JetStream *struct {
							Stats *struct {
								Reserved uint64 `json:"reserved_storage"`
							} `json:"stats"`
						} `json:"jetstream"`
					} `json:"statsz"`
				}
				if err := json.Unmarshal(msg.Data, &stats); err == nil && stats.Stats.JetStream != nil && stats.Stats.JetStream.Stats != nil &&
					stats.Stats.JetStream.Stats.Reserved <= before[stats.Server.ID] {
					delete(waiting, stats.Server.ID)
				}
			default:
				read = true
			}
		}
		return slices.Sorted(maps.Keys(waiting)), len(waiting) == 0
	})
}

func (c *cluster) admin(t testing.TB, acc *runAccount, i int) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, c.URLs[i], acc.seed, nats.Name(adminName(acc)), nats.CustomInboxPrefix(targetInbox))
	if err != nil {
		t.Fatalf("connect to n%d as %s's admin: %v", i+1, acc.name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func adminName(acc *runAccount) string { return "storeaudit admin " + acc.name }

const targetInbox = "_INBOX_storeaudit"

type connection struct {
	CID     uint64    `json:"cid"`
	Name    string    `json:"name"`
	User    string    `json:"authorized_user"`
	Account string    `json:"account"`
	Start   time.Time `json:"start"`
	Server  string    `json:"-"`
}

func (c *cluster) connections(t testing.TB, since time.Time) []connection {
	t.Helper()
	var all []connection
	for i := range c.Monitors {
		var page struct {
			Connections []connection `json:"connections"`
		}
		if err := c.Monitor(i, "/connz?auth=true&state=all&limit=100000", &page); err != nil {
			t.Fatalf("read n%d's /connz: %v", i+1, err)
		}
		for _, conn := range page.Connections {
			if !conn.Start.Before(since) {
				conn.Server = fmt.Sprintf("n%d", i+1)
				all = append(all, conn)
			}
		}
	}
	return all
}

func (c *cluster) kick(t testing.TB, account, user string) []string {
	t.Helper()
	var kicked []string
	for i := range c.Monitors {
		var varz struct {
			ID string `json:"server_id"`
		}
		if err := c.Monitor(i, "/varz", &varz); err != nil {
			t.Fatalf("read n%d's /varz: %v", i+1, err)
		}
		var page struct {
			Connections []connection `json:"connections"`
		}
		if err := c.Monitor(i, "/connz?auth=true&acc="+url.QueryEscape(account)+"&limit=100000", &page); err != nil {
			t.Fatalf("read n%d's /connz of %s: %v", i+1, account, err)
		}
		var conns []connection
		for _, conn := range page.Connections {
			if conn.User == user {
				conns = append(conns, conn)
			}
		}
		if len(conns) == 0 {
			continue
		}
		sys, err := testnats.ConnectSeed(t, c.URLs[i], c.sysSeed, nats.Name("storeaudit system"))
		if err != nil {
			t.Fatalf("connect to n%d as the system user: %v", i+1, err)
		}
		for _, conn := range conns {
			body, _ := json.Marshal(map[string]uint64{"cid": conn.CID})
			msg, err := sys.Request(fmt.Sprintf("$SYS.REQ.SERVER.%s.KICK", varz.ID), body, 5*time.Second)
			if err != nil {
				sys.Close()
				t.Fatalf("kick connection %d on n%d: %v", conn.CID, i+1, err)
			}
			t.Logf("$ kick %s's connection %d (%q) on n%d: %s", user, conn.CID, conn.Name, i+1, msg.Data)
			kicked = append(kicked, conn.Name)
		}
		sys.Close()
	}
	return kicked
}

func (c *cluster) violations(marks []int, acc *runAccount) []string {
	admin := `"` + acc.name + "/nkey:" + acc.public + `"`
	var lines []string
	for i, member := range c.Members {
		out := member.Output.String()
		if marks[i] <= len(out) {
			out = out[marks[i]:]
		}
		for line := range strings.Lines(out) {
			if strings.Contains(line, "Publish Violation") && strings.Contains(line, `"`+acc.name+`/`) && !strings.Contains(line, admin) {
				lines = append(lines, fmt.Sprintf("n%d: %s", i+1, strings.TrimSpace(line)))
			}
		}
	}
	return lines
}

func (c *cluster) outputMarks() []int {
	marks := make([]int, len(c.Members))
	for i, member := range c.Members {
		marks[i] = len(member.Output.String())
	}
	return marks
}

type listening struct {
	since    time.Time
	conn     *nats.Conn
	events   *capture
	requests *capture
	outbox   *outboxCapture
	drains   chan *nats.Msg
}

func drainSubject(acc *runAccount) string { return "storeaudit.drained." + acc.name }

func (c *cluster) drained(t testing.TB, l *listening, acc *runAccount) {
	t.Helper()
	marks := c.outputMarks()
	for i := range c.Members {
		conn := c.admin(t, acc, i)
		if err := conn.Publish(fmt.Sprintf("%s.n%d", drainSubject(acc), i+1), nil); err != nil {
			t.Fatalf("publish the drain's sentinel on n%d: %v", i+1, err)
		}
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}
	received := map[string]bool{}
	testwait.Until(t, "the drain sentinels of "+acc.name+" in the admin's channel and each member's output", func() ([]string, bool) {
		for taken := false; !taken; {
			select {
			case msg := <-l.drains:
				received[msg.Subject] = true
			default:
				taken = true
			}
		}
		var waiting []string
		for i, member := range c.Members {
			subject := fmt.Sprintf("%s.n%d", drainSubject(acc), i+1)
			if !received[subject] {
				waiting = append(waiting, subject+" in the admin's channel")
			}
			if out := member.Output.String(); marks[i] > len(out) || !strings.Contains(out[marks[i]:], "[PUB "+subject+" ") {
				waiting = append(waiting, fmt.Sprintf("%s in n%d's output", subject, i+1))
			}
		}
		return waiting, len(waiting) == 0
	})
	handled := make(chan struct{})
	if err := l.conn.Barrier(func() { close(handled) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the outbox handler's barrier on "+acc.name, handled)
}

type capture struct {
	messages chan *nats.Msg
}

func (cp *capture) all() []*nats.Msg {
	var msgs []*nats.Msg
	for {
		select {
		case msg := <-cp.messages:
			msgs = append(msgs, msg)
		default:
			return msgs
		}
	}
}

const outboxSubjects = "notifications.dispatch.>"

type outboxCapture struct {
	mu     sync.Mutex
	events []watchedEvent
}

type watchedEvent struct {
	subject string
	at      time.Time
}

func (o *outboxCapture) add(msg *nats.Msg) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, watchedEvent{subject: msg.Subject, at: time.Now()})
}

func (o *outboxCapture) all() []watchedEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

func (c *cluster) subscribe(t testing.TB, acc *runAccount) *listening {
	t.Helper()
	conn := c.admin(t, acc, 0)
	l := &listening{since: time.Now(), conn: conn, events: &capture{messages: make(chan *nats.Msg, 1<<16)}, requests: &capture{messages: make(chan *nats.Msg, 1<<16)},
		outbox: &outboxCapture{}, drains: make(chan *nats.Msg, len(c.Members))}
	for subject, into := range map[string]chan *nats.Msg{"$JS.EVENT.ADVISORY.API": l.events.messages, "$JS.API.STREAM.>": l.requests.messages, drainSubject(acc) + ".*": l.drains} {
		if _, err := conn.ChanSubscribe(subject, into); err != nil {
			t.Fatalf("subscribe %s in %s: %v", subject, acc.name, err)
		}
	}
	if _, err := conn.Subscribe(outboxSubjects, l.outbox.add); err != nil {
		t.Fatalf("subscribe %s in %s: %v", outboxSubjects, acc.name, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return l
}

func (c *cluster) listen(t testing.TB, acc *runAccount) *listening {
	t.Helper()
	l := c.subscribe(t, acc)
	drains := drainSubject(acc) + ".*"
	testwait.Until(t, "the admin's subscriptions of "+acc.name+" on each member", func() (string, bool) {
		for i := range c.Monitors {
			if i == 0 {
				for _, subject := range []string{"$JS.EVENT.ADVISORY.API", "$JS.API.STREAM.INFO.X", drainSubject(acc) + ".n1"} {
					var info struct {
						Total int `json:"total"`
					}
					if err := c.Monitor(i, "/subsz?subs=1&acc="+url.QueryEscape(acc.name)+"&test="+url.QueryEscape(subject), &info); err != nil || info.Total < 1 {
						return fmt.Sprintf("n1's interest in %s: %+v, %v", subject, info, err), false
					}
				}
				continue
			}
			routed, err := c.RoutedIn(i, acc.name)
			if err != nil || !routed["$JS.EVENT.ADVISORY.API"] || !routed["$JS.API.STREAM.>"] || !routed[drains] {
				return fmt.Sprintf("n%d's routed interest in %s: %v, %v", i+1, acc.name, slices.Sorted(maps.Keys(routed)), err), false
			}
		}
		return "", true
	})
	return l
}

func (c *cluster) typedStreamsOf(t testing.TB, acc *runAccount) map[string]nats.StreamConfig {
	t.Helper()
	streams := map[string]nats.StreamConfig{}
	for name, raw := range c.streamsOf(t, acc) {
		var cfg nats.StreamConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("read %s's configuration: %v: %s", name, err, raw)
		}
		streams[name] = cfg
	}
	return streams
}

func (c *cluster) streamsOf(t testing.TB, acc *runAccount) map[string]json.RawMessage {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	var streams map[string]json.RawMessage
	testwait.Until(t, "a stream list of "+acc.name+" that names no stream missing", func() ([]string, bool) {
		infos, missing := listAll[struct {
			Config json.RawMessage `json:"config"`
		}](t, conn, "$JS.API.STREAM.LIST", 30*time.Second)
		streams = map[string]json.RawMessage{}
		for _, info := range infos {
			var named struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(info.Config, &named); err != nil {
				t.Fatalf("read a stream's name: %v: %s", err, info.Config)
			}
			streams[named.Name] = info.Config
		}
		return missing, len(missing) == 0
	})
	return streams
}

func streamNames(t testing.TB, conn *nats.Conn) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, name := range listNames(t, conn, "$JS.API.STREAM.NAMES", 30*time.Second) {
		names[name] = true
	}
	return names
}

const namesPoll = 250 * time.Millisecond

func unled(t testing.TB, conn *nats.Conn, stores []string) []string {
	t.Helper()
	names := streamNames(t, conn)
	var waiting []string
	for _, store := range stores {
		if !names[store] {
			waiting = append(waiting, store+" (unnamed)")
		}
	}
	if len(waiting) > 0 {
		return waiting
	}
	for _, store := range stores {
		msg, err := conn.Request("$JS.API.STREAM.INFO."+store, nil, 10*time.Second)
		if err != nil {
			waiting = append(waiting, fmt.Sprintf("%s (%v)", store, err))
			continue
		}
		var info struct {
			Cluster *nats.ClusterInfo `json:"cluster"`
			Error   *nats.APIError    `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &info); err != nil || info.Error != nil || info.Cluster == nil || info.Cluster.Leader == "" {
			waiting = append(waiting, fmt.Sprintf("%s (no leader: %s)", store, msg.Data))
		}
	}
	return waiting
}

func (c *cluster) consumersOf(t testing.TB, acc *runAccount) []string {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	var names []string
	for _, stream := range listNames(t, conn, "$JS.API.STREAM.NAMES", 30*time.Second) {
		for _, consumer := range listNames(t, conn, "$JS.API.CONSUMER.NAMES."+stream, 30*time.Second) {
			names = append(names, stream+"/"+consumer)
		}
	}
	slices.Sort(names)
	return names
}

type listPage[T any] struct {
	Total     int            `json:"total"`
	Limit     int            `json:"limit"`
	Error     *nats.APIError `json:"error"`
	Streams   []T            `json:"streams"`
	Consumers []T            `json:"consumers"`
	Missing   []string       `json:"missing"`
}

func listAll[T any](t testing.TB, conn *nats.Conn, subject string, wait time.Duration) ([]T, []string) {
	t.Helper()
	var all []T
	var missing []string
	for offset := 0; ; {
		msg, err := conn.Request(subject, fmt.Appendf(nil, `{"offset":%d}`, offset), wait)
		if err != nil {
			t.Fatalf("request %s from offset %d: %v", subject, offset, err)
		}
		var page listPage[T]
		if err := json.Unmarshal(msg.Data, &page); err != nil {
			t.Fatalf("read the answer to %s from offset %d: %v: %s", subject, offset, err, msg.Data)
		}
		if page.Error != nil {
			t.Fatalf("%s from offset %d: %v (error code %d)", subject, offset, page.Error, page.Error.ErrorCode)
		}
		items := append(page.Streams, page.Consumers...)
		want := page.Total - offset
		if page.Limit > 0 {
			want = min(want, page.Limit)
		}
		if len(items)+len(page.Missing) < want {
			t.Fatalf("%s from offset %d answered %d of %d (total %d, missing %v)", subject, offset, len(items), want, page.Total, page.Missing)
		}
		all = append(all, items...)
		missing = append(missing, page.Missing...)
		offset += want
		if offset >= page.Total {
			return all, missing
		}
	}
}

func listNames(t testing.TB, conn *nats.Conn, subject string, wait time.Duration) []string {
	t.Helper()
	names, _ := listAll[string](t, conn, subject, wait)
	return names
}

func (c *cluster) startCallout(t testing.TB, acc *runAccount, tokens, grants string, entries []string) {
	t.Helper()
	args := []string{"-account", acc.name, "-services", strings.Join(entries, " "), "-service-tokens", tokens}
	if grants != "" {
		args = append(args, "-service-grants", grants)
	}
	if err := c.StartCallout(t, args...); err != nil {
		t.Fatalf("start the calloutd of %s: %v", acc.name, err)
	}
	t.Cleanup(func() {
		p := c.Callout()
		if p == nil {
			return
		}
		select {
		case <-p.Exited:
		default:
			c.StopCallout(t)
		}
	})
}
