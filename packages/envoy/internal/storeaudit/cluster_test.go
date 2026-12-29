package storeaudit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(func() int { return cmdtest.Main(m) }))
}

const (
	authAccount = "AUTH"
	sysAccount  = "$SYS"
	rigInbox    = "_INBOX_storeaudit"
	apiWait     = 30 * time.Second
	poll        = 250 * time.Millisecond
)

var moduleRoot = filepath.Join("..", "..")

type user struct{ seed, public string }

type cluster struct {
	*processhub.Hub
	ctx           context.Context
	account       string
	server        string
	admin, system user
	fill          []string
	fillWrites    []write
}

func startHub(t testing.TB, binaries processhub.Binaries, runs int) []*cluster {
	t.Helper()
	const everything = `permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } }`
	keys := testnats.NewCalloutKeys(t)
	var system user
	system.seed, system.public = testnats.User(t)
	static := []string{keys.ServicePublic, system.public}
	var accounts strings.Builder
	clusters := make([]*cluster, runs)
	for i := range clusters {
		c := &cluster{account: fmt.Sprintf("RUN%d", i+1), system: system}
		c.admin.seed, c.admin.public = testnats.User(t)
		static = append(static, c.admin.public)
		fmt.Fprintf(&accounts, "  %q {\n    jetstream: enabled\n    users = [ { nkey: %q, %s } ]\n  }\n", c.account, c.admin.public, everything)
		clusters[i] = c
	}
	hub := processhub.Start(t, processhub.Config{
		Binaries: binaries,
		Name:     "storeaudit",
		Keys:     keys,
		Authorization: fmt.Sprintf(`accounts {
  %q {
    users = [ { nkey: %q, permissions: { publish: { allow: ["$SYS._INBOX.>"] }, subscribe: { allow: ["$SYS.REQ.USER.AUTH"] } } } ]
  }
%s  %q {
    users = [ { nkey: %q, %s } ]
  }
}
trace: true
max_traced_msg_len: 1
max_closed_clients: 100000
authorization {
  timeout: %d
  auth_callout {
    issuer: %q
    account: %q
    auth_users: [ "%s" ]
    xkey: %q
  }
}
`, authAccount, keys.ServicePublic, accounts.String(), sysAccount, system.public, everything,
			testnats.CalloutAuthTimeout, keys.IssuerPublic, authAccount, strings.Join(static, `", "`), keys.XKeyPublic),
		AdminSeed: clusters[0].admin.seed,
		FileStore: testnats.FileStoreLimit(runs) * testnats.LargeFileStoreLimit,
	})
	ctx, server := testwait.ReadingContext(t), sha256Of(t, binaries.Server)
	for _, c := range clusters {
		c.Hub, c.ctx, c.server = hub, ctx, server
	}
	return clusters
}

func memberName(i int) string { return fmt.Sprintf("n%d", i+1) }

func (c *cluster) connect(t testing.TB, i int) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, c.URLs[i], c.admin.seed, nats.Name("storeaudit admin"), nats.CustomInboxPrefix(rigInbox))
	if err != nil {
		t.Fatalf("connect to %s as the admin of %s: %v", memberName(i), c.account, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (c *cluster) jetStream(t testing.TB) nats.JetStreamContext {
	t.Helper()
	js, err := c.connect(t, 0).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	return js
}

var asks atomic.Int64

func ask[T any](t testing.TB, c *cluster, what string, send func(context.Context) (T, error)) T {
	t.Helper()
	losing := !strings.HasPrefix(what, "read $JS.API") || asks.Add(1)%25 == 0
	answer, err := testnats.ReadAgain(c.ctx, testnats.NewReadLimit(), func(ctx context.Context) (T, error) {
		got, err := send(ctx)
		if losing {
			losing = false
			t.Logf("the control lost the first answer of: %s (%v)", what, err)
			var none T
			return none, context.DeadlineExceeded
		}
		return got, err
	})
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return answer
}

func (c *cluster) readConnections(t testing.TB, i int, query string) []connection {
	t.Helper()
	var page struct {
		Connections []connection `json:"connections"`
	}
	if err := c.Monitor(i, "/connz?auth=true&limit=100000&"+query, &page); err != nil {
		t.Fatalf("read %s's /connz: %v", memberName(i), err)
	}
	for j := range page.Connections {
		page.Connections[j].Member = memberName(i)
	}
	return page.Connections
}

func (c *cluster) connections(t testing.TB) []connection {
	t.Helper()
	var all []connection
	for i := range c.Monitors {
		all = append(all, c.readConnections(t, i, "state=all")...)
	}
	return all
}

func (c *cluster) kick(t testing.TB, user string) []string {
	t.Helper()
	var kicked []string
	for i := range c.Monitors {
		var varz struct {
			ID string `json:"server_id"`
		}
		if err := c.Monitor(i, "/varz", &varz); err != nil {
			t.Fatalf("read %s's /varz: %v", memberName(i), err)
		}
		system, err := testnats.ConnectSeed(t, c.URLs[i], c.system.seed, nats.Name("storeaudit system"))
		if err != nil {
			t.Fatalf("connect to %s as the system user: %v", memberName(i), err)
		}
		t.Cleanup(system.Close)
		for _, conn := range c.readConnections(t, i, "acc="+c.account) {
			if conn.User != user {
				continue
			}
			if _, err := system.Request(fmt.Sprintf("$SYS.REQ.SERVER.%s.KICK", varz.ID), fmt.Appendf(nil, `{"cid":%d}`, conn.CID), apiWait); err != nil {
				t.Fatalf("kick connection %d on %s: %v", conn.CID, conn.Member, err)
			}
			kicked = append(kicked, conn.Name)
		}
	}
	return kicked
}

func (c *cluster) outputMarks() []int {
	marks := make([]int, len(c.Members))
	for i, member := range c.Members {
		marks[i] = len(member.Output.String())
	}
	return marks
}

func (c *cluster) outputSince(marks []int) []string {
	outputs := make([]string, len(c.Members))
	for i, member := range c.Members {
		outputs[i] = member.Output.String()[marks[i]:]
	}
	return outputs
}

func (c *cluster) violations(outputs []string) []string {
	admin := `"` + c.account + "/nkey:" + c.admin.public + `"`
	var lines []string
	for i, out := range outputs {
		for line := range strings.Lines(out) {
			if strings.Contains(line, "Publish Violation") && strings.Contains(line, `"`+c.account+`/`) && !strings.Contains(line, admin) {
				lines = append(lines, memberName(i)+": "+strings.TrimSpace(line))
			}
		}
	}
	return lines
}

const (
	auditEvents  = "$JS.EVENT.ADVISORY.API"
	drainSubject = "storeaudit.drained"
)

type recorder struct {
	cluster                  *cluster
	since                    time.Time
	marks                    []int
	events, requests, drains chan *nats.Msg
}

func (r *recorder) next() { r.since, r.marks = time.Now(), r.cluster.outputMarks() }

func received(from chan *nats.Msg) []*nats.Msg {
	var messages []*nats.Msg
	for {
		select {
		case msg := <-from:
			messages = append(messages, msg)
		default:
			return messages
		}
	}
}

func (c *cluster) listen(t testing.TB) *recorder {
	t.Helper()
	conn := c.connect(t, 0)
	r := &recorder{cluster: c, events: make(chan *nats.Msg, 1<<16), requests: make(chan *nats.Msg, 1<<16), drains: make(chan *nats.Msg, len(c.Members))}
	r.next()
	for subject, into := range map[string]chan *nats.Msg{auditEvents: r.events, streamRequests + ">": r.requests, drainSubject + ".*": r.drains} {
		if _, err := conn.ChanSubscribe(subject, into); err != nil {
			t.Fatalf("subscribe %s: %v", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the admin's subscriptions on each member", func() (string, bool) {
		for _, subject := range []string{auditEvents, streamRequests + "INFO.X", drainSubject + ".n1"} {
			var info struct {
				Total int `json:"total"`
			}
			if err := c.Monitor(0, "/subsz?subs=1&acc="+c.account+"&test="+url.QueryEscape(subject), &info); err != nil || info.Total < 1 {
				return fmt.Sprintf("n1's interest in %s: %+v, %v", subject, info, err), false
			}
		}
		for i := 1; i < len(c.Monitors); i++ {
			routed, err := c.RoutedIn(i, c.account)
			if err != nil || !routed[auditEvents] || !routed[streamRequests+">"] || !routed[drainSubject+".*"] {
				return fmt.Sprintf("%s's routed interest: %v, %v", memberName(i), slices.Sorted(maps.Keys(routed)), err), false
			}
		}
		return "", true
	})
	return r
}

func (r *recorder) drain(t testing.TB) {
	t.Helper()
	c, marks := r.cluster, r.cluster.outputMarks()
	for i := range c.Members {
		conn := c.connect(t, i)
		if err := conn.Publish(drainSubject+"."+memberName(i), nil); err != nil {
			t.Fatalf("publish the drain's sentinel on %s: %v", memberName(i), err)
		}
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	arrived := map[string]bool{}
	testwait.Until(t, "the drain's sentinels in the admin's channel and each member's output", func() ([]string, bool) {
		for _, msg := range received(r.drains) {
			arrived[msg.Subject] = true
		}
		var waiting []string
		for i, out := range c.outputSince(marks) {
			subject := drainSubject + "." + memberName(i)
			if !arrived[subject] || !strings.Contains(out, "[PUB "+subject+" ") {
				waiting = append(waiting, subject)
			}
		}
		return waiting, len(waiting) == 0
	})
}

func listAll[T any](t testing.TB, c *cluster, conn *nats.Conn, subject string) []T {
	t.Helper()
	type listed struct {
		Total     int            `json:"total"`
		Error     *nats.APIError `json:"error"`
		Streams   []T            `json:"streams"`
		Consumers []T            `json:"consumers"`
		Missing   []string       `json:"missing"`
	}
	var all []T
	for offset := 0; ; {
		page := ask(t, c, fmt.Sprintf("read %s from offset %d", subject, offset), func(ctx context.Context) (page listed, err error) {
			msg, err := conn.RequestWithContext(ctx, subject, fmt.Appendf(nil, `{"offset":%d}`, offset))
			if err == nil {
				err = json.Unmarshal(msg.Data, &page)
			}
			if err == nil && page.Error != nil {
				err = page.Error
			}
			return page, err
		})
		items := append(page.Streams, page.Consumers...)
		all = append(all, items...)
		answered := len(items) + len(page.Missing)
		offset += answered
		if offset >= page.Total {
			return all
		}
		if answered == 0 {
			t.Fatalf("%s from offset %d answered none of %d", subject, offset, page.Total)
		}
	}
}

func (c *cluster) stores(t testing.TB, conn *nats.Conn) []string {
	t.Helper()
	return slices.Sorted(slices.Values(listAll[string](t, c, conn, streamRequests+"NAMES")))
}

func (c *cluster) hasSubscriber(t testing.TB, conn *nats.Conn, d durable) bool {
	t.Helper()
	js, err := conn.JetStream(nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.ConsumerInfo(d.stream, d.name)
	return err == nil && (info.PushBound || info.NumWaiting > 0)
}

func (c *cluster) subscribed(t testing.TB, conn *nats.Conn, streams []string) []string {
	t.Helper()
	var durables []string
	for _, stream := range streams {
		for _, info := range listAll[nats.ConsumerInfo](t, c, conn, consumerRequests+"LIST."+stream) {
			if info.Config.Durable != "" && (info.PushBound || info.NumWaiting > 0) {
				durables = append(durables, durable{stream, info.Name}.String())
			}
		}
	}
	return durables
}
