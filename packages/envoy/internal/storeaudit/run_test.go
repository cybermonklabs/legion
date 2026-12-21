package storeaudit_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/storesites"
)

// The hubs a run's account holds (dispatch://INFRA-9444/spec, "The hubs").
const (
	firstHub   = "first"
	emptyHub   = "empty"
	appliedHub = "applied"
	controlHub = "control"
)

// run is one run: a process of the register under settings, on a hub of its own account, in one
// build, started, served, driven and restarted once.
type run struct {
	process  storesites.Process
	settings storesites.Settings
	hub      string
	build    build
	// serving is how long a start waits for the serving point before it goes on without it: a
	// process that waits for a store it needs serves no point.
	serving time.Duration
	// grant names the grant the run's calloutd answers with, for the report: "" is the release's.
	grant string
	// grants is the directory the run's calloutd reads its grants from (calloutd -service-grants),
	// "" for the release's grant of each service.
	grants string
	// during, where set, is called once for each start, after its events and its window, while the
	// process still runs.
	during func(t *testing.T, start int, s *started)
	// starts is how many times the run starts the process, 0 for a start and its one restart.
	starts int
	// withoutAdded leaves the register's added settings out of the launch, but for the rig's
	// connection settings (connectionSetting).
	withoutAdded bool
	// hold, where set, is how long a served start runs after its events, in place of the window.
	hold time.Duration
}

// operatorMade is the setting the switch reads.
const operatorMade = "ENVOY_STREAMS_OPERATOR_MADE"

// productionRun is p's run under its production settings, with the switch on or unset.
func productionRun(p storesites.Process, hub string, b build, switched bool) run {
	settings := maps.Clone(p.Settings)
	if switched {
		settings[operatorMade] = "1"
	} else {
		settings[operatorMade] = ""
	}
	return run{process: p, settings: settings, hub: hub, build: b, serving: 90 * time.Second}
}

// window is how long a start runs after its serving point, or after the start where it has none:
// at least the readiness probe's period times its failure threshold, and a pass of the listeners'
// keeper and bucket monitor (keeperPass), with a margin for the last pass to answer. Each store
// wait retries every 2 s (cmd/listener's bucketWaitInterval), so it covers two of its retries.
func (r run) window(t *testing.T) time.Duration {
	t.Helper()
	window := keeperPass
	if probe := r.process.Readiness; probe != nil {
		period, err := time.ParseDuration(probe.Period)
		if err != nil {
			t.Fatalf("the register's readiness period of %s, %q: %v", r.process.Name, probe.Period, err)
		}
		window = max(window, period*time.Duration(probe.FailureThreshold))
	}
	return window + 10*time.Second
}

// keeperPass is the interval of the listeners' keeper (internal/bus defaultKeepInterval) and
// bucket monitor's log (cmd/listener missingBucketLogInterval).
const keeperPass = 30 * time.Second

// result is what a run showed, its report line's fields.
type result struct {
	Process     string              `json:"process"`
	Build       build               `json:"build"`
	Command     []string            `json:"command"`
	Settings    map[string]string   `json:"settings"`
	Hub         string              `json:"hub"`
	Account     string              `json:"account"`
	AccountRead []string            `json:"account_read"`
	Grant       string              `json:"grant"`
	Starts      []startReport       `json:"starts"`
	Events      []string            `json:"events"`
	Writes      map[string][]string `json:"writes"`
	Requested   []string            `json:"requested"`
	Sites       []string            `json:"sites,omitempty"`
	Unrecorded  []string            `json:"unrecorded,omitempty"`
	Readiness   []string            `json:"failed_readiness_reads"`
	Waited      []string            `json:"stores_named"`
	Binds       []string            `json:"binds"`
	Fill        []string            `json:"fill,omitempty"`
	// AccountProblems are the connections the account read refuses.
	AccountProblems []string `json:"account_problems,omitempty"`
	// Took is the run's time, from its listen to its report.
	Took      string `json:"took"`
	reached   map[storesites.SiteKey]bool
	requested map[storeVerb]bool
	// records are the storeaudit pass's records, nil in the untagged pass.
	records []siteRecord
}

// startReport is one start of a run's process.
type startReport struct {
	ServedAfter string `json:"served_after,omitempty"`
	Exited      bool   `json:"exited_before_stop"`
	ExitCode    int    `json:"exit_code"`
}

// storeVerb is one store request: its store ("" for the names and the list) and its verb.
type storeVerb struct {
	store string
	verb  storesites.Verb
}

func (s storeVerb) String() string { return string(s.verb) + " " + s.store }

// The three sources of a write (dispatch://INFRA-9444/spec, "What the target reads").
const (
	sourceAuditEvents = "audit events"
	sourceSubscriber  = "request subscriber"
	sourceViolations  = "permissions violations"
)

// writes is how many writes the run shows, from every source.
func (res *result) writes() int {
	n := 0
	for _, w := range res.Writes {
		n += len(w)
	}
	return n
}

// execute runs r on acc, whose stores the caller has made, and logs its report line.
func (c *cluster) execute(t *testing.T, list storesites.List, acc *runAccount, r run, fill []string) *result {
	t.Helper()
	grant := r.grant
	if grant == "" {
		grant = "release"
	}
	res := &result{Process: r.process.Name, Build: r.build, Command: r.process.Command, Settings: r.settings, Hub: r.hub,
		Account: acc.name, Grant: grant, Writes: map[string][]string{}, Fill: fill}
	ran := time.Now()
	defer func() {
		res.Took = time.Since(ran).Round(time.Second).String()
		line, err := json.Marshal(res)
		if err != nil {
			t.Errorf("encode the report line: %v", err)
		}
		t.Logf("report %s", line)
	}()
	listening := c.listen(t, acc)
	marks := c.outputMarks()
	dir := t.TempDir()
	id := identityOf(r.process, r.settings)
	tokens := filepath.Join(dir, "tokens")
	if err := os.Mkdir(tokens, 0o700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(tokens, id.serviceAccount)
	if err := os.WriteFile(token, []byte(rand.Text()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := connectionSettings{natsURLs: strings.Join(c.URLs, ","), tokenFile: token, home: homeDir(t),
		sitesFile: filepath.Join(dir, "sites.jsonl"), withAdded: !r.withoutAdded, redelivery: "10s"}
	if r.process.Command[0] == "envoy-dispatch" {
		conn.database = dispatchDatabase(t)
		conn.github = githubStandIn(t)
	}
	l := newLaunch(t, r.process, r.settings, r.build, conn)
	began := time.Now()
	other := acc
	for _, a := range c.accounts {
		if a != acc {
			other = a
			break
		}
	}
	c.startCallout(t, other, tokens, r.grants, []string{id.entry()})
	stores := storeNames(list)
	starts := r.starts
	if starts == 0 {
		starts = 2
	}
	for i := range starts {
		name := fmt.Sprintf("%s %s %s start %d", r.process.Name, r.build, acc.name, i+1)
		s := l.start(t, name)
		report := startReport{}
		served := false
		if r.process.ServingPoint != "" {
			if after, ok := l.servingPoint(s, r.serving); ok {
				served = true
				report.ServedAfter = after.Round(time.Millisecond).String()
			}
		}
		stop := make(chan struct{})
		var failures <-chan []string
		if served {
			failures = l.readiness(t, s, stop)
		}
		if i == 0 && served {
			res.Events = append(res.Events, c.drive(t, list, acc, r, l, s)...)
		}
		if r.process.ServingPoint == "" {
			select {
			case <-s.Exited:
			case <-time.After(3 * time.Minute):
			}
		} else {
			end := time.Now().Add(r.window(t))
			if served && r.hold > 0 {
				end = time.Now().Add(r.hold)
			}
			if !served {
				// A start that served no point within r.serving has run since it began: it runs on
				// to one window from its start, and no further.
				end = s.began.Add(r.window(t))
			}
			wait := time.NewTimer(time.Until(end))
			select {
			case <-wait.C:
			case <-s.Exited:
			}
			wait.Stop()
		}
		if r.during != nil {
			r.during(t, i, s)
		}
		close(stop)
		if failures != nil {
			res.Readiness = append(res.Readiness, <-failures...)
		}
		report.Exited = s.exited()
		s.stop(t)
		if state := s.Cmd.ProcessState; state != nil {
			report.ExitCode = state.ExitCode()
		}
		res.Starts = append(res.Starts, report)
		res.Waited = append(res.Waited, namingLines(s.Output.String(), stores)...)
		t.Logf("%s, its output's last lines:\n%s", name, lastLines(s.Output.String(), 60))
	}
	c.StopCallout(t)
	// The answers to the last requests are on their way to the admin.
	if err := listening.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	c.readAccount(t, res, acc, id, began)
	res.requested = map[storeVerb]bool{}
	c.readWrites(t, res, listening, marks, acc)
	for request := range res.requested {
		res.Requested = append(res.Requested, request.String())
	}
	slices.Sort(res.Requested)
	if r.build == storeaudit {
		records := readRecords(t, conn.sitesFile)
		res.records = records
		res.Unrecorded = unrecorded(res.requested, records)
		res.reached = attribute(t, list, r.process, records)
		for key := range res.reached {
			res.Sites = append(res.Sites, key.String())
		}
		slices.Sort(res.Sites)
	}
	res.Binds = c.consumersOf(t, acc)
	return res
}

// readAccount reads each connection of every account opened since the run's calloutd started, and
// keeps each one of the run's process or of the run's account: a connection of the process in
// another account, or one in the account that is neither the process's nor the target's own
// users', fails the run (Decision 7).
func (c *cluster) readAccount(t *testing.T, res *result, acc *runAccount, id identity, since time.Time) {
	t.Helper()
	for _, conn := range c.connections(t, since) {
		ours := strings.HasPrefix(conn.Name, "storeaudit ")
		process := conn.User == id.user()
		if !process && conn.Account != acc.name {
			continue
		}
		res.AccountRead = append(res.AccountRead, fmt.Sprintf("%s cid %d %q user %s in %s", conn.Server, conn.CID, conn.Name, conn.User, conn.Account))
		switch {
		case process && conn.Account != acc.name:
			res.AccountProblems = append(res.AccountProblems, fmt.Sprintf("the process's connection %d on %s is in %s", conn.CID, conn.Server, conn.Account))
		case !process && !ours:
			res.AccountProblems = append(res.AccountProblems, fmt.Sprintf("connection %d on %s (%q, user %s) is neither the process's nor the target's own", conn.CID, conn.Server, conn.Name, conn.User))
		}
	}
}

// readWrites reads the run's three sources: its account's audit events and stream requests, as
// the admin's subscriptions took them, and the members' permissions violation lines of its
// account since marks. Each records the store requests it shows, and each write.
func (c *cluster) readWrites(t *testing.T, res *result, l *listening, marks []int, acc *runAccount) {
	t.Helper()
	for _, msg := range l.events.all() {
		var event struct {
			Subject string `json:"subject"`
			Server  string `json:"server"`
			Client  struct {
				Name    string `json:"name"`
				Account string `json:"acc"`
			} `json:"client"`
		}
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			t.Errorf("read an audit event: %v: %s", err, msg.Data)
			continue
		}
		if strings.HasPrefix(event.Client.Name, "storeaudit ") || strings.HasSuffix(event.Client.Name, "/hub admin") {
			continue
		}
		if request, ok := streamRequest(event.Subject); ok {
			res.requested[request] = true
			if request.verb.Write() {
				res.Writes[sourceAuditEvents] = append(res.Writes[sourceAuditEvents], fmt.Sprintf("%s by %q on %s", request, event.Client.Name, event.Server))
			}
		}
	}
	for _, msg := range l.requests.all() {
		if request, ok := streamRequest(msg.Subject); ok {
			res.requested[request] = true
			if request.verb.Write() {
				res.Writes[sourceSubscriber] = append(res.Writes[sourceSubscriber], request.String())
			}
		}
	}
	for _, line := range c.violations(marks, acc.name) {
		_, quoted, found := strings.Cut(line, "Subject ")
		if !found {
			continue
		}
		subject, err := strconv.Unquote(strings.TrimSpace(quoted))
		if err != nil {
			continue
		}
		if request, ok := streamRequest(subject); ok {
			res.requested[request] = true
			if request.verb.Write() {
				res.Writes[sourceViolations] = append(res.Writes[sourceViolations], line)
			}
		}
	}
}

// streamRequest is the store request of a $JS.API.STREAM. subject.
func streamRequest(subject string) (storeVerb, bool) {
	rest, ok := strings.CutPrefix(subject, "$JS.API.STREAM.")
	if !ok {
		return storeVerb{}, false
	}
	verb, store, _ := strings.Cut(rest, ".")
	if verb == "MSG" || verb == "LEADER" || verb == "PEER" {
		second, stream, _ := strings.Cut(store, ".")
		verb, store = verb+"."+second, stream
	}
	return storeVerb{store: store, verb: storesites.Verb(verb)}, true
}

// storeNames are the names a process's output can give a store of the register: the stream's, and
// a bucket's own.
func storeNames(list storesites.List) []string {
	var names []string
	for _, s := range list.Stores {
		names = append(names, s.Name)
		if bucket, ok := strings.CutPrefix(s.Name, "KV_"); ok {
			names = append(names, bucket)
		}
	}
	return names
}

// namingLines are the lines of out that name one of the stores.
func namingLines(out string, stores []string) []string {
	var lines []string
	for line := range strings.Lines(out) {
		for _, store := range stores {
			if strings.Contains(line, store) {
				lines = append(lines, strings.TrimSpace(line))
				break
			}
		}
	}
	return lines
}

// drive drives each event of the register that r's process's sites name, once its first start
// serves, and answers each it drove: a failure names an event the rig has no driver for.
func (c *cluster) drive(t *testing.T, list storesites.List, acc *runAccount, r run, l *launch, s *started) []string {
	t.Helper()
	var driven []string
	for _, event := range list.Events {
		if event.Process != r.process.Name {
			continue
		}
		switch event.Name {
		case "reconnect":
			n := c.kick(t, acc.name, l.id.user())
			time.Sleep(10 * time.Second)
			driven = append(driven, fmt.Sprintf("reconnect: %d connections dropped", n))
		case "role-routed-outbox":
			driven = append(driven, "role-routed-outbox: "+c.claimRole(t, acc)+", "+roleRoutedComment(t, s))
		default:
			t.Errorf("the register names the event %s of %s, which the rig has no driver for", event.Name, event.Process)
		}
	}
	return driven
}

// auditRole is the role the driven comment mentions.
const auditRole = "reviewer"

// claimRole puts, as acc's admin, a claim of auditRole held by a session no listener serves, so
// the outbox's routing of the mention reads the role's claim and then its holder's session record
// (roles.Buckets.Holder). It publishes to the bucket's subject, which sends no JetStream API
// request the run's sources would count; where the account holds no role bucket, nothing answers.
func (c *cluster) claimRole(t *testing.T, acc *runAccount) string {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	claim := fmt.Sprintf(`{"holder_session_id":"storeaudit-holder","claimed_at":%d}`, time.Now().UnixMilli())
	ack, err := conn.Request("$KV."+bus.RoleClaimBucket+"."+auditRole, []byte(claim), 10*time.Second)
	if err != nil {
		return fmt.Sprintf("no claim of %s: %v", auditRole, err)
	}
	return fmt.Sprintf("claimed %s: %s", auditRole, ack.Data)
}

// roleRoutedComment posts, through Dispatch's API as a person, an issue's comment that mentions a
// role, which Dispatch's outbox routes by the role's claim (outbox.resolveRole): its first read of
// the role and session buckets.
func roleRoutedComment(t *testing.T, s *started) string {
	t.Helper()
	send := func(method, path, body string) (int, string) {
		request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(s.port)+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", "storeaudit")
		request.Header.Set("Content-Type", "application/json")
		response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
		if err != nil {
			return 0, err.Error()
		}
		defer response.Body.Close()
		var answer bytes.Buffer
		_, _ = answer.ReadFrom(response.Body)
		return response.StatusCode, answer.String()
	}
	var out []string
	status, body := send(http.MethodPost, "/api/v1/projects", `{"key":"AUDIT","name":"Store audit"}`)
	out = append(out, fmt.Sprintf("project %d", status))
	status, body = send(http.MethodPost, "/api/v1/issues", `{"project":"AUDIT","title":"Role mention","spec":"A role is mentioned.","force":true}`)
	out = append(out, fmt.Sprintf("issue %d", status))
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal([]byte(body), &issue); err != nil || issue.Key == "" {
		t.Errorf("create the issue a role is mentioned on: %d %s", status, body)
		return strings.Join(out, ", ")
	}
	status, body = send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", `{"body":"Please read this.","mentions":[{"target":"role:`+auditRole+`"}]}`)
	out = append(out, fmt.Sprintf("comment %d", status))
	if status != http.StatusCreated && status != http.StatusOK {
		t.Errorf("post the role-routed comment: %d %s", status, body)
	}
	time.Sleep(5 * time.Second)
	return strings.Join(out, ", ")
}

// githubStandIn is a stand-in for GitHub's API that Dispatch's App calls: the webhook delivery
// list its redelivery sweep reads, checked against the App's key; any other call is answered 404.
func githubStandIn(t *testing.T) string {
	t.Helper()
	key, _ := githubtest.Key(t)
	return githubtest.NewWebhook(t, &key.PublicKey, appClientID, nil).URL()
}

// lastLines is the last n lines of out.
func lastLines(out string, n int) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
