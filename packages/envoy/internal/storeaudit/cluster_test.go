package storeaudit_test

import (
	"encoding/json"
	"fmt"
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

// moduleRoot is packages/envoy, relative to this package: its directory under go test, and the
// runfiles' copy of it, which //packages/envoy:go_tree fills, under Bazel.
var moduleRoot = filepath.Join("..", "..")

// The accounts of a shard's cluster beside $G: the callout service's, the cluster's own admin's
// (for the hub's wait on its members), the system account, whose user drives a reconnect, and one
// JetStream account for each run.
const (
	authAccount = "AUTH"
	hubAccount  = "HUB"
	sysAccount  = "$SYS"
)

// cluster is a shard's one three-server cluster (processhub), with one JetStream account for each
// run it holds (Decision 7): each with a static admin of its own, who fills the account and
// subscribes its audit events and stream requests, and nothing else of any other run.
type cluster struct {
	*processhub.Hub
	accounts []*runAccount
	sysSeed  string
}

// runAccount is one run's account and its admin's seed and public key, the user of the target's own
// connections in that account.
type runAccount struct {
	name, seed, public string
	used               bool
}

// startCluster starts the shard's cluster with runs accounts.
func startCluster(t *testing.T, runs int) *cluster {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	hubSeed, hubKey := testnats.User(t)
	sysSeed, sysKey := testnats.User(t)
	c := &cluster{sysSeed: sysSeed}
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
		Name:          "storeaudit",
		Keys:          keys,
		Authorization: authorization,
		AdminSeed:     hubSeed,
	})
	return c
}

// account is a run account no run has taken yet.
func (c *cluster) account(t *testing.T) *runAccount {
	t.Helper()
	for _, a := range c.accounts {
		if !a.used {
			a.used = true
			return a
		}
	}
	t.Fatalf("the cluster holds %d run accounts, and every one has a run", len(c.accounts))
	return nil
}

// admin connects to member i as acc's admin, its replies under targetInbox.
func (c *cluster) admin(t *testing.T, acc *runAccount, i int) *nats.Conn {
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
// a process of R1 may subscribe (TestNoProcessMaySubscribeOnTheTargetsInboxes). So a stream request
// whose reply has it is the target's own, and no process's, and the request subscriber leaves it
// out.
const targetInbox = "_INBOX_storeaudit"

// connection is one connection of a member's /connz, with the fields the account read keeps.
type connection struct {
	CID     uint64    `json:"cid"`
	Name    string    `json:"name"`
	User    string    `json:"authorized_user"`
	Account string    `json:"account"`
	Start   time.Time `json:"start"`
	Stop    time.Time `json:"stop"`
	Server  string    `json:"-"`
}

// connections is every connection of every account the members hold, open or closed, opened at or
// after since (/connz with auth=true and state=all).
func (c *cluster) connections(t *testing.T, since time.Time) []connection {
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
// It answers how many it dropped.
func (c *cluster) kick(t *testing.T, account, user string) int {
	t.Helper()
	kicked := 0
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
		var cids []uint64
		for _, conn := range page.Connections {
			if conn.User == user {
				cids = append(cids, conn.CID)
			}
		}
		if len(cids) == 0 {
			continue
		}
		sys, err := testnats.ConnectSeed(t, c.URLs[i], c.sysSeed, nats.Name("storeaudit system"))
		if err != nil {
			t.Fatalf("connect to n%d as the system user: %v", i+1, err)
		}
		for _, cid := range cids {
			body, _ := json.Marshal(map[string]uint64{"cid": cid})
			msg, err := sys.Request(fmt.Sprintf("$SYS.REQ.SERVER.%s.KICK", varz.ID), body, 5*time.Second)
			if err != nil {
				sys.Close()
				t.Fatalf("kick connection %d on n%d: %v", cid, i+1, err)
			}
			t.Logf("$ kick %s's connection %d on n%d: %s", user, cid, i+1, msg.Data)
			kicked++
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
		if marks != nil && marks[i] <= len(out) {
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

// listening is the admin's two subscriptions of a run: the account's audit events and its stream
// requests, each message as it came.
type listening struct {
	conn     *nats.Conn
	events   *capture
	requests *capture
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

// listen subscribes acc's admin to its audit events and its stream requests, and returns once each
// subscription is present on each member: a server sends no audit event while it has no
// subscriber, and a member a process reaches holds the subscription or a route's interest in it.
func (c *cluster) listen(t *testing.T, acc *runAccount) *listening {
	t.Helper()
	conn := c.admin(t, acc, 0)
	l := &listening{conn: conn, events: &capture{messages: make(chan *nats.Msg, 1<<16)}, requests: &capture{messages: make(chan *nats.Msg, 1<<16)}}
	for subject, into := range map[string]*capture{"$JS.EVENT.ADVISORY.API": l.events, "$JS.API.STREAM.>": l.requests} {
		if _, err := conn.ChanSubscribe(subject, into.messages); err != nil {
			t.Fatalf("subscribe %s in %s: %v", subject, acc.name, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the admin's two subscriptions of "+acc.name+" on each member", func() (string, bool) {
		for i := range c.Monitors {
			if i == 0 {
				for _, subject := range []string{"$JS.EVENT.ADVISORY.API", "$JS.API.STREAM.INFO.X"} {
					var info struct {
						Total int `json:"total"`
					}
					if err := c.Monitor(i, "/subsz?subs=1&acc="+url.QueryEscape(acc.name)+"&test="+url.QueryEscape(subject), &info); err != nil || info.Total < 1 {
						return fmt.Sprintf("n1's interest in %s: %+v, %v", subject, info, err), false
					}
				}
				continue
			}
			routed, err := c.Routed(i)
			if err != nil || !routed["$JS.EVENT.ADVISORY.API"] || !routed["$JS.API.STREAM.>"] {
				return fmt.Sprintf("n%d's routed interest: %v", i+1, err), false
			}
		}
		return "", true
	})
	return l
}

// clearAccount deletes each stream of acc, so the servers' file-store reserve holds only the runs
// a shard keeps.
func (c *cluster) clearAccount(t *testing.T, acc *runAccount) {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range js.StreamNames() {
		names = append(names, name)
	}
	for _, name := range names {
		if err := js.DeleteStream(name); err != nil {
			t.Errorf("delete %s's stream %s: %v", acc.name, name, err)
		}
	}
}

// streamsOf is each stream of acc with its configuration, as its admin reads them.
func (c *cluster) streamsOf(t *testing.T, acc *runAccount) map[string]nats.StreamConfig {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	streams := map[string]nats.StreamConfig{}
	for info := range js.StreamsInfo() {
		streams[info.Config.Name] = info.Config
	}
	return streams
}

// consumersOf is each consumer of each stream of acc, as "<stream>/<consumer>", sorted.
func (c *cluster) consumersOf(t *testing.T, acc *runAccount) []string {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var streams []string
	for name := range js.StreamNames() {
		streams = append(streams, name)
	}
	for _, stream := range streams {
		for consumer := range js.ConsumerNames(stream) {
			names = append(names, stream+"/"+consumer)
		}
	}
	slices.Sort(names)
	return names
}

// startCallout starts the calloutd of a run, or of its makers, which places each service entries
// lists in acc, with the grants of the directory grants names where it names one (calloutd
// -service-grants) and the release's grants where it is "".
func (c *cluster) startCallout(t *testing.T, acc *runAccount, tokens, grants string, entries []string) {
	t.Helper()
	args := []string{"-account", acc.name, "-services", strings.Join(entries, " "), "-service-tokens", tokens}
	if grants != "" {
		args = append(args, "-service-grants", grants)
	}
	if err := c.StartCallout(t, args...); err != nil {
		t.Fatalf("start the calloutd of %s: %v", acc.name, err)
	}
}
