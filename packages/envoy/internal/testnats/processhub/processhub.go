// Package processhub starts a hub of three external nats-server processes, clustered on the
// loopback, with the auth callout's calloutd beside them: the server a deployed hub runs, built from
// the nats-server module the repository pins, for a test that drives processes against such a hub
// (internal/topology/realhub, internal/storeaudit). The caller gives the members' authorization
// and accounts block; the hub gives ports, configurations, the members, the wait for a cluster that
// places three copies, the one calloutd it runs at a time and reads of the members' monitoring
// endpoints.
package processhub

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Binaries are the programs a hub runs: nats-server 2.15.4 and calloutd.
type Binaries struct{ Server, Calloutd string }

// FindBinaries are the builds Bazel declares to the test (cmdtest's ENVOY_TEST_BINARIES, commands
// nats-server and calloutd), else host go builds of the module's own, nats-server from its tool
// dependency at the version go.mod pins. module is the module's root, relative to the test's
// package.
func FindBinaries(t testing.TB, module string) Binaries {
	t.Helper()
	return Binaries{
		Server:   cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: module, Target: "github.com/nats-io/nats-server/v2"}),
		Calloutd: cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: module, Target: "./internal/testnats/cmd/calloutd"}),
	}
}

// Config is what a hub is started with.
type Config struct {
	Binaries
	// Name is the cluster's name.
	Name string
	// Keys are the callout's keys, which Authorization names and calloutd reads.
	Keys testnats.CalloutKeys
	// Authorization is each member's authorization and accounts block, after its own JetStream and
	// cluster blocks.
	Authorization string
	// AdminSeed is the seed of a static user whose account has JetStream and who may publish
	// $JS.API.> and subscribe _INBOX.>: the wait for the cluster reads and probes JetStream as it.
	AdminSeed string
	// ElectionBound, where set, bounds the wait for the members' first JetStream meta leader once
	// each member is ready, each /jsz read of that wait included: a start whose members elect none
	// within it is logged and started afresh, once, and the fresh start's members electing none
	// within it fails the start, naming that wait. Unset, that wait gives up with the test's other
	// waits.
	ElectionBound time.Duration
}

// Hub is one external three-member cluster.
type Hub struct {
	Binaries
	// Dir is the hub's own temporary directory; Keys the directory of the callout's seeds in it.
	Dir, Keys string
	// URLs, Monitors and Confs are member i's client URL, monitoring URL and configuration file at
	// i. A caller may rewrite a member's configuration before it sends the member its reload signal.
	URLs, Monitors, Confs []string
	Members               []*cmdtest.Process
	// Elected is how long after the members were ready they elected their first meta leader, and
	// Fresh whether that took a fresh start (Config.ElectionBound), for a caller's report of its
	// cluster's start.
	Elected       time.Duration
	Fresh         bool
	adminSeed     string
	electionBound time.Duration
	callout       *cmdtest.Process
	http          *http.Client
	ctx           context.Context
}

// ErrCalloutRuns is a calloutd's start refused while another calloutd of the hub still runs.
var ErrCalloutRuns = errors.New("a calloutd of this hub still runs")

// Start writes the cluster's keys and configurations into a temporary directory of its own and
// starts the members, and returns once they elected a meta leader (elected) and the cluster places
// a three-copy stream (awaitCluster). NATS cannot inherit a listener, and every route must be known
// before the members start, so a bind lost after LoopbackPorts returns retries the whole start on
// fresh ports and a fresh host. A member's JetStream starts with its server, before its routes
// connect, so its meta group's first campaign can reach no peer, and a brand-new group, whose
// members' logs are empty, elects only on every member's vote, so two members that campaign at once
// both lose: either way the election waits out raft's election timeout, 4 to 9 s, and a start
// elects in under a second or after one or more such waits. JetStream turned on later by a
// configuration reload would start the group with the routes up, but nats-server 2.15.4 records a
// server's own node only where its configuration has JetStream at start (NewServer), so a member
// whose JetStream a reload starts never names itself: as meta leader its /jsz names no leader and
// lists itself offline, and placement reads the same record.
func Start(t testing.TB, config Config) *Hub {
	t.Helper()
	h := &Hub{Binaries: config.Binaries, Dir: t.TempDir(), adminSeed: config.AdminSeed, electionBound: config.ElectionBound, ctx: testwait.Context(t)}
	h.http = &http.Client{Transport: &http.Transport{}}
	t.Cleanup(h.http.CloseIdleConnections)
	h.Keys = filepath.Join(h.Dir, "keys")
	if err := os.Mkdir(h.Keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.Keys.WriteSeeds(h.Keys); err != nil {
		t.Fatal(err)
	}
	// Registered before the processes start: cmdtest's cleanups stop them before these final logs.
	t.Cleanup(func() {
		if h.callout != nil {
			t.Logf("calloutd whole output:\n%s", h.callout.Output.String())
		}
		for i, p := range h.Members {
			t.Logf("member n%d whole output:\n%s", i+1, p.Output.String())
		}
	})
	for fresh := false; ; fresh = true {
		h.startMembers(t, config)
		if h.elected(t, fresh) {
			break
		}
		h.killMembers(t, "a start whose members elected no meta leader")
	}
	h.awaitCluster(t)
	return h
}

// startMembers starts the members in a directory of their own and returns once each logs that its
// server is ready.
func (h *Hub) startMembers(t testing.TB, config Config) {
	t.Helper()
	err := testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(9)
		if err != nil {
			return err
		}
		h.URLs, h.Monitors, h.Confs, h.Members = nil, nil, nil, nil
		address := func(port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
		var routes []string
		for i := range 3 {
			routes = append(routes, strconv.Quote("nats-route://"+address(ports[3*i+1])))
		}
		attempt := filepath.Join(h.Dir, rand.Text())
		for i := range 3 {
			dir := filepath.Join(attempt, fmt.Sprintf("n%d", i+1))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			conf := fmt.Sprintf(`server_name: "n%d"
listen: %q
http: %q
jetstream { store_dir: %q, max_file_store: %d }
cluster {
  name: %q
  listen: %q
  no_advertise: true
  routes: [ %s ]
}
%s`, i+1, address(ports[3*i]), address(ports[3*i+2]), filepath.Join(dir, "store"),
				int64(testnats.LargeFileStoreLimit), config.Name, address(ports[3*i+1]), strings.Join(routes, ", "), config.Authorization)
			path := filepath.Join(dir, "nats.conf")
			if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
				t.Fatal(err)
			}
			h.Confs = append(h.Confs, path)
			h.URLs = append(h.URLs, "nats://"+address(ports[3*i]))
			h.Monitors = append(h.Monitors, "http://"+address(ports[3*i+2]))
			cmd := exec.Command(h.Server, "-c", path)
			cmd.Env = CleanEnvironment()
			t.Logf("$ %s", cmd.String())
			h.Members = append(h.Members, cmdtest.Start(t, fmt.Sprintf("n%d", i+1), cmd))
		}
		var failure error
		testwait.Until(t, "every member to log that its server is ready", func() (string, bool) {
			ready := 0
			for _, p := range h.Members {
				out := p.Output.String()
				if strings.Contains(out, "address already in use") {
					failure = errors.New(out)
					return "", true
				}
				select {
				case <-p.Exited:
					failure = fmt.Errorf("member exited before ready:\n%s", out)
					return "", true
				default:
				}
				if strings.Contains(out, "Server is ready") {
					ready++
				}
			}
			return fmt.Sprintf("%d of %d members ready", ready, len(h.Members)), ready == len(h.Members)
		})
		if failure != nil {
			h.killMembers(t, "a failed cluster start")
		}
		return failure
	})
	if err != nil {
		t.Fatalf("start three external nats-server processes: %v", err)
	}
}

// electionWait is the wait elected names.
const electionWait = "one JetStream meta leader holding every member current and online"

// elected waits for the members' first meta leader, which holds its two followers current and
// online, and logs how long after the members were ready it came. With the hub's ElectionBound, a
// first start whose members elect none within the bound answers false, logged, so Start starts the
// cluster afresh; a fresh start's wait, or one the test's own waits end first, fails t at the
// bound, naming the wait.
func (h *Hub) elected(t testing.TB, fresh bool) bool {
	t.Helper()
	began := time.Now()
	election, reads := t, h.ctx
	if h.electionBound > 0 {
		var cancel context.CancelFunc
		reads, cancel = context.WithDeadline(h.ctx, began.Add(h.electionBound))
		defer cancel()
		giveUp, bounded := testwait.GiveUpAt(t)
		if !fresh && (!bounded || began.Add(h.electionBound).Before(giveUp)) {
			var reading string
			if !testwait.Holds(h.electionBound, testwait.Poll, func() bool {
				var holds bool
				reading, holds = h.metaLeader(reads)
				return holds
			}) {
				t.Logf("the members elected no %s within %s of being ready (%s): starting the cluster afresh, once", electionWait, h.electionBound, reading)
				return false
			}
			h.Elected, h.Fresh = time.Since(began), fresh
			t.Logf("%s, %s after the members were ready", reading, h.Elected.Round(time.Millisecond))
			return true
		}
		election = within(t, h.electionBound)
	}
	reading := testwait.Until(election, electionWait, func() (string, bool) { return h.metaLeader(reads) })
	h.Elected, h.Fresh = time.Since(began), fresh
	t.Logf("%s, %s after the members were ready", reading, h.Elected.Round(time.Millisecond))
	return true
}

// metaLeader reads each member's /jsz under ctx: whether they name one meta leader that holds its
// two followers current and online, and what they name.
func (h *Hub) metaLeader(ctx context.Context) (string, bool) {
	leader, ready := "", 0
	for i := range h.Monitors {
		var info struct {
			Meta struct {
				Name, Leader string
				Replicas     []struct {
					Name             string
					Current, Offline bool
				}
			} `json:"meta_cluster"`
		}
		if err := h.monitor(ctx, i, "/jsz", &info); err != nil {
			return err.Error(), false
		}
		if info.Meta.Leader == "" || (leader != "" && leader != info.Meta.Leader) {
			return fmt.Sprintf("member %d meta: %+v", i, info.Meta), false
		}
		leader = info.Meta.Leader
		if leader == fmt.Sprintf("n%d", i+1) {
			for _, replica := range info.Meta.Replicas {
				if replica.Current && !replica.Offline {
					ready++
				}
			}
		}
	}
	return fmt.Sprintf("leader %s holds %d followers current and online", leader, ready), ready == 2
}

// killMembers kills each member and waits for it to exit, then logs its whole output under why.
func (h *Hub) killMembers(t testing.TB, why string) {
	t.Helper()
	for i, p := range h.Members {
		_ = p.Cmd.Process.Kill()
		p.WaitExit(t, why)
		t.Logf("%s: member n%d whole output:\n%s", why, i+1, p.Output.String())
	}
}

// CleanEnvironment is this process's environment without the settings that would change a
// member's, calloutd's or a client's choice of server, credential or naming mode.
func CleanEnvironment() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "NATS_") || strings.HasPrefix(entry, "ENVOY_CONSUMER_NAMES=")
	})
}

// StartCallout starts calloutd with the hub's keys and member n1's URL, then args, and returns
// once it is ready and its subscription reaches every member. Every calloutd queue-subscribes to
// $SYS.REQ.USER.AUTH in one group, so two at once would each answer some connects: while a
// calloutd of the hub still runs, StartCallout starts nothing and returns ErrCalloutRuns.
func (h *Hub) StartCallout(t testing.TB, args ...string) error {
	t.Helper()
	if h.callout != nil {
		select {
		case <-h.callout.Exited:
			t.Logf("calloutd ended on its own; its whole output:\n%s", h.callout.Output.String())
		default:
			return fmt.Errorf("%w: pid %d", ErrCalloutRuns, h.callout.Cmd.Process.Pid)
		}
	}
	cmd := exec.Command(h.Calloutd, append([]string{"-keys", h.Keys, "-nats", h.URLs[0]}, args...)...)
	cmd.Env = CleanEnvironment()
	t.Logf("$ %s", cmd.String())
	h.callout = cmdtest.Start(t, "calloutd", cmd)
	h.callout.WaitForOutput(t, "calloutd: ready")
	testwait.Until(t, "calloutd's subscription on every cluster member", func() (string, bool) {
		for i := range h.Monitors {
			if i == 0 {
				var info struct {
					Total int `json:"total"`
				}
				if err := h.Monitor(i, "/subsz?subs=1&test="+url.QueryEscape("$SYS.REQ.USER.AUTH"), &info); err != nil || info.Total < 1 {
					return fmt.Sprintf("member %d subscription: %+v, %v", i, info, err), false
				}
			} else if subjects, err := h.Routed(i); err != nil || !subjects["$SYS.REQ.USER.AUTH"] {
				return fmt.Sprintf("member %d auth route: %v, %v", i, subjects, err), false
			}
		}
		return "", true
	})
	return nil
}

// Callout is the calloutd StartCallout last started, nil once StopCallout stopped it.
func (h *Hub) Callout() *cmdtest.Process { return h.callout }

// StopCallout stops the hub's calloutd and waits for that exact process to exit, keeping its whole
// log, so a calloutd started after it is the only one.
func (h *Hub) StopCallout(t testing.TB) {
	t.Helper()
	h.callout.Terminate(t)
	h.callout.WaitExit(t, "SIGTERM before its replacement")
	t.Logf("stopped calloutd whole output:\n%s", h.callout.Output.String())
	h.callout = nil
}

// Monitor reads member i's loopback-only HTTP monitoring endpoint path into into, without an
// environment proxy.
func (h *Hub) Monitor(i int, path string, into any) error { return h.monitor(h.ctx, i, path, into) }

func (h *Hub) monitor(ctx context.Context, i int, path string, into any) (err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, h.Monitors[i]+path, nil)
	if err != nil {
		return err
	}
	response, err := h.http.Do(request)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("monitor returned %s", response.Status)
	}
	return json.NewDecoder(response.Body).Decode(into)
}

// Route is one route connection of a member's /routez, with the fields a hub reads. Account names
// the account nats-server pins the route to, empty for a route of the pool, and Subscriptions come
// only with ?subs=detail.
type Route struct {
	Rid           uint64      `json:"rid"`
	RemoteName    string      `json:"remote_name"`
	Account       string      `json:"account"`
	Start         time.Time   `json:"start"`
	Subscriptions []RoutedSub `json:"subscriptions_list_detail"`
}

// RoutedSub is one subscription a route carries interest in. A route of the pool names the
// subscription's account in its sid, just before its subject ("R <account> <subject>" or
// "<account> <subject>", nats-server's processRemoteSub).
type RoutedSub struct {
	Subject string `json:"subject"`
	Sid     string `json:"sid"`
}

// Routes reads member i's route connections from /routez with query.
func (h *Hub) Routes(i int, query string) ([]Route, error) {
	var info struct {
		Routes []Route `json:"routes"`
	}
	err := h.Monitor(i, "/routez"+query, &info)
	return info.Routes, err
}

// Routed is every subject member i's routes carry interest in, in any account.
func (h *Hub) Routed(i int) (map[string]bool, error) {
	routes, err := h.Routes(i, "?subs=detail")
	subjects := map[string]bool{}
	for _, route := range routes {
		for _, sub := range route.Subscriptions {
			subjects[sub.Subject] = true
		}
	}
	return subjects, err
}

// RoutedIn is every subject member i's routes carry interest in within account: each subscription
// of a route pinned to account, and each of a route of the pool whose sid names account.
func (h *Hub) RoutedIn(i int, account string) (map[string]bool, error) {
	routes, err := h.Routes(i, "?subs=detail")
	subjects := map[string]bool{}
	for _, route := range routes {
		for _, sub := range route.Subscriptions {
			owner := route.Account
			if owner == "" {
				fields := strings.Fields(sub.Sid)
				if at := slices.Index(fields, sub.Subject); at > 0 {
					owner = fields[at-1]
				}
			}
			if owner == account {
				subjects[sub.Subject] = true
			}
		}
	}
	return subjects, err
}

// admin connects to server as the admin static user.
func (h *Hub) admin(t testing.TB, server string) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, server, h.adminSeed, nats.Name(t.Name()+"/hub admin"))
	if err != nil {
		t.Fatalf("connect to %s as the hub's admin: %v", server, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// awaitCluster, once the members elected a meta leader (elected), primes the per-member JetStream
// reply wildcards and waits for those wildcards to reach every route, and then waits until the
// leader places a three-copy stream while every route stays as it was. The leader places copies
// only on members whose JetStream configuration and statistics it holds, which reach it in each
// member's STATSZ and which /jsz does not show. A member also forgets both when it registers the
// first route of a peer's pool (internal/topology's IsMomentary), as each reconnect after a
// duplicate route does in a cluster's first seconds; until the peer's next STATSZ a create of a
// declared store fails "no suitable peers for placement, peer offline" (internal/testnats's
// statisticsHeld, required by Cluster.AwaitReady).
func (h *Hub) awaitCluster(t testing.TB) {
	t.Helper()
	for i, server := range h.URLs {
		conn := h.admin(t, server)
		reads := testnats.NewReadLimit()
		testwait.Until(t, fmt.Sprintf("JetStream answers through member %d", i+1), func() (string, bool) {
			msg, err := h.Request(reads, conn, "$JS.API.INFO", nil)
			if err != nil {
				return err.Error(), false
			}
			t.Logf("$ NATS request as admin through %s: $JS.API.INFO\n%s", server, msg.Data)
			var answer struct{ Type string }
			err = json.Unmarshal(msg.Data, &answer)
			return string(msg.Data), err == nil && answer.Type == "io.nats.jetstream.api.v1.account_info_response"
		})
		conn.Close()
	}
	testwait.Until(t, "every member's JetStream reply wildcard routed to its peers", func() (string, bool) {
		for i := range h.Monitors {
			var info struct {
				Subscriptions []struct{ Subject string } `json:"subscriptions_list"`
			}
			if err := h.Monitor(i, "/subsz?subs=1&acc=%24SYS&limit=100000", &info); err != nil {
				return err.Error(), false
			}
			var wildcards []string
			for _, sub := range info.Subscriptions {
				if strings.HasPrefix(sub.Subject, "_R_.") && strings.HasSuffix(sub.Subject, ".>") {
					wildcards = append(wildcards, sub.Subject)
				}
			}
			if len(wildcards) == 0 {
				return fmt.Sprintf("member %d has no reply wildcard", i+1), false
			}
			for j := range h.Monitors {
				if i == j {
					continue
				}
				routed, err := h.Routed(j)
				if err != nil {
					return err.Error(), false
				}
				for _, subject := range wildcards {
					if !routed[subject] {
						return fmt.Sprintf("member %d lacks member %d's %s", j+1, i+1, subject), false
					}
				}
			}
		}
		return "", true
	})
	admin := h.admin(t, h.URLs[0])
	defer admin.Close()
	const placement = "PROCESSHUB_PLACEMENT"
	config, err := json.Marshal(nats.StreamConfig{
		Name: placement, Subjects: []string{"processhub.placement"}, Storage: nats.FileStorage, Replicas: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	reads := testnats.NewReadLimit()
	request := func(subject string, body []byte) string {
		msg, err := h.Request(reads, admin, subject, body)
		if err != nil {
			return err.Error()
		}
		var answer struct {
			Error *struct{ Description string } `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			return err.Error()
		}
		if answer.Error != nil {
			return answer.Error.Description
		}
		return ""
	}
	testwait.Until(t, "settled routes, on which the meta leader places a three-copy stream", func() (string, bool) {
		before, err := h.settledRoutes()
		if err != nil {
			return err.Error(), false
		}
		if refused := request("$JS.API.STREAM.CREATE."+placement, config); refused != "" {
			return refused, false
		}
		if refused := request("$JS.API.STREAM.DELETE."+placement, nil); refused != "" {
			return "delete the placement probe's stream: " + refused, false
		}
		after, err := h.settledRoutes()
		if err != nil || after != before {
			return fmt.Sprintf("routes changed during the probe: %s, then %s (%v)", before, after, err), false
		}
		return "", true
	})
}

type bounded struct {
	testing.TB
	end time.Time
}

// Deadline is end and the margin a wait keeps before a deadline, so a wait under b gives up at end
// (testwait.GiveUpAt).
func (b bounded) Deadline() (time.Time, bool) { return b.end.Add(testwait.Margin()), true }

func within(t testing.TB, d time.Duration) testing.TB {
	end := time.Now().Add(d)
	if giveUp, ok := testwait.GiveUpAt(t); ok && giveUp.Before(end) {
		return t
	}
	return bounded{TB: t, end: end}
}

// settledRoutes reads every member's route connections from its /routez and answers them as
// testnats.SettledRoutes does, members named n1, n2 and n3 in the hub's order.
func (h *Hub) settledRoutes() (string, error) {
	members := make([]string, len(h.Monitors))
	conns := map[string][]testnats.RouteConn{}
	for i := range h.Monitors {
		members[i] = fmt.Sprintf("n%d", i+1)
		routes, err := h.Routes(i, "")
		if err != nil {
			return "", fmt.Errorf("read member %s's routes: %w", members[i], err)
		}
		for _, route := range routes {
			conns[members[i]] = append(conns[members[i]], testnats.RouteConn{Rid: route.Rid, Peer: route.RemoteName, Account: route.Account, Start: route.Start})
		}
	}
	return testnats.SettledRoutes(members, conns)
}

// Request sends one JetStream API request, bounded as testnats.ReadWithin bounds a read: only the
// meta leader answers some requests, so one sent across a leader change gets no answer, and its
// caller, inside testwait.Until, sends it again under the longer wait the ReadLimit has grown to.
// The placement probe's create and delete go through it too, and a resend of either is safe: a
// create of the config the server already holds is answered as one, and after a delete the server
// applied but did not answer, the probe's next round creates the stream again.
func (h *Hub) Request(reads *testnats.ReadLimit, conn *nats.Conn, subject string, body []byte) (*nats.Msg, error) {
	return testnats.ReadWithin(h.ctx, reads, func(ctx context.Context) (*nats.Msg, error) {
		return conn.RequestWithContext(ctx, subject, body)
	})
}
