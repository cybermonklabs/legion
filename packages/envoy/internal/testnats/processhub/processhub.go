// Package processhub starts a hub of three external nats-server processes, clustered on the
// loopback, with the auth callout's calloutd beside them, for a test that drives processes against
// the server a deployed hub runs. The caller gives the members' authorization and accounts block.
package processhub

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Binaries are the programs a hub runs: nats-server and calloutd.
type Binaries struct{ Server, Calloutd string }

// FindBinaries are the builds Bazel declares to the test (cmdtest's ENVOY_TEST_BINARIES, commands
// nats-server and calloutd), else host go builds of the module's own. module is the module's root,
// relative to the test's package.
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
	// Authorization is each member's authorization and accounts block.
	Authorization string
	// FileStore is each member's limit on file storage, or testnats.LargeFileStoreLimit where it
	// is zero. The streams of every account reserve their maximum sizes under it.
	FileStore testnats.FileStoreLimit
	// AdminSeed is the seed of a static user whose account has JetStream and who may publish
	// $JS.API.> and subscribe _INBOX.>: the wait for the cluster probes JetStream as it.
	AdminSeed string
}

// Hub is one external three-member cluster.
type Hub struct {
	// URLs and Monitors are member i's client URL and monitoring URL at i.
	URLs, Monitors []string
	// Members are the nats-server processes.
	Members   []*cmdtest.Process
	places    []place
	ended     []endedMember
	config    Config
	dir, keys string
	adminSeed string
	callout   *cmdtest.Process
	http      *http.Client
	ctx       context.Context
}

type place struct{ dir, client, route, monitor string }

type endedMember struct {
	name    string
	process *cmdtest.Process
}

// ErrCalloutRuns is a calloutd's start refused while another calloutd of the hub still runs.
var ErrCalloutRuns = errors.New("a calloutd of this hub still runs")

// Start starts the members and returns once they elected a meta leader and the cluster places a
// three-copy stream. NATS inherits no listener, so a port lost before a member binds it starts the
// members again on fresh ports.
func Start(t testing.TB, config Config) *Hub {
	t.Helper()
	h := &Hub{config: config, dir: directory(t), adminSeed: config.AdminSeed, ctx: testwait.Context(t)}
	h.http = &http.Client{Transport: &http.Transport{}}
	t.Cleanup(h.http.CloseIdleConnections)
	h.keys = filepath.Join(h.dir, "keys")
	if err := os.Mkdir(h.keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.Keys.WriteSeeds(h.keys); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		members := slices.Clone(h.ended)
		for i, p := range h.Members {
			members = append(members, endedMember{fmt.Sprintf("n%d", i+1), p})
		}
		for _, member := range members {
			output := member.process.Output.String()
			KeepOutput(t, member.name+".log", []byte(output))
			t.Logf("member %s's last lines (Bazel keeps the whole output with the test's undeclared outputs):\n%s", member.name, LastLines(output, 20))
		}
	})
	h.startMembers(t)
	testwait.Until(t, "one JetStream meta leader holding every member current and online", h.metaLeader)
	h.awaitCluster(t)
	return h
}

// KeepOutput writes content to a file of the test's undeclared outputs, whose name is the test's
// and then name. It does nothing where Bazel gave the test no directory for them.
func KeepOutput(t testing.TB, name string, content []byte) {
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

// LastLines are the last n lines of output.
func LastLines(output string, n int) string {
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

const (
	memoryRoot = "/dev/shm"
	memoryRoom = 16 << 20
)

func directory(t testing.TB) string {
	t.Helper()
	var filesystem syscall.Statfs_t
	err := syscall.Statfs(memoryRoot, &filesystem)
	if free := filesystem.Bavail * uint64(filesystem.Bsize); err == nil && free < memoryRoom {
		err = fmt.Errorf("it has %d bytes free", free)
	}
	var dir string
	if err == nil {
		dir, err = os.MkdirTemp(memoryRoot, "processhub-")
	}
	if err != nil {
		t.Logf("the hub's stores are on the disk, not in %s: %v", memoryRoot, err)
		return t.TempDir()
	}
	t.Cleanup(func() {
		t.Logf("the hub's stores held %d bytes in %s at its stop", size(dir), dir)
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the hub's stores: %v", err)
		}
	})
	return dir
}

func size(dir string) (total int64) {
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func (h *Hub) startMembers(t testing.TB) {
	t.Helper()
	err := testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(9)
		if err != nil {
			return err
		}
		h.launch(t, host, ports)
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
			for _, p := range h.Members {
				_ = p.Cmd.Process.Kill()
				p.WaitExit(t, "a failed cluster start")
			}
		}
		return failure
	})
	if err != nil {
		t.Fatalf("start three external nats-server processes: %v", err)
	}
}

func (h *Hub) launch(t testing.TB, host string, ports []int) {
	t.Helper()
	h.URLs, h.Monitors, h.Members, h.places = nil, nil, nil, nil
	address := func(port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
	attempt := filepath.Join(h.dir, rand.Text())
	for i := range 3 {
		at := place{
			dir: filepath.Join(attempt, fmt.Sprintf("n%d", i+1)), client: address(ports[3*i]),
			route: address(ports[3*i+1]), monitor: address(ports[3*i+2]),
		}
		if err := os.MkdirAll(at.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		h.places = append(h.places, at)
		h.URLs = append(h.URLs, "nats://"+at.client)
		h.Monitors = append(h.Monitors, "http://"+at.monitor)
	}
	for i := range h.places {
		h.Members = append(h.Members, h.startMember(t, i, h.config.Authorization))
	}
}

func (h *Hub) startMember(t testing.TB, i int, authorization string) *cmdtest.Process {
	t.Helper()
	var routes []string
	for _, peer := range h.places {
		routes = append(routes, strconv.Quote("nats-route://"+peer.route))
	}
	at := h.places[i]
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
%s`, i+1, at.client, at.monitor, filepath.Join(at.dir, "store"),
		int64(cmp.Or(h.config.FileStore, testnats.LargeFileStoreLimit)), h.config.Name, at.route, strings.Join(routes, ", "), authorization)
	path := filepath.Join(at.dir, "nats.conf")
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(h.config.Server, "-c", path)
	cmd.Env = cleanEnvironment()
	t.Logf("$ %s", cmd.String())
	return cmdtest.Start(t, fmt.Sprintf("n%d", i+1), cmd)
}

// Restart ends member i by the lame-duck signal, as a deployed hub's stop does, and starts it again
// on its store and its ports with another authorization and accounts block. It returns once the
// JetStream meta leader holds every member current, which can be before the member's copies of the
// streams are.
func (h *Hub) Restart(t testing.TB, i int, authorization string) {
	t.Helper()
	old := h.Members[i]
	if err := old.Cmd.Process.Signal(syscall.SIGUSR2); err != nil {
		t.Fatalf("send member n%d the lame-duck signal: %v", i+1, err)
	}
	old.WaitExit(t, "the lame-duck signal")
	h.ended = append(h.ended, endedMember{fmt.Sprintf("n%d-ended-%d", i+1, len(h.ended)+1), old})
	h.Members[i] = h.startMember(t, i, authorization)
	h.Members[i].WaitForOutput(t, "Server is ready")
	testwait.Until(t, fmt.Sprintf("one JetStream meta leader holding every member current once n%d is back", i+1), h.metaLeader)
}

func (h *Hub) metaLeader() (string, bool) {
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
		if err := h.Monitor(i, "/jsz", &info); err != nil {
			return err.Error(), false
		}
		if info.Meta.Leader == "" || (leader != "" && leader != info.Meta.Leader) {
			return fmt.Sprintf("member %d meta: %+v", i+1, info.Meta), false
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

func cleanEnvironment() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "NATS_") })
}

// StartCallout starts calloutd with the hub's keys and member n1's URL, then args, and returns once
// its subscription reaches every member. Every calloutd subscribes in one queue group, so two at
// once would each answer some connects: while one still runs it returns ErrCalloutRuns.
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
	cmd := exec.Command(h.config.Calloutd, append([]string{"-keys", h.keys, "-nats", h.URLs[0]}, args...)...)
	cmd.Env = cleanEnvironment()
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
					return fmt.Sprintf("member %d subscription: %+v, %v", i+1, info, err), false
				}
			} else if subjects, err := h.routed(i); err != nil || !subjects["$SYS.REQ.USER.AUTH"] {
				return fmt.Sprintf("member %d auth route: %v, %v", i+1, subjects, err), false
			}
		}
		return "", true
	})
	return nil
}

// StopCallout stops the hub's calloutd, waits for that process to exit and logs its whole output.
func (h *Hub) StopCallout(t testing.TB) {
	t.Helper()
	h.callout.Terminate(t)
	h.callout.WaitExit(t, "SIGTERM before its replacement")
	t.Logf("stopped calloutd whole output:\n%s", h.callout.Output.String())
	h.callout = nil
}

// Monitor reads member i's HTTP monitoring endpoint path into into.
func (h *Hub) Monitor(i int, path string, into any) (err error) {
	request, err := http.NewRequestWithContext(h.ctx, http.MethodGet, h.Monitors[i]+path, nil)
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

type route struct {
	Rid           uint64      `json:"rid"`
	RemoteName    string      `json:"remote_name"`
	Account       string      `json:"account"`
	Start         time.Time   `json:"start"`
	Subscriptions []routedSub `json:"subscriptions_list_detail"`
}

type routedSub struct {
	Subject string `json:"subject"`
	Sid     string `json:"sid"`
}

func (h *Hub) routes(i int, query string) ([]route, error) {
	var info struct {
		Routes []route `json:"routes"`
	}
	err := h.Monitor(i, "/routez"+query, &info)
	return info.Routes, err
}

func (h *Hub) routed(i int) (map[string]bool, error) {
	routes, err := h.routes(i, "?subs=detail")
	subjects := map[string]bool{}
	for _, route := range routes {
		for _, sub := range route.Subscriptions {
			subjects[sub.Subject] = true
		}
	}
	return subjects, err
}

// RoutedIn is every subject member i's routes carry interest in within account: each subscription
// of a route pinned to account, and each of a route of the pool whose sid names account just before
// its subject, as nats-server writes it.
func (h *Hub) RoutedIn(i int, account string) (map[string]bool, error) {
	routes, err := h.routes(i, "?subs=detail")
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

func (h *Hub) admin(t testing.TB, server string) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, server, h.adminSeed, nats.Name(t.Name()+"/hub admin"))
	if err != nil {
		t.Fatalf("connect to %s as the hub's admin: %v", server, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (h *Hub) awaitCluster(t testing.TB) {
	t.Helper()
	for i, server := range h.URLs {
		conn := h.admin(t, server)
		reads := testnats.NewReadLimit()
		testwait.Until(t, fmt.Sprintf("JetStream answers through member %d", i+1), func() (string, bool) {
			msg, err := h.request(reads, conn, "$JS.API.INFO", nil)
			if err != nil {
				return err.Error(), false
			}
			var answer struct{ Type string }
			err = json.Unmarshal(msg.Data, &answer)
			return string(msg.Data), err == nil && answer.Type == "io.nats.jetstream.api.v1.account_info_response"
		})
		conn.Close()
	}
	testwait.Until(t, "every member's JetStream reply wildcard routed to its peers", h.repliesRouted)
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
		msg, err := h.request(reads, admin, subject, body)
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

func (h *Hub) repliesRouted() (string, bool) {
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
			routed, err := h.routed(j)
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
}

func (h *Hub) settledRoutes() (string, error) {
	members := make([]string, len(h.Monitors))
	conns := map[string][]testnats.RouteConn{}
	for i := range h.Monitors {
		members[i] = fmt.Sprintf("n%d", i+1)
		routes, err := h.routes(i, "")
		if err != nil {
			return "", fmt.Errorf("read member %s's routes: %w", members[i], err)
		}
		for _, route := range routes {
			conns[members[i]] = append(conns[members[i]], testnats.RouteConn{Rid: route.Rid, Peer: route.RemoteName, Account: route.Account, Start: route.Start})
		}
	}
	return testnats.SettledRoutes(members, conns)
}

func (h *Hub) request(reads *testnats.ReadLimit, conn *nats.Conn, subject string, body []byte) (*nats.Msg, error) {
	return testnats.ReadWithin(h.ctx, reads, func(ctx context.Context) (*nats.Msg, error) {
		return conn.RequestWithContext(ctx, subject, body)
	})
}
