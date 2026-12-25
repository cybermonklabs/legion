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

// moduleRoot is packages/envoy, relative to this package: its directory under go test, and the
// runfiles' copy of it, which //packages/envoy:go_tree fills, under Bazel.
var moduleRoot = filepath.Join("..", "..")

// The accounts of the process's cluster beside $G: the callout service's, the cluster's own admin's
// (for the hub's wait on its members), the system account, whose user drives a reconnect and reads
// the members' STATSZ, and one JetStream account for each run.
const (
	authAccount = "AUTH"
	hubAccount  = "HUB"
	sysAccount  = "$SYS"
)

// cluster is one three-server cluster of the process (processhub), by its name, with one JetStream
// account for each run it holds: each with a static admin of its own, who fills the account and
// subscribes its audit events and stream requests, and nothing else of any other run.
type cluster struct {
	*processhub.Hub
	name         string
	began, ready time.Time
	mu           sync.Mutex
	accounts     []*runAccount
	sysSeed      string
}

// runAccount is one run's account and its admin's seed and public key, the user of the target's own
// connections in that account.
type runAccount struct {
	name, seed, public string
	used               bool
}

// electionBound is how long the process's cluster waits for its first meta leader once its members
// are ready, before it starts afresh, once (processhub.Config): a start elects in under a second, or
// after raft's election timeout of 4 to 9 s where its first campaign is lost, and this bound holds
// one such timeout, so that a target with a fresh start still ends within its 60 s.
const electionBound = 12 * time.Second

// startCluster starts a cluster of the process, named name, with runs accounts, and keeps when its
// start began and when it was ready.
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
	accounts = append(accounts, fmt.Sprintf("  %q {\n    jetstream: enabled\n  }", fmt.Sprintf("RUN%02d", runs+1)))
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

// requireProductionLimits fails t unless acc's JetStream has the limits of production's account.
// Production's hub declares no account (infra/core's Authorization.Render writes no accounts block),
// so its clients' $G takes JetStream with no account limit, each of which $JS.API.INFO answers as -1;
// a run account declared with `jetstream: enabled` and nothing else answers the same.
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

// account is a run account no run has taken yet, which t's run takes once it holds production's
// limits. When t ends, the last memberLogLines lines of each member's output since the take are
// logged where t failed, and, where another account waits for a run, the account's stores are
// deleted, which that run's need room for (clearAccount); the cluster's last account keeps them,
// as no run follows.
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

// memberLogLines bounds the member's output a failed run logs: a run that waits until its test's
// deadline traces far more, and Bazel's server runs out of memory printing such a log.
const memberLogLines = 50000

// reservedStorage is each member's file-store reserve for the declared sizes of the streams it
// holds, by its server id, from its /jsz.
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

// clearAccount deletes each stream of acc, then waits until each member whose reserve stood above
// before, its reserve when acc's run took the account, has sent a STATSZ that holds it at or below
// that: a member's STATSZ is how the meta leader learns its reserve, and the leader places no copy
// of a store on a member whose reserve it holds too high for it, so the next run's stores fit where
// acc's did.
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

// admin connects to member i as acc's admin, its replies under targetInbox.
func (c *cluster) admin(t testing.TB, acc *runAccount, i int) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, c.URLs[i], acc.seed, nats.Name(adminName(acc)), nats.CustomInboxPrefix(targetInbox))
	if err != nil {
		t.Fatalf("connect to n%d as %s's admin: %v", i+1, acc.name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// adminName is the connection name of acc's admin: the target's own user in that account.
func adminName(acc *runAccount) string { return "storeaudit admin " + acc.name }

// targetInbox is the prefix of the reply inboxes of the target's own connections in a run's
// account, its admin's and `envoy-infra buckets create`'s, on which no grant the release renders for
// a process the variable switches may subscribe (TestNoProcessMaySubscribeOnTheTargetsInboxes). So
// a stream request whose reply has it is the target's own, and no process's, and the request
// subscriber leaves it out.
const targetInbox = "_INBOX_storeaudit"

// connection is one connection of a member's /connz, with the fields the account read keeps.
type connection struct {
	CID     uint64    `json:"cid"`
	Name    string    `json:"name"`
	User    string    `json:"authorized_user"`
	Account string    `json:"account"`
	Start   time.Time `json:"start"`
	Server  string    `json:"-"`
}

// connections is every connection of every account the members hold, open or closed, opened at or
// after since (/connz with auth=true and state=all).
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

// kick drops each open connection whose user is user on each member, as a broken link drops it,
// through the system account's kick request ($SYS.REQ.SERVER.<id>.KICK): the client reconnects.
// It answers the name of each connection it dropped.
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

// violations are the lines of the members' output after the offsets marks gives that report a
// publish permissions violation by a client of acc's account other than its admin, whose user the
// target's own connections share (nats-server's client.go pubPermissionViolation, whose line names
// the client's account and user).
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

// outputMarks are the lengths of the members' output now, from which violations reads.
func (c *cluster) outputMarks() []int {
	marks := make([]int, len(c.Members))
	for i, member := range c.Members {
		marks[i] = len(member.Output.String())
	}
	return marks
}

// listening is the admin's subscriptions of a run: the account's audit events and its stream
// requests, each message as it came, the messages of Dispatch's outbox subjects, each with the time
// it came, and the sentinels of the run's drain (cluster.drained). since is when the subscriptions
// began, after the run's fill and its makers had ended.
type listening struct {
	since    time.Time
	conn     *nats.Conn
	events   *capture
	requests *capture
	outbox   *outboxCapture
	drains   chan *nats.Msg
}

// drainSubject is the subject under which acc's admin sends a run's drain sentinels, one for each
// member: "<drainSubject>.n<member>".
func drainSubject(acc *runAccount) string { return "storeaudit.drained." + acc.name }

// drained waits until what each member took before the run's end has reached l's subscriptions
// and the members' output: as acc's admin on each member it publishes a sentinel, which that member
// traces and routes to l's connection after all it took before it, and waits for each in l's
// channel, into which the connection puts each message in the order it came, and in that member's
// output; then for the outbox's handler to have taken each message before them (nats.Conn.Barrier).
// It waits for no audit event: a server sends one only after it answers a request, and the request
// subscriber holds each request as its member took it.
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

// capture keeps the messages of one subscription.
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

// outboxSubjects are the subjects Dispatch's outbox publishes an event of Dispatch's own on
// (outbox.OwnerSubjects).
const outboxSubjects = "notifications.dispatch.>"

// outboxCapture keeps each message of the outbox's subjects with the time the admin received it.
type outboxCapture struct {
	mu     sync.Mutex
	events []watchedEvent
}

// watchedEvent is one message of the outbox's subjects, with the time the admin received it.
type watchedEvent struct {
	subject string
	at      time.Time
}

func (o *outboxCapture) add(msg *nats.Msg) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, watchedEvent{subject: msg.Subject, at: time.Now()})
}

// all are the outbox's messages, in the order the admin received them.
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

// listen subscribes acc's admin to its audit events, its stream requests, the outbox's subjects and
// its drain sentinels, and returns once all but the outbox's are present on each member: a server
// sends no audit event while it has no subscriber, and a member a process reaches holds the
// subscription or a route's interest in it.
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

// streamsOf is each stream of acc with its configuration as the server answers it, each key whole,
// as its admin reads them: nats.go's StreamConfig drops each key it does not know, such as
// allow_atomic and allow_batched. A stream just made or given more copies has no leader for a
// moment, and a cluster's stream list names it missing then, so the list is read again until it
// names none.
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

// streamNames are the names of the streams of conn's account, an admin's connection, as the meta
// leader holds them ($JS.API.STREAM.NAMES). A stream list asks each stream's leader for its state
// and waits for each, so a wait that polls one while stores are being made adds a request for every
// stream to the members making them; a names request asks no stream's leader.
func streamNames(t testing.TB, conn *nats.Conn) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, name := range listNames(t, conn, "$JS.API.STREAM.NAMES", 30*time.Second) {
		names[name] = true
	}
	return names
}

// namesPoll is how often a wait on the stream names of an account asks again.
const namesPoll = 250 * time.Millisecond

// unled are the stores of stores that conn's account, an admin's connection, does not yet name
// (streamNames), or whose $JS.API.STREAM.INFO answers with no leader: the meta leader names a
// stream once it assigns it, before the stream has a leader, and a process that opens a store with
// none waits out its request and reads the store as missing. It asks each store's leader once all
// are named.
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

// consumersOf is each consumer of each stream of acc, as "<stream>/<consumer>", sorted.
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

// listPage is one answer of a JetStream API names or list request: its paging, its error, the
// streams or consumers it holds, and, of a stream or consumer list, each one whose leader did not
// answer the server in time, which the page leaves out or holds with no state.
type listPage[T any] struct {
	Total     int            `json:"total"`
	Limit     int            `json:"limit"`
	Error     *nats.APIError `json:"error"`
	Streams   []T            `json:"streams"`
	Consumers []T            `json:"consumers"`
	Missing   []string       `json:"missing"`
}

// listAll pages through subject, a JetStream API names or list request, over conn, an admin's
// connection (cluster.admin), whose requests the run's sources leave out (readWrites). It answers
// the items of every page, and each stream or consumer a page of a list names as missing. It fails
// t on an error the server answers, an answer that does not come within wait, and a short page:
// one whose items and missing ones are fewer than the rest of the total, up to the page's limit.
// nats.go's channel listers end a list at a failed page with no error, so a failed list reads as a
// shorter one.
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

// listNames is listAll of a names request, whose answer names none missing.
func listNames(t testing.TB, conn *nats.Conn, subject string, wait time.Duration) []string {
	t.Helper()
	names, _ := listAll[string](t, conn, subject, wait)
	return names
}

// startCallout starts the calloutd of a run, or of its makers, which places each service entries
// lists in acc, with the grants of the directory grants names where it names one (calloutd
// -service-grants) and the release's grants where it is "". A calloutd still running when t ends is
// stopped then, so the next test's starts on the process's cluster.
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
