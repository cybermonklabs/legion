package storeaudit_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	authAccount = "AUTH"
	runAccount  = "RUN"
	sysAccount  = "$SYS"
	adminName   = "storeaudit admin"
	targetInbox = "_INBOX_storeaudit"
	apiWait     = 30 * time.Second
	poll        = 250 * time.Millisecond
)

var moduleRoot = filepath.Join("..", "..")

type user struct{ seed, public string }

type cluster struct {
	*processhub.Hub
	admin, system user
	elsewhere     bool
}

func startCluster(t testing.TB) *cluster {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	c := &cluster{}
	c.admin.seed, c.admin.public = testnats.User(t)
	c.system.seed, c.system.public = testnats.User(t)
	const everything = `permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } }`
	c.Hub = processhub.Start(t, processhub.Config{
		Binaries: processhub.FindBinaries(t, moduleRoot),
		Name:     "storeaudit",
		Keys:     keys,
		Authorization: fmt.Sprintf(`accounts {
  "OTHER" { jetstream: enabled }
  %q {
    users = [ { nkey: %q, permissions: { publish: { allow: ["$SYS._INBOX.>"] }, subscribe: { allow: ["$SYS.REQ.USER.AUTH"] } } } ]
  }
  %q {
    jetstream: enabled
    users = [ { nkey: %q, %s } ]
  }
  %q {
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
    auth_users: [ %q, %q, %q ]
    xkey: %q
  }
}
`, authAccount, keys.ServicePublic, runAccount, c.admin.public, everything, sysAccount, c.system.public, everything,
			testnats.CalloutAuthTimeout, keys.IssuerPublic, authAccount, keys.ServicePublic, c.admin.public, c.system.public, keys.XKeyPublic),
		AdminSeed: c.admin.seed,
	})
	return c
}

func (c *cluster) connect(t testing.TB, i int) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, c.URLs[i], c.admin.seed, nats.Name(adminName), nats.CustomInboxPrefix(targetInbox))
	if err != nil {
		t.Fatalf("connect to n%d as the admin: %v", i+1, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (c *cluster) jetStream(t testing.TB) nats.JetStreamContext {
	t.Helper()
	js, err := c.connect(t, 0).JetStream(nats.MaxWait(apiWait))
	if err != nil {
		t.Fatal(err)
	}
	return js
}

type connection struct {
	CID     uint64    `json:"cid"`
	Name    string    `json:"name"`
	User    string    `json:"authorized_user"`
	Account string    `json:"account"`
	Start   time.Time `json:"start"`
	member  string
}

func (c *cluster) connections(t testing.TB) []connection {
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
			conn.member = fmt.Sprintf("n%d", i+1)
			all = append(all, conn)
		}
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
			t.Fatalf("read n%d's /varz: %v", i+1, err)
		}
		var page struct {
			Connections []connection `json:"connections"`
		}
		if err := c.Monitor(i, "/connz?auth=true&acc="+runAccount+"&limit=100000", &page); err != nil {
			t.Fatalf("read n%d's /connz of %s: %v", i+1, runAccount, err)
		}
		system, err := testnats.ConnectSeed(t, c.URLs[i], c.system.seed, nats.Name("storeaudit system"))
		if err != nil {
			t.Fatalf("connect to n%d as the system user: %v", i+1, err)
		}
		t.Cleanup(system.Close)
		for _, conn := range page.Connections {
			if conn.User != user {
				continue
			}
			if _, err := system.Request(fmt.Sprintf("$SYS.REQ.SERVER.%s.KICK", varz.ID), fmt.Appendf(nil, `{"cid":%d}`, conn.CID), apiWait); err != nil {
				t.Fatalf("kick connection %d on n%d: %v", conn.CID, i+1, err)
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

func (c *cluster) violations(marks []int) []string {
	admin := `"` + runAccount + "/nkey:" + c.admin.public + `"`
	var lines []string
	for i, out := range c.outputSince(marks) {
		for line := range strings.Lines(out) {
			if strings.Contains(line, "Publish Violation") && strings.Contains(line, `"`+runAccount+`/`) && !strings.Contains(line, admin) {
				lines = append(lines, fmt.Sprintf("n%d: %s", i+1, strings.TrimSpace(line)))
			}
		}
	}
	return lines
}

const (
	auditEvents  = "$JS.EVENT.ADVISORY.API"
	apiRequests  = "$JS.API.STREAM.>"
	drainSubject = "storeaudit.drained"
)

type listening struct {
	since                    time.Time
	events, requests, drains chan *nats.Msg
}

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

func (c *cluster) listen(t testing.TB) *listening {
	t.Helper()
	conn := c.connect(t, 0)
	l := &listening{since: time.Now(), events: make(chan *nats.Msg, 1<<16), requests: make(chan *nats.Msg, 1<<16), drains: make(chan *nats.Msg, len(c.Members))}
	for subject, into := range map[string]chan *nats.Msg{auditEvents: l.events, apiRequests: l.requests, drainSubject + ".*": l.drains} {
		if _, err := conn.ChanSubscribe(subject, into); err != nil {
			t.Fatalf("subscribe %s: %v", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the admin's subscriptions on each member", func() (string, bool) {
		for _, subject := range []string{auditEvents, "$JS.API.STREAM.INFO.X", drainSubject + ".n1"} {
			var info struct {
				Total int `json:"total"`
			}
			if err := c.Monitor(0, "/subsz?subs=1&acc="+runAccount+"&test="+url.QueryEscape(subject), &info); err != nil || info.Total < 1 {
				return fmt.Sprintf("n1's interest in %s: %+v, %v", subject, info, err), false
			}
		}
		for i := 1; i < len(c.Monitors); i++ {
			routed, err := c.RoutedIn(i, runAccount)
			if err != nil || !routed[auditEvents] || !routed[apiRequests] || !routed[drainSubject+".*"] {
				return fmt.Sprintf("n%d's routed interest: %v, %v", i+1, slices.Sorted(maps.Keys(routed)), err), false
			}
		}
		return "", true
	})
	return l
}

func (c *cluster) drain(t testing.TB, l *listening) {
	t.Helper()
	marks := c.outputMarks()
	for i := range c.Members {
		conn := c.connect(t, i)
		if err := conn.Publish(fmt.Sprintf("%s.n%d", drainSubject, i+1), nil); err != nil {
			t.Fatalf("publish the drain's sentinel on n%d: %v", i+1, err)
		}
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	arrived := map[string]bool{}
	testwait.Until(t, "the drain's sentinels in the admin's channel and each member's output", func() ([]string, bool) {
		for _, msg := range received(l.drains) {
			arrived[msg.Subject] = true
		}
		var waiting []string
		for i, out := range c.outputSince(marks) {
			subject := fmt.Sprintf("%s.n%d", drainSubject, i+1)
			if !arrived[subject] || !strings.Contains(out, "[PUB "+subject+" ") {
				waiting = append(waiting, subject)
			}
		}
		return waiting, len(waiting) == 0
	})
}

func listAll[T any](t testing.TB, conn *nats.Conn, subject string) []T {
	t.Helper()
	var all []T
	for offset := 0; ; {
		var page struct {
			Total     int            `json:"total"`
			Limit     int            `json:"limit"`
			Error     *nats.APIError `json:"error"`
			Streams   []T            `json:"streams"`
			Consumers []T            `json:"consumers"`
			Missing   []string       `json:"missing"`
		}
		msg, err := conn.Request(subject, fmt.Appendf(nil, `{"offset":%d}`, offset), apiWait)
		if err == nil {
			err = json.Unmarshal(msg.Data, &page)
		}
		if err == nil && page.Error != nil {
			err = page.Error
		}
		if err != nil {
			t.Fatalf("read %s from offset %d: %v", subject, offset, err)
		}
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
	return slices.Sorted(slices.Values(listAll[string](t, conn, "$JS.API.STREAM.NAMES")))
}

type durableState struct {
	Name       string `json:"name"`
	PushBound  bool   `json:"push_bound"`
	NumWaiting int    `json:"num_waiting"`
	Config     struct {
		Durable string `json:"durable_name"`
	} `json:"config"`
}

func (c *cluster) durables(t testing.TB, conn *nats.Conn, streams []string) map[string]bool {
	t.Helper()
	subscribed := map[string]bool{}
	for _, stream := range streams {
		for _, consumer := range listAll[durableState](t, conn, "$JS.API.CONSUMER.LIST."+stream) {
			if consumer.Config.Durable != "" {
				subscribed[stream+"/"+consumer.Name] = consumer.PushBound || consumer.NumWaiting > 0
			}
		}
	}
	return subscribed
}
