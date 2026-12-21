package realhub_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/topology"
)

// Binary paths are rootpaths from the target's data, not programs from PATH.
var (
	serverPath  = flag.String("nats-server", "", "Bazel data path of nats-server 2.15.4")
	infraPath   = flag.String("envoy-infra", "", "Bazel data path of envoy-infra")
	calloutPath = flag.String("calloutd", "", "Bazel data path of calloutd")
)

// binaries are the three programs supplied by the Bazel target.
type binaries struct{ server, infra, callout string }

// bazelBinary refuses missing data, including a plain go test invocation, rather than skipping.
func bazelBinary(t *testing.T, flagName, path string) string {
	t.Helper()
	require.NotEmpty(t, path, "this test runs only under Bazel: -%s must name its data binary", flagName)
	path = testcheckout.Runfile(path)
	info, err := os.Stat(path)
	require.NoError(t, err, "this test runs only under Bazel: -%s data binary %s", flagName, path)
	require.False(t, info.IsDir(), "-%s names a directory", flagName)
	require.NotZero(t, info.Mode()&0o111, "-%s data binary is not executable", flagName)
	return path
}

// identity distinguishes a static nkey user from a service admitted through the callout.
type identity struct {
	name   string
	seeded bool
}

func service(name string) identity { return identity{name: name} }
func user(name string) identity    { return identity{name: name, seeded: true} }
func (id identity) String() string {
	if id.seeded {
		return "static user " + id.name
	}
	return id.name + " service"
}

// serviceKinds gives every callout service its own account and token.
var serviceKinds = []string{"topology", "jsread", "listener", "webhook-listener", "dispatch", "daemon"}

const (
	jsAPI          = "$JS.API."
	revisionsInbox = natsgrant.ReplyRoot + ".rig"
	dispatchHost   = "realhub-dispatch"
	createSubject  = jsAPI + "CONSUMER.CREATE." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable + "." + topology.CIRevisionsSubjectPrefix + ">"
	pullSubject    = jsAPI + "CONSUMER.MSG.NEXT." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable
	directSubject  = jsAPI + "DIRECT.GET." + topology.CIRevisionsStream
	getSubject     = jsAPI + "STREAM.MSG.GET." + topology.CIRevisionsStream
	deleteSubject  = jsAPI + "CONSUMER.DELETE." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable
)

// hub is one external three-member cluster (processhub) with this test's static users, admin,
// revisions and topology, beside the callout's services, each with its own token. No linked server
// is started by this fixture.
type hub struct {
	*processhub.Hub
	infra  string
	dir    string
	seeds  map[string]string
	tokens map[string]string
	// urls and monitors are the Hub's URLs and Monitors, by the names the steps read.
	urls, monitors []string
}

// newHub writes the static users' seeds and the services' tokens into a temporary directory of its
// own and starts the cluster with those users.
func newHub(t *testing.T, bin binaries, cutConsumerCreate bool) *hub {
	t.Helper()
	h := &hub{infra: bin.infra, dir: t.TempDir(), seeds: map[string]string{}, tokens: map[string]string{}}
	keys := testnats.NewCalloutKeys(t)
	seededGrant := natsgrant.Topology()
	if cutConsumerCreate {
		before := len(seededGrant.Publish)
		seededGrant.Publish = slices.DeleteFunc(seededGrant.Publish, func(subject string) bool {
			return strings.HasPrefix(subject, jsAPI+"CONSUMER.CREATE.")
		})
		require.Less(t, len(seededGrant.Publish), before, "the seeded-user control must actually cut CONSUMER.CREATE")
	}
	grants := []struct {
		name  string
		grant natsgrant.Permissions
	}{
		{"admin", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}},
		{"revisions", natsgrant.Permissions{
			Publish: []string{topology.CIRevisionsSubjectPrefix + ">", pullSubject,
				"$JS.ACK." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable + ".>"},
			Subscribe: []string{revisionsInbox + ".>"},
		}},
		{"topology", seededGrant},
	}
	var users []testnats.StaticUser
	var adminSeed string
	for _, row := range grants {
		require.Empty(t, row.grant.PublishDeny, "StaticUser cannot render a deny list")
		require.Empty(t, row.grant.SubscribeDeny, "StaticUser cannot render a deny list")
		seed, public := testnats.User(t)
		path := filepath.Join(h.dir, row.name+".seed")
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		h.seeds[row.name] = path
		if row.name == "admin" {
			adminSeed = seed
		}
		users = append(users, testnats.StaticUser{NKey: public, Publish: row.grant.Publish, Subscribe: row.grant.Subscribe})
	}
	require.NoError(t, os.Mkdir(filepath.Join(h.dir, "tokens"), 0o700))
	for _, kind := range append(slices.Clone(serviceKinds), "unlisted") {
		path := filepath.Join(h.dir, "tokens", account(kind))
		require.NoError(t, os.WriteFile(path, []byte(rand.Text()+"\n"), 0o600))
		h.tokens[kind] = path
	}
	h.Hub = processhub.Start(t, processhub.Config{
		Binaries:      processhub.Binaries{Server: bin.server, Calloutd: bin.callout},
		Name:          "realhub",
		Keys:          keys,
		Authorization: testnats.CalloutAuthorization(keys, users...),
		AdminSeed:     adminSeed,
	})
	h.urls, h.monitors = h.URLs, h.Monitors
	return h
}

func account(kind string) string { return "system:serviceaccount:realhub:" + kind }

// startCallout lists all six kinds unless this is the missing-topology-entry control.
func (h *hub) startCallout(t *testing.T, omitTopology bool, flags ...string) {
	t.Helper()
	var entries []string
	for _, kind := range serviceKinds {
		if omitTopology && kind == "topology" {
			continue
		}
		machine := "-"
		switch kind {
		case "listener", "webhook-listener":
			machine = "realhub-" + kind
		case "dispatch":
			machine = dispatchHost
		}
		entries = append(entries, kind+"/"+machine+"/*="+account(kind))
	}
	args := []string{"-services", strings.Join(entries, " "), "-service-tokens", filepath.Join(h.dir, "tokens")}
	require.NoError(t, h.StartCallout(t, append(args, flags...)...))
}

func (h *hub) stopCallout(t *testing.T) { h.StopCallout(t) }

// metaLeader is the server name of the JetStream meta leader, as member from's /jsz names it.
func (h *hub) metaLeader(t *testing.T, from int) string {
	t.Helper()
	var info struct {
		Meta struct {
			Leader string
		} `json:"meta_cluster"`
	}
	require.NoError(t, h.Monitor(from, "/jsz", &info))
	require.NotEmpty(t, info.Meta.Leader, "member n%d's /jsz names no meta leader", from+1)
	return info.Meta.Leader
}

// follower is the first member that is not the meta leader member n1 names.
func (h *hub) follower(t *testing.T) int {
	t.Helper()
	leader := h.metaLeader(t, 0)
	for i := range h.monitors {
		if fmt.Sprintf("n%d", i+1) != leader {
			return i
		}
	}
	t.Fatalf("every member is the meta leader %s", leader)
	return -1
}

// stop stops member i (SIGSTOP) and returns continueAfter, whose first call continues the member
// (SIGCONT) once its duration has passed. t's cleanup stops that timer and continues the member
// itself, waiting for a continue already under way, so neither a continue nor its error comes
// after t ends. A stopped member sends nothing, its STATSZ included, and answers nothing, but its
// peers keep its routes: a peer closes a route as stale only at its third ping with no answer, at
// least 60 s after the route registers (firstPingInterval, routeMaxPingInterval and
// processPingTimer, server/server.go:57, server/route.go:144 and server/client.go:6230 of v2.15.4).
func (h *hub) stop(t *testing.T, i int) (continueAfter func(time.Duration)) {
	t.Helper()
	process := h.Members[i].Cmd.Process
	require.NoError(t, process.Signal(syscall.SIGSTOP))
	t.Logf("$ kill -STOP <member n%d>", i+1)
	var continued sync.Once
	resume := func() {
		continued.Do(func() {
			if err := process.Signal(syscall.SIGCONT); err != nil {
				t.Errorf("continue member n%d: %v", i+1, err)
				return
			}
			t.Logf("$ kill -CONT <member n%d>", i+1)
		})
	}
	var mu sync.Mutex
	var timer *time.Timer
	t.Cleanup(func() {
		mu.Lock()
		if timer != nil {
			timer.Stop()
		}
		mu.Unlock()
		resume()
	})
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		if timer == nil {
			t.Logf("member n%d continues in %s", i+1, d)
			timer = time.AfterFunc(d, resume)
		}
	}
}

func (h *hub) request(reads *testnats.ReadLimit, conn *nats.Conn, subject string, body []byte) (*nats.Msg, error) {
	return h.Request(reads, conn, subject, body)
}

// reloadPoolSize rewrites member i's cluster block with a route pool of size connections, sends
// the member its reload signal, and returns once each other member holds size pooled routes to it,
// none of them one it held before. A member whose pool size changes closes each of its pooled
// routes and dials them again (server/reload.go:3544-3570 of v2.15.4), and each peer registers the
// first of them anew (internal/topology's IsMomentary). Each other member, not only one, so that
// a request through any member reaches the meta leader and its answer comes back over routes in
// place. A pooled route is one /routez names with member i's server name and no account, which
// leaves out the route nats-server pins to the system account beside the pool
// (server/opts.go:6276-6291). A member can hold none before the reload: a duplicate route closed in
// the cluster's first second empties its pool until the peer dials again, behind a placement probe
// that passed (awaitCluster).
func (h *hub) reloadPoolSize(t *testing.T, i, size int) {
	t.Helper()
	pooled := func(member int) ([]uint64, error) {
		routes, err := h.Routes(member, "")
		var rids []uint64
		for _, route := range routes {
			if route.RemoteName == fmt.Sprintf("n%d", i+1) && route.Account == "" {
				rids = append(rids, route.Rid)
			}
		}
		return rids, err
	}
	before := map[int][]uint64{}
	for member := range h.monitors {
		if member == i {
			continue
		}
		rids, err := pooled(member)
		require.NoError(t, err)
		before[member] = rids
	}
	held, err := os.ReadFile(h.Confs[i])
	require.NoError(t, err)
	conf := strings.Replace(string(held), "cluster {\n", fmt.Sprintf("cluster {\n  pool_size: %d\n", size), 1)
	require.NotEqual(t, string(held), conf, "member n%d's configuration holds no cluster block", i+1)
	require.NoError(t, os.WriteFile(h.Confs[i], []byte(conf), 0o600))
	t.Logf("$ kill -HUP <member n%d>, its cluster block now naming pool_size: %d", i+1, size)
	require.NoError(t, h.Members[i].Cmd.Process.Signal(syscall.SIGHUP))
	h.Members[i].WaitForOutput(t, "Reloaded server configuration")
	for member := range before {
		testwait.Until(t, fmt.Sprintf("member n%d's %d pooled routes to n%d registered again", member+1, size, i+1), func() (string, bool) {
			rids, err := pooled(member)
			if err != nil {
				return err.Error(), false
			}
			again := len(rids) == size && !slices.ContainsFunc(rids, func(rid uint64) bool { return slices.Contains(before[member], rid) })
			return fmt.Sprintf("pooled routes %v, %v before the reload", rids, before[member]), again
		})
	}
}

// probe observes asynchronous errors on its connection, not just request timeouts.
type probe struct {
	conn   *nats.Conn
	id     identity
	inbox  string
	errors chan error
}

func (h *hub) open(t *testing.T, id identity) *probe {
	t.Helper()
	return h.connect(t, id, h.urls[0])
}

func (h *hub) connect(t *testing.T, id identity, server string) *probe {
	t.Helper()
	p := &probe{id: id, inbox: "_INBOX", errors: make(chan error, 64)}
	switch id.name {
	case "topology":
		p.inbox = natsgrant.TopologyInbox
	case "jsread":
		p.inbox = natsgrant.JSReadInbox
	case "revisions":
		p.inbox = revisionsInbox
	}
	opts := []nats.Option{nats.Name(t.Name() + "/" + id.String()),
		nats.CustomInboxPrefix(p.inbox), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { p.errors <- err })}
	if id.seeded {
		option, err := nats.NkeyOptionFromSeed(h.seeds[id.name])
		require.NoError(t, err)
		opts = append(opts, option)
	} else {
		token, err := os.ReadFile(h.tokens[id.name])
		require.NoError(t, err)
		opts = append(opts, nats.UserInfo(natscred.ServiceUser, strings.TrimSpace(string(token))))
	}
	var err error
	p.conn, err = testnats.ConnectSeed(t, server, "", opts...)
	require.NoError(t, err, "connect as %s with inbox %s", id, p.inbox)
	t.Cleanup(p.conn.Close)
	t.Logf("$ NATS connect %s as %s, inbox %s", server, id, p.inbox)
	return p
}

// body encodes a raw JetStream request body; nil means the empty request.
func body(t *testing.T, value any) []byte {
	t.Helper()
	if value == nil {
		return nil
	}
	if data, raw := value.([]byte); raw {
		return data
	}
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func (p *probe) request(t *testing.T, subject string, value any) *nats.Msg {
	t.Helper()
	data := body(t, value)
	t.Logf("$ NATS request as %s, inbox %s: %s %s", p.id, p.inbox, subject, data)
	msg, err := p.conn.RequestWithContext(testwait.Context(t), subject, data)
	require.NoError(t, err, "%s request to %s", p.id, subject)
	t.Logf("reply subject=%s reply=%s headers=%v\n%s", msg.Subject, msg.Reply, msg.Header, msg.Data)
	return msg
}

// api also requires a successful JetStream API response before decoding its result.
func (p *probe) api(t *testing.T, subject string, value, into any) {
	t.Helper()
	msg := p.request(t, subject, value)
	var answer struct {
		Error *json.RawMessage `json:"error"`
	}
	require.NoError(t, json.Unmarshal(msg.Data, &answer))
	require.Nil(t, answer.Error, "JetStream API refused %s: %s", subject, msg.Data)
	if into != nil {
		require.NoError(t, json.Unmarshal(msg.Data, into))
	}
}

// refused passes only on an explicit asynchronous publish permission violation for this subject.
// A reply, a different error, or the test deadline without that violation fails the case.
func (p *probe) refused(t *testing.T, subject string, value any) {
	t.Helper()
	inbox := p.inbox + ".probe." + rand.Text()
	replies := make(chan *nats.Msg, 1)
	sub, err := p.conn.ChanSubscribe(inbox, replies)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	require.NoError(t, p.conn.FlushWithContext(testnats.Context(t)))
	data := body(t, value)
	t.Logf("$ NATS request as %s, inbox %s: %s %s", p.id, p.inbox, subject, data)
	require.NoError(t, p.conn.PublishRequest(subject, inbox, data))
	select {
	case err := <-p.errors:
		t.Logf("async error: %v", err)
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
		require.Contains(t, err.Error(), "Publish to "+strconv.Quote(subject))
	case msg := <-replies:
		t.Fatalf("request was answered, not refused: headers=%v data=%s", msg.Header, msg.Data)
	case <-testwait.Context(t).Done():
		t.Fatal("no asynchronous permission violation was observed; a timeout proves no refusal")
	}
	require.NoError(t, p.conn.FlushWithContext(testnats.Context(t)))
	select {
	case msg := <-replies:
		t.Fatalf("refused request also received a reply: %s", msg.Data)
	default:
	}
}

// dispatchPulls reports the grant at test time, including deny entries, rather than assuming
// that a serving Dispatch either has or lacks a binding of the declared durable.
func dispatchPulls() bool {
	grant := natsgrant.Dispatch(dispatchHost)
	admits := func(pattern string) bool { return bus.SubjectContains(pattern, pullSubject) }
	return slices.ContainsFunc(grant.Publish, admits) && !slices.ContainsFunc(grant.PublishDeny, admits)
}

// cleanEnvironment prevents an inherited credential, server or naming mode changing a case.
var cleanEnvironment = processhub.CleanEnvironment

// result keeps the shipped command's separate outputs, real exit code and wall time.
type result struct {
	stdout, stderr string
	exit           int
	elapsed        time.Duration
}

// runCommand runs path with args and env, and hands each whole line of its stderr to stderrLine,
// where that is not nil, as the program writes it.
func runCommand(t *testing.T, path string, args, env []string, stderrLine func(string)) result {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), path, args...)
	cmd.Env = env
	var stdout bytes.Buffer
	stderr := &lineWriter{line: stderrLine}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	t.Logf("$ %s", cmd.String())
	start := time.Now()
	err := cmd.Run()
	got := result{stdout: stdout.String(), stderr: stderr.String(), elapsed: time.Since(start)}
	if err != nil {
		var exited *exec.ExitError
		require.ErrorAs(t, err, &exited, "run data binary")
		got.exit = exited.ExitCode()
	}
	t.Logf("stdout:\n%sstderr:\n%sexit status: %d; elapsed: %s", got.stdout, got.stderr, got.exit, got.elapsed)
	return got
}

// lineWriter keeps what is written to it and hands each whole line, without its newline, to line,
// where that is not nil. It keeps its bytes in a field rather than embedding a bytes.Buffer: os/exec
// copies a pipe with io.Copy, which would take an embedded buffer's ReadFrom and never call Write.
type lineWriter struct {
	kept    bytes.Buffer
	line    func(string)
	partial []byte
}

func (w *lineWriter) String() string { return w.kept.String() }

func (w *lineWriter) Write(p []byte) (int, error) {
	w.kept.Write(p)
	if w.line == nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	for {
		end := bytes.IndexByte(w.partial, '\n')
		if end < 0 {
			return len(p), nil
		}
		w.line(string(w.partial[:end]))
		w.partial = w.partial[end+1:]
	}
}

// calloutFlags lists the names of the flags calloutd takes, from the flag list its -h prints. Go's
// flag package begins the line of each flag in that list with two spaces and a dash, and each line
// of usage text with spaces and a tab. Every calloutd this test drives takes -services, so output
// that lists no -services is no flag list: the case fails rather than reading it as a calloutd that
// lacks a flag.
func calloutFlags(t *testing.T, path string) []string {
	t.Helper()
	help := runCommand(t, path, []string{"-h"}, cleanEnvironment(), nil)
	var names []string
	for line := range strings.Lines(help.stdout + help.stderr) {
		rest, ok := strings.CutPrefix(line, "  -")
		if fields := strings.Fields(rest); ok && len(fields) != 0 {
			names = append(names, fields[0])
		}
	}
	require.Contains(t, names, "services", "calloutd -h printed no flag list")
	return names
}

// topology runs every apply/check through the shipped program, with exactly one credential file.
func (h *hub) topology(t *testing.T, word string, id identity, mode string, extra ...string) result {
	t.Helper()
	return h.topologyThrough(t, h.urls, nil, word, id, mode, extra...)
}

// topologyThrough is topology with --servers naming servers alone, handing each line of the
// program's stderr to stderrLine, where that is not nil, as the program writes it.
func (h *hub) topologyThrough(t *testing.T, servers []string, stderrLine func(string), word string, id identity, mode string, extra ...string) result {
	t.Helper()
	args := []string{"topology", word, "--servers", strings.Join(servers, ",")}
	if id.seeded {
		args = append(args, "--seed-file", h.seeds[id.name])
	} else {
		args = append(args, "--token-file", h.tokens[id.name])
	}
	env := cleanEnvironment()
	if mode != "" {
		env = append(env, "ENVOY_CONSUMER_NAMES="+mode)
		t.Logf("ENVOY_CONSUMER_NAMES=%s", mode)
	} else {
		t.Log("ENVOY_CONSUMER_NAMES is unset")
	}
	return runCommand(t, h.infra, append(args, extra...), env, stderrLine)
}

func (got result) want(t *testing.T, exit int, lines ...string) {
	t.Helper()
	require.Equal(t, exit, got.exit)
	want := ""
	if len(lines) != 0 {
		want = strings.Join(lines, "\n") + "\n"
	}
	require.Equal(t, want, got.stdout)
}
