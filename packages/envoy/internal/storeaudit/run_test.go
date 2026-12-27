package storeaudit_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

const (
	firstHub   = audit.FirstHub
	emptyHub   = audit.EmptyHub
	appliedHub = audit.AppliedHub
	controlHub = audit.ControlHub
)

type run struct {
	selected     audit.RunSelection
	required     audit.RunRequirements
	process      storesites.Process
	settings     storesites.Settings
	hub          string
	build        build
	serving      time.Duration
	grant        string
	grants       string
	during       func(t testing.TB, start int, s *started)
	sample       func(t testing.TB)
	withoutAdded bool
	floor        time.Duration
	until        func(out string) bool
	missing      map[string]missingMessage
	lacks        string
	names        func(line string) bool
	notes        []string
}

func selectedRun(t testing.TB, list storesites.List, scenario, process, variant, grant string, b build) run {
	t.Helper()
	selected, err := audit.SelectRun(list, scenario, process, variant, grant)
	if err != nil {
		t.Fatal(err)
	}
	p := processNamed(t, list, process)
	required, err := audit.Requirements(list, p, selected)
	if err != nil {
		t.Fatal(err)
	}
	return run{selected: selected, required: required, process: p, settings: selected.Settings, hub: selected.Hub, build: b, serving: 90 * time.Second}
}

func productionRun(p storesites.Process, hub string, b build, switched bool) run {
	return run{process: p, settings: audit.ProductionSettings(p, switched), hub: hub, build: b, serving: 90 * time.Second}
}

func (r run) window(list storesites.List) time.Duration {
	return audit.ObservationWindow(list, r.process.Name, r.settings)
}

// planned is how long start i is observed. Starts that must serve share the run's floor from their
// serving points, and the first takes the larger part: the events it drives there come before its
// window. Other starts have no such point, so the last one's window makes up the floor.
func (r run) planned(list storesites.List, i int) audit.ObservationPlan {
	plan, last := r.required.Plan(false), i == audit.RunStarts-1
	plan.Window = r.window(list)
	switch first := r.floor * 3 / 5; {
	case r.required.Serves && last:
		plan.Serving = max(plan.Serving, r.floor-first)
	case r.required.Serves:
		plan.Serving = max(plan.Serving, first)
	case last:
		plan.Window = max(plan.Window, r.floor-time.Duration(i)*plan.Window)
	}
	return plan
}

const (
	logPeriod  = audit.LogPeriod
	passMargin = audit.PassMargin
)

type result struct {
	audit.Report
	reached       map[storesites.SiteKey]bool
	requested     map[storeVerb]bool
	written       map[string]map[storeVerb]bool
	startsServe   bool
	readsJudged   bool
	tasks         map[string]string
	floor, lasted time.Duration
	sent          []streamObservation
	records       []siteRecord
	recordFiles   [][]siteRecord
	outbox        []watchedEvent
	waitedEach    [][]string
	remade        []string
}

type startReport = audit.StartReport

func countNaming(s *startReport, r run, output string, served time.Time) error {
	if r.lacks != "" {
		s.NamedServing = new(0)
	}
	if served.IsZero() {
		return nil
	}
	for _, store := range slices.Sorted(maps.Keys(r.missing)) {
		only := map[string]missingMessage{store: r.missing[store]}
		named, err := namedSince(output, func(line string) bool { return namesMissing(line, only) }, served)
		if err != nil {
			return err
		}
		at := make([]string, len(named))
		for i, moment := range named {
			at[i] = moment.UTC().Format(time.RFC3339Nano)
		}
		s.MissingNamed = append(s.MissingNamed, audit.StoreNaming{Store: store, Lines: len(at), At: at})
		if store == r.lacks {
			*s.NamedServing = len(at)
		}
	}
	return nil
}

type storeVerb struct {
	store string
	verb  storesites.Verb
}

func (s storeVerb) String() string { return string(s.verb) + " " + s.store }

func (s storeVerb) operation() audit.StoreOperation {
	return audit.StoreOperation{Store: s.store, Verb: s.verb}
}

const (
	sourceAuditEvents = "audit events"
	sourceSubscriber  = "request subscriber"
	sourceViolations  = "permissions violations"
)

func (c *cluster) execute(t testing.TB, list storesites.List, acc *runAccount, r run, fill []string) *result {
	t.Helper()
	grant := r.grant
	if grant == "" {
		grant = "release"
	}
	res := &result{Report: audit.Report{Process: r.process.Name, Build: r.build, Command: r.process.Command, Settings: r.settings, Hub: r.hub,
		Cluster: fmt.Sprintf("%s, whose start began %s after the test binary did and was ready %s later, its meta leader elected %s after its members were ready",
			c.name, c.began.Sub(binaryBegan).Round(time.Millisecond), c.ready.Sub(c.began).Round(time.Millisecond), c.Elected.Round(time.Millisecond)),
		Account: acc.name, Grant: grant, Writes: map[string][]string{}, Fill: fill, Notes: r.notes},
		written: map[string]map[storeVerb]bool{}, startsServe: r.required.Serves, readsJudged: r.required.Read, floor: r.floor}
	if r.floor > 0 {
		res.Floor = r.floor.String()
	}
	ran := time.Now()
	if r.build == storeaudit {
		if _, err := attributor(t, r.process.Command[0]); err != nil {
			t.Fatalf("storeaudit semantic index prerequisite: %v", err)
		}
	}
	defer func() {
		res.Took = time.Since(ran).Round(time.Second).String()
		line, err := json.Marshal(res)
		if err != nil {
			t.Errorf("encode the report line: %v", err)
		}
		t.Logf("report %s", line)
		keepRecord(t, audit.ReportRecord{Run: r.selected, Report: &res.Report})
	}()
	res.Stores = slices.Sorted(maps.Keys(c.streamsOf(t, acc)))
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
	res.Identity = builtAs(t, r.process, r.build, l.binary)
	res.Timing = l.timing
	retries := c.watchRetries(t, acc, marks, r, conn.database)
	if retries != nil {
		defer retries.close()
	}
	began := time.Now()
	c.startCallout(t, acc, tokens, r.grants, []string{id.entry()})
	stores := storeNames(list)
	var startedAt []time.Time
	var lasted time.Duration
	var output strings.Builder
	for i := range audit.RunStarts {
		name := fmt.Sprintf("%s %s %s start %d", r.process.Name, r.build, acc.name, i+1)
		recordPath := filepath.Join(dir, fmt.Sprintf("sites-%d.jsonl", i+1))
		if r.build == storeaudit {
			l.env["ENVOY_STOREAUDIT_SITES"] = recordPath
		}
		if retries != nil {
			retries.beginStart(t)
		}
		s := l.start(t, name)
		report := startReport{Began: s.began.UTC().Format(time.RFC3339Nano)}
		var until func() bool
		if r.until != nil {
			until = func() bool { return r.until(s.Output.String()) }
		}
		var servingUntil func() bool
		if !r.required.Serves {
			servingUntil = until
		}
		var served time.Time
		if after, ok := l.servingPoint(t, s, r.serving, servingUntil); ok {
			served = s.began.Add(after)
			report.ServedAfter = after.Round(time.Millisecond).String()
		} else if res.startsServe && !s.exited() {
			t.Fatalf("%s %s on the %s hub %s: start %d still served nothing at %s %s after it began, on a hub that lacks no store its start waits for; its output's last lines:\n%s",
				r.process.Name, r.build, r.hub, acc.name, i+1, r.process.ServingPoint, time.Since(s.began).Round(time.Millisecond), lastLines(s.Output.String(), 60))
		}
		from := s.began
		if !served.IsZero() {
			from = served
		}
		stop := make(chan struct{})
		var reads <-chan readinessReads
		if !served.IsZero() && r.required.Read {
			reads = l.readiness(t, s, stop)
			report.ReadinessRead = true
		}
		var drove driven
		var completed time.Time
		if i == 0 && !served.IsZero() {
			drove = c.drive(t, list, acc, r, l, s, retries, recordPath)
			completed = drove.complete(t)
			if !completed.IsZero() {
				report.EventsCompleted = completed.UTC().Format(time.RFC3339Nano)
			}
			res.Events, res.remade, res.Sessions, report.Gates = drove.events, drove.remade, drove.sessions, drove.gates
		}
		plan, reached := r.planned(list, i), s.began
		if !served.IsZero() {
			reached = time.Now()
		}
		if !completed.IsZero() {
			reached = completed
		}
		observed := audit.Observation{Barrier: audit.ObservationBarrier(!served.IsZero(), !completed.IsZero(), false), Plan: plan}
		end := reached.Add(observed.Plan.Window)
		if shared := from.Add(plan.Serving); r.floor > 0 && !served.IsZero() && shared.After(end) {
			end = shared
		}
		if floored := from.Add(r.floor - lasted); i == audit.RunStarts-1 && r.floor > 0 && floored.After(end) {
			end = floored
		}
		wait := time.NewTimer(time.Until(end))
		samples := time.NewTicker(sampleEvery)
		var check *time.Ticker
		var checks <-chan time.Time
		if until != nil {
			check = time.NewTicker(100 * time.Millisecond)
			checks = check.C
		}
		exited := s.Exited
		var namedAt time.Time
		var proof []audit.RetryProgress
		var holdEnded bool
		pollRetries := func() bool {
			if retries == nil || namedAt.IsZero() {
				return retries == nil
			}
			proof = retries.read(t, proof, s.Output.String())
			return len(proof) > 0 && !slices.ContainsFunc(proof, func(p audit.RetryProgress) bool { return !p.Complete() })
		}
	window:
		for {
			select {
			case <-wait.C:
				holdEnded = true
				if retries != nil && !namedAt.IsZero() {
					pollRetries()
				}
				break window
			case <-exited:
				if reads == nil && retries == nil {
					break window
				}
				exited = nil
			case <-samples.C:
				if r.sample != nil && !s.exited() {
					r.sample(t)
				}
				if retries == nil {
					continue
				}
				if !namedAt.IsZero() && pollRetries() && time.Since(namedAt) >= r.required.Hold {
					break window
				}
				if until, ok := retries.holdUntil(t, proof, namedAt); ok && until.After(end) {
					end = until
					wait.Reset(time.Until(end))
				}
			case <-checks:
				if !until() {
					continue
				}
				report.NamedAfter = time.Since(s.began).Round(time.Millisecond).String()
				namedAt = time.Now()
				if retries != nil {
					proof = retries.baseline(t, s.Output.String())
					namedAt, _ = time.Parse(time.RFC3339Nano, proof[0].NamedAt)
					check.Stop()
					checks = nil
					continue
				}
				if r.required.Hold <= 0 {
					break window
				}
				wait.Reset(r.required.Hold)
				check.Stop()
				checks = nil
			}
		}
		samples.Stop()
		wait.Stop()
		if check != nil {
			check.Stop()
		}
		if retries != nil {
			if namedAt.IsZero() {
				proof = retries.read(t, []audit.RetryProgress{{}}, s.Output.String())
				report.Retries = proof
				t.Errorf("%s start %d never named %s before its observation deadline: initial/final event attempts %+v", r.process.Name, i+1, r.lacks, proof)
			} else {
				pollRetries()
				report.Retries = proof
				if len(proof) == 0 || slices.ContainsFunc(proof, func(p audit.RetryProgress) bool { return !p.Complete() }) {
					t.Errorf("%s start %d ended its observation window before two retries of %s: initial/final event attempts %+v (deadline reached %t)", r.process.Name, i+1, r.lacks, proof, holdEnded)
				}
			}
		}
		if r.required.Serving > 0 && !served.IsZero() {
			deadline := served
			if namedAt.After(served) {
				deadline = namedAt
			}
			testwait.Holds(time.Until(deadline.Add(2*logPeriod+passMargin)), 100*time.Millisecond, func() bool {
				named, err := namedSince(s.Output.String(), r.names, served)
				return s.exited() || (err == nil && len(named) >= 2 && time.Since(served) >= 2*logPeriod)
			})
		}
		if r.required.Serving > 0 && served.IsZero() && !s.exited() && l.serves(s) {
			t.Errorf("%s start %d serves on the hub that lacks %s, a store the rig takes no start to serve without (startNeeds)", r.process.Name, i+1, r.lacks)
		}
		if !namedAt.IsZero() {
			report.NamingHold = time.Since(namedAt).Round(time.Millisecond).String()
		}
		if until != nil && (!namedAt.IsZero() || until()) {
			observed.Barrier, observed.Plan.Window, reached = audit.BarrierNamed, r.required.Plan(true).Window, cmp.Or(namedAt, time.Now())
		}
		if r.during != nil {
			r.during(t, i, s)
		}
		close(stop)
		if reads != nil {
			read := <-reads
			res.Readiness = append(res.Readiness, read.failed...)
			report.ReadinessReads = read.count
			if read.count > 0 {
				report.FirstRead, report.LastRead = read.first.UTC().Format(time.RFC3339Nano), read.last.UTC().Format(time.RFC3339Nano)
			}
		}
		report.Exited = s.stop(t)
		report.Ended = s.ended.UTC().Format(time.RFC3339Nano)
		report.PeriodCapLine = periodCapLine(s.beforeStop(), l.timing)
		lasted += s.ended.Sub(from)
		if err := countNaming(&report, r, s.beforeStop(), served); err != nil {
			t.Error(err)
		}
		observed.Reached, observed.Lasted = reached.UTC().Format(time.RFC3339Nano), s.ended.Sub(reached)
		if !served.IsZero() {
			observed.Served = s.ended.Sub(served)
			if r.required.Serving > 0 {
				report.ServedFor = observed.Served.Round(time.Millisecond).String()
			}
		}
		report.Observation = observed
		if state := s.Cmd.ProcessState; state != nil {
			report.ExitCode = state.ExitCode()
		}
		if r.build == storeaudit {
			lines := readRecords(t, recordPath)
			res.recordFiles = append(res.recordFiles, lines)
			records, problems := resolveRecords(lines)
			res.records = append(res.records, records...)
			res.Unrecorded = append(res.Unrecorded, problems...)
		}
		res.Starts = append(res.Starts, report)
		startedAt = append(startedAt, s.began)
		named := namingLines(s.beforeStop(), stores)
		res.Waited = append(res.Waited, named...)
		res.waitedEach = append(res.waitedEach, named)
		t.Logf("%s, its output's last lines:\n%s", name, lastLines(s.Output.String(), 60))
		output.WriteString(s.beforeStop())
	}
	res.lasted, res.Lasted = lasted, lasted.Round(time.Millisecond).String()
	if note := floorExcuse(res); note != "" {
		res.Notes = append(slices.Clip(res.Notes), note)
	}
	c.StopCallout(t)
	c.drained(t, listening, acc)
	c.readAccount(t, res, acc, id, began, startedAt)
	res.requested = map[storeVerb]bool{}
	c.readWrites(t, res, listening, marks, acc)
	var traceProblems []string
	res.sent, traceProblems = c.streamIngress(t, marks, acc)
	res.ObservationProblems = append(res.ObservationProblems, traceProblems...)
	for _, observation := range res.sent {
		if request, ok := streamRequest(observation.subject); ok {
			res.requested[request] = true
		}
	}
	for request := range res.requested {
		res.Requested = append(res.Requested, request.String())
		res.Operations = append(res.Operations, request.operation())
	}
	slices.SortFunc(res.Operations, audit.StoreOperation.Compare)
	slices.Sort(res.Requested)
	res.outbox = listening.outbox.all()
	for _, e := range res.outbox {
		res.Outbox = append(res.Outbox, fmt.Sprintf("%s at %s", e.subject, e.at.Format(time.RFC3339Nano)))
	}
	if r.build == storeaudit {
		res.Unrecorded = append(res.Unrecorded, unrecorded(res.sent, res.records, res.recordFiles, c.memberPorts(t))...)
		if len(res.Unrecorded) == 0 && len(res.ObservationProblems) == 0 {
			res.reached, res.Unlisted = attribute(t, list, r.process, res.recordFiles)
		}
		for key := range res.reached {
			res.Sites = append(res.Sites, key.String())
		}
		slices.Sort(res.Sites)
		res.tasks = reachedTasks(list, r.process.Name, r.settings, res.reached, output.String())
	} else {
		res.tasks = shownTasks(list, r.process.Name, r.settings, res.requested, output.String())
	}
	res.Tasks = describeTasks(res.tasks)
	res.Binds = c.consumersOf(t, acc)
	res.Complete = true
	return res
}

var taskLines = map[string]string{
	"ci-reconcile":        `msg="ci reconcile pass"`,
	"ci-verify":           ciVerifyWatcher + " cache warm-up",
	"intake-takeover":     "dispatch delivery: the CI record watch attached",
	"ci-record-revisions": "cistore: the CI record revision watch attached",
}

func loggedTask(task, output string) string {
	if line := taskLines[task]; line != "" && strings.Contains(output, line) {
		return fmt.Sprintf("logged %q", line)
	}
	return ""
}

func shownTasks(list storesites.List, p string, run storesites.Settings, requested map[storeVerb]bool, output string) map[string]string {
	openers := map[string]map[string]bool{}
	for _, site := range list.Sites {
		for _, reach := range reachesOf(site, p, run) {
			if reach.Use != storesites.UseOpen && reach.Use != storesites.UseProbe {
				continue
			}
			if openers[site.Store] == nil {
				openers[site.Store] = map[string]bool{}
			}
			openers[site.Store][reach.By] = true
		}
	}
	shown := map[string]string{}
	for _, task := range audit.PeriodicTasks(list, p, run) {
		if shown[task] = loggedTask(task, output); shown[task] != "" {
			continue
		}
		var requests []string
		for request := range requested {
			if by := openers[request.store]; len(by) == 1 && by[storesites.ByLoop+task] {
				requests = append(requests, request.String())
			}
		}
		if len(requests) > 0 {
			slices.Sort(requests)
			shown[task] = "requested " + strings.Join(requests, ", ")
		}
	}
	return shown
}

func describeTasks(tasks map[string]string) []string {
	var out []string
	for _, task := range slices.Sorted(maps.Keys(tasks)) {
		out = append(out, task+": "+cmp.Or(tasks[task], "nothing the run showed is its alone"))
	}
	return out
}

func reachedTasks(list storesites.List, p string, run storesites.Settings, reached map[storesites.SiteKey]bool, output string) map[string]string {
	tasks := map[string]string{}
	for _, task := range audit.PeriodicTasks(list, p, run) {
		tasks[task] = "no site reached"
		if taskLines[task] != "" {
			tasks[task] = cmp.Or(loggedTask(task, output), "no line of its own")
		}
	}
	for _, site := range list.Sites {
		for _, reach := range reachesOf(site, p, run) {
			if task, ok := strings.CutPrefix(reach.By, storesites.ByLoop); ok && reached[site.SiteKey] && taskLines[task] == "" {
				tasks[task] = "a site reached"
			}
		}
	}
	return tasks
}

func (c *cluster) readAccount(t testing.TB, res *result, acc *runAccount, id identity, since time.Time, startedAt []time.Time) {
	t.Helper()
	var processStarts []time.Time
	for _, conn := range c.connections(t, since) {
		ours := conn.User == acc.public
		process := conn.User == id.user()
		if !process && conn.Account != acc.name {
			continue
		}
		res.AccountRead = append(res.AccountRead, fmt.Sprintf("%s cid %d %q user %s in %s at %s", conn.Server, conn.CID, conn.Name, conn.User, conn.Account, conn.Start.Format(time.RFC3339Nano)))
		switch {
		case process && conn.Account != acc.name:
			res.AccountProblems = append(res.AccountProblems, fmt.Sprintf("the process's connection %d on %s is in %s", conn.CID, conn.Server, conn.Account))
		case !process && !ours:
			res.AccountProblems = append(res.AccountProblems, fmt.Sprintf("connection %d on %s (%q, user %s) is neither the process's nor the target's own", conn.CID, conn.Server, conn.Name, conn.User))
		}
		if process {
			processStarts = append(processStarts, conn.Start)
		}
	}
	res.AccountProblems = append(res.AccountProblems, unconnectedStarts(processStarts, startedAt)...)
}

func unconnectedStarts(opened, began []time.Time) []string {
	var problems []string
	for i, start := range began {
		if !slices.ContainsFunc(opened, func(at time.Time) bool {
			return !at.Before(start) && (i+1 == len(began) || at.Before(began[i+1]))
		}) {
			problems = append(problems, fmt.Sprintf("the account read holds no connection of the process's start %d", i+1))
		}
	}
	return problems
}

func (c *cluster) readWrites(t testing.TB, res *result, l *listening, marks []int, acc *runAccount) {
	t.Helper()
	for _, msg := range l.events.all() {
		var event struct {
			Time    time.Time `json:"timestamp"`
			Subject string    `json:"subject"`
			Server  string    `json:"server"`
			Client  struct {
				Name    string `json:"name"`
				User    string `json:"user"`
				Account string `json:"acc"`
			} `json:"client"`
		}
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			res.ObservationProblems = append(res.ObservationProblems, fmt.Sprintf("unreadable audit event: %v: %s", err, msg.Data))
			continue
		}
		if event.Client.User == acc.public || event.Time.Before(l.since) {
			continue
		}
		if request, ok := res.observeSubject(event.Subject, sourceAuditEvents); ok {
			res.observeRequest(request, sourceAuditEvents, fmt.Sprintf("%s by %q on %s", request, event.Client.Name, event.Server))
		}
	}
	for _, msg := range l.requests.all() {
		if strings.HasPrefix(msg.Reply, targetInbox+".") {
			continue
		}
		if request, ok := res.observeSubject(msg.Subject, sourceSubscriber); ok {
			res.observeRequest(request, sourceSubscriber, request.String())
		}
	}
	for _, line := range c.violations(marks, acc) {
		_, quoted, found := strings.Cut(line, "Subject ")
		if !found {
			continue
		}
		subject, err := strconv.Unquote(strings.TrimSpace(quoted))
		if err != nil {
			if strings.Contains(line, "$JS.API.STREAM.") {
				res.ObservationProblems = append(res.ObservationProblems, "unparseable STREAM publish violation: "+line)
			}
			continue
		}
		if request, ok := res.observeSubject(subject, sourceViolations); ok {
			res.observeRequest(request, sourceViolations, line)
		}
	}
}

func (res *result) observeSubject(subject, source string) (storeVerb, bool) {
	request, ok := streamRequest(subject)
	if !ok && strings.HasPrefix(subject, "$JS.API.STREAM.") {
		res.ObservationProblems = append(res.ObservationProblems, fmt.Sprintf("unclassifiable STREAM observation %q from %s", subject, source))
	}
	return request, ok
}

func (res *result) observeRequest(request storeVerb, source, evidence string) {
	res.requested[request] = true
	if !request.verb.Write() {
		return
	}
	if res.written[source] == nil {
		res.written[source] = map[storeVerb]bool{}
	}
	res.written[source][request] = true
	res.Writes[source] = append(res.Writes[source], evidence)
}

func streamRequest(subject string) (storeVerb, bool) {
	rest, ok := strings.CutPrefix(subject, "$JS.API.STREAM.")
	if !ok {
		return storeVerb{}, false
	}
	verb, store, hasStore := strings.Cut(rest, ".")
	if verb == "MSG" {
		second, stream, separated := strings.Cut(store, ".")
		verb, store, hasStore = verb+"."+second, stream, separated
	}
	request := storeVerb{store: store, verb: storesites.Verb(verb)}
	if hasStore && store == "" || request.operation().Validate() != nil {
		return storeVerb{}, false
	}
	return request, true
}

func storeNames(list storesites.List) []string {
	var names []string
	for _, s := range list.Stores {
		names = append(names, namesOf(s.Name)...)
	}
	return names
}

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

type driven struct {
	events, remade, sessions []string
	gates                    []audit.RecorderGate
	recreating               *recreation
}

func (d *driven) complete(t testing.TB) time.Time {
	t.Helper()
	if d.recreating != nil {
		d.events = append(d.events, "ci-state-recreated: "+d.recreating.join(t))
		d.recreating = nil
	}
	if len(d.events) == 0 {
		return time.Time{}
	}
	return time.Now()
}

func (c *cluster) drive(t testing.TB, list storesites.List, acc *runAccount, r run, l *launch, s *started, retries retryWatch, recordPath string) driven {
	t.Helper()
	var drove driven
	for _, event := range list.Events {
		if event.Process != r.process.Name || !slices.Contains(r.required.Events, event.Name) {
			continue
		}
		var steps string
		var err error
		switch event.Name {
		case "reconnect":
			var gates []audit.RecorderGate
			steps, gates, err = c.reconnect(t, acc, r, l, s, recordPath)
			drove.gates = append(drove.gates, gates...)
		case "ci-copy-reference":
			var registered bool
			steps, registered, err = c.ciCopyReference(t, acc, l, s)
			if registered {
				drove.sessions = append(drove.sessions, ciFollower)
			}
		case "ci-copy-webhook-delivery":
			steps, err = c.ciCopyWebhookDelivery(t, acc, l, s)
		case "role-routed-outbox":
			var claimed, routed string
			if claimed, err = c.claimRole(t, acc); err == nil {
				routed, err = roleRoutedComment(t, s, l.env["DATABASE_URL"], retries)
			}
			steps = claimed + ", " + routed
		case "ci-verification-read":
			steps, err = ciVerificationRead(t, s)
		case "ci-state-recreated":
			drove.remade = append(drove.remade, "KV_"+bus.CIStateBucket)
			continue
		default:
			t.Errorf("the register names the event %s of %s, which the rig has no driver for", event.Name, event.Process)
			continue
		}
		drove.events = droveEvent(t, r, acc.name, drove.events, event.Name, steps, err)
	}
	if slices.Contains(drove.remade, "KV_"+bus.CIStateBucket) {
		drove.recreating = c.recreateCIState(t, acc, s)
	}
	return drove
}

func droveEvent(t testing.TB, r run, account string, driven []string, event, steps string, err error) []string {
	t.Helper()
	if err != nil {
		t.Errorf("%s %s on the %s hub %s: the event %s was not driven: %v (its steps before: %s)", r.process.Name, r.build, r.hub, account, event, err, steps)
		return driven
	}
	return append(driven, event+": "+steps)
}

const ciFollower = "storeaudit-ci-follower"

func (c *cluster) ciCopyReference(t testing.TB, acc *runAccount, l *launch, s *started) (steps string, registered bool, err error) {
	t.Helper()
	const session, owner, repo = ciFollower, "storeaudit", "audit"
	registration, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID:      session,
		SelfSubscribed: true,
		Topics:         []string{contracts.LegacyAgentSubject(session), contracts.GithubSubject(owner, repo, contracts.GithubCIKind+".>")},
		Delivery:       &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "storeaudit"},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, answer := s.call(t, http.MethodPost, "/v1/interests/subscribe", string(registration), map[string]string{"Authorization": "Bearer " + l.apiToken})
	out := []string{fmt.Sprintf("subscribe %d", status)}
	if status != http.StatusOK {
		return out[0], false, fmt.Errorf("subscribe the session %s: %d %s", session, status, answer)
	}
	const raw = `{"action":"completed","repository":{"full_name":"` + owner + "/" + repo + `"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "storeaudit-delivery", EventID: "raw", TraceID: "storeaudit"}
	if err := json.Unmarshal([]byte(raw), &input.Body); err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, []byte(raw))
	if !ok {
		t.Fatal("the rig's workflow_job delivery has no CI copy")
	}
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	reference := contracts.GitHubCICopyReference(copied, receipt)
	data, err := json.Marshal(reference)
	if err != nil {
		t.Fatal(err)
	}
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	if !testwait.Holds(eventSettle, 200*time.Millisecond, func() bool { return followed(t, conn, session, reference.Topic) }) {
		return strings.Join(out, ", "), true, fmt.Errorf("no durable of the session %s followed %s within %s, so no reference was published", session, reference.Topic, eventSettle)
	}
	out = append(out, "a durable of the session "+session+" follows "+reference.Topic)
	seen := len(s.Output.String())
	if err := conn.Publish(reference.Topic, data); err != nil {
		return strings.Join(out, ", "), true, fmt.Errorf("publish the reference: %w", err)
	}
	if err := conn.Flush(); err != nil {
		return strings.Join(out, ", "), true, fmt.Errorf("flush the reference: %w", err)
	}
	out = append(out, "published "+reference.Topic)
	logged := `"subject":"` + reference.Topic + `"`
	var resolved string
	if !testwait.Holds(eventSettle, 200*time.Millisecond, func() bool {
		for line := range strings.Lines(s.Output.String()[seen:]) {
			if strings.Contains(line, logged) {
				resolved = strings.TrimSpace(line)
				return true
			}
		}
		return false
	}) {
		return strings.Join(out, ", "), true, fmt.Errorf("the relay logged no line of the reference %s within %s", reference.Topic, eventSettle)
	}
	return strings.Join(append(out, "resolved: "+resolved), ", "), true, nil
}

func (c *cluster) ciCopyWebhookDelivery(t testing.TB, acc *runAccount, l *launch, s *started) (string, error) {
	t.Helper()
	const body = `{"action":"completed","workflow_job":{"id":1000001,"run_id":1000002,"run_attempt":1,` +
		`"head_sha":"3484a3fb816e0859fd6e1cea078d76385ff50625","head_branch":"main","status":"completed","conclusion":"success",` +
		`"started_at":"2021-08-05T10:34:58Z","created_at":"2021-08-05T10:33:58Z","completed_at":"2021-08-05T10:38:16Z",` +
		`"name":"linters","labels":["ubuntu-latest"],"workflow_name":"CodeQL"},` +
		`"repository":{"id":1000005,"name":"webhook","full_name":"storeaudit/webhook","private":false,` +
		`"owner":{"login":"storeaudit","id":1000006,"type":"Organization"},"default_branch":"main"},` +
		`"sender":{"login":"storeaudit","id":1000007,"type":"User"}}`
	mac := hmac.New(sha256.New, []byte(l.env["ENVOY_GITHUB_WEBHOOK_SECRET"]))
	mac.Write([]byte(body))
	status, answer := s.call(t, http.MethodPost, "/webhook/github", body, map[string]string{
		"X-GitHub-Delivery":   "10dc29af-4aa0-4c49-aaa4-e9856ae38605",
		"X-GitHub-Event":      contracts.GithubWorkflowJob,
		"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil)),
	})
	steps := fmt.Sprintf("POST /webhook/github %d", status)
	if status != http.StatusOK {
		return steps, fmt.Errorf("deliver the signed workflow_job: %d %s, want 200", status, answer)
	}
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range []struct{ stream, subject string }{
		{topology.CICopiesStream, "envoy.ci.copies.storeaudit.webhook.workflow_job.completed"},
		{topology.CIReceiptsStream, "envoy.ci.receipts.storeaudit.webhook.workflow_job.completed"},
	} {
		msg, err := js.GetLastMsg(stored.stream, stored.subject)
		if err != nil {
			return steps, fmt.Errorf("read %s of %s after the delivery: %w", stored.subject, stored.stream, err)
		}
		steps += fmt.Sprintf(", %s holds %s at sequence %d", stored.stream, stored.subject, msg.Sequence)
	}
	return steps, nil
}

const eventSettle = 30 * time.Second

func followed(t testing.TB, conn *nats.Conn, session, subject string) bool {
	t.Helper()
	infos, _ := listAll[nats.ConsumerInfo](t, conn, "$JS.API.CONSUMER.LIST."+bus.Stream, 10*time.Second)
	return slices.ContainsFunc(infos, func(info nats.ConsumerInfo) bool {
		filters := append([]string{info.Config.FilterSubject}, info.Config.FilterSubjects...)
		return info.Config.Durable != "" && consumerSession(info.Name, info.Config.Metadata) == session &&
			slices.ContainsFunc(filters, func(filter string) bool { return filter != "" && server.SubjectsCollide(filter, subject) })
	})
}

func consumerSession(name string, metadata map[string]string) string {
	if session := metadata[consumernames.SessionIDMetadataKey]; session != "" {
		return session
	}
	session, fixed := strings.CutPrefix(name, consumernames.SessionFixedPrefix)
	if named, ok := bus.SessionConsumerName(session); !fixed || !ok || named != name {
		return ""
	}
	return session
}

const auditRole = "reviewer"

func (c *cluster) claimRole(t testing.TB, acc *runAccount) (string, error) {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	if store := "KV_" + bus.RoleClaimBucket; !streamNames(t, conn)[store] {
		return fmt.Sprintf("no claim of %s, as the hub holds no %s", auditRole, store), nil
	}
	claim := fmt.Sprintf(`{"holder_session_id":"storeaudit-holder","claimed_at":%d}`, time.Now().UnixMilli())
	msg, err := conn.Request("$KV."+bus.RoleClaimBucket+"."+auditRole, []byte(claim), 10*time.Second)
	if err != nil {
		return "", fmt.Errorf("claim %s: %w", auditRole, err)
	}
	var ack struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &ack); err != nil || ack.Error != nil {
		return "", fmt.Errorf("claim %s: %s", auditRole, msg.Data)
	}
	return fmt.Sprintf("claimed %s: %s", auditRole, msg.Data), nil
}

func roleRoutedComment(t testing.TB, s *started, database string, retries retryWatch) (string, error) {
	t.Helper()
	key, out, err := newIssue(t, s, "AUDIT", `"title":"Role mention","spec":"A role is mentioned."`)
	if err != nil {
		return strings.Join(out, ", "), err
	}
	status, body := s.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", `{"body":"Please read this.","mentions":[{"target":"role:`+auditRole+`"}]}`, dispatchPerson)
	out = append(out, fmt.Sprintf("comment %d", status))
	if status != http.StatusCreated && status != http.StatusOK {
		return strings.Join(out, ", "), fmt.Errorf("post the role-routed comment: %d %s", status, body)
	}
	if outbox, ok := retries.(*retryObserver); ok {
		outbox.track(t, key)
		return strings.Join(out, ", "), nil
	}
	attempted, err := outboxAttempted(t, database, key)
	return strings.Join(append(out, attempted), ", "), err
}

func outboxAttempted(t testing.TB, database, issue string) (string, error) {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = conn.Close(ctx)
	}()
	var published bool
	var attempts int
	if !testwait.Holds(eventSettle, 200*time.Millisecond, func() bool {
		if err := conn.QueryRow(testwait.Context(t), `select published_at is not null, attempt_count from events where issue_key = $1 and type = 'comment.created'`, issue).Scan(&published, &attempts); err != nil {
			t.Fatalf("read the outbox's attempts of %s's comment event: %v", issue, err)
		}
		return published || attempts > 0
	}) {
		return "", fmt.Errorf("the outbox made no attempt of the comment event within %s", eventSettle)
	}
	if published {
		return "the outbox published the comment event", nil
	}
	return fmt.Sprintf("the outbox's attempts of the comment event: %d", attempts), nil
}

const (
	ciReadOwner = "storeaudit"
	ciReadRepo  = "ci-verification"
)

func ciVerificationRead(t testing.TB, s *started) (string, error) {
	t.Helper()
	key, out, err := newIssue(t, s, "CIREAD", `"title":"CI verification","spec":"A head is read.","repo":"`+ciReadOwner+"/"+ciReadRepo+`"`)
	if err != nil {
		return strings.Join(out, ", "), err
	}
	path := "/api/v1/ci-verification?issue=" + key + "&owner=" + ciReadOwner + "&repo=" + ciReadRepo + "&number=1&sha=" + strings.Repeat("a", 40)
	status, body := s.call(t, http.MethodGet, path, "", dispatchPerson)
	out = append(out, fmt.Sprintf("GET %s %d", path, status))
	if status != http.StatusNotFound {
		return strings.Join(out, ", "), fmt.Errorf("read the CI verification of a head the CI record bucket holds no record of: %d %s, want 404", status, body)
	}
	return strings.Join(out, ", "), nil
}

const ciVerifyWatcher = "ci verify requests"

type recreation struct {
	done        chan struct{}
	steps, made string
	err         error
}

func (c *cluster) recreateCIState(t testing.TB, acc *runAccount, s *started) *recreation {
	t.Helper()
	conn := c.admin(t, acc, 0)
	create := c.bucketsCreateCommand(t, acc)
	rec := &recreation{done: make(chan struct{})}
	go func() {
		defer close(rec.done)
		defer conn.Close()
		rec.steps, rec.made, rec.err = recreate(conn, create, s)
	}()
	return rec
}

func (r *recreation) join(t testing.TB) string {
	t.Helper()
	testwait.Receive(t, "the recreation of the CI record bucket", r.done)
	if r.made != "" {
		t.Log(r.made)
	}
	if r.err != nil {
		t.Fatalf("recreate the CI record bucket after %s: %v", r.steps, r.err)
	}
	return r.steps
}

func recreate(conn *nats.Conn, create bucketsCommand, s *started) (string, string, error) {
	stream := "KV_" + bus.CIStateBucket
	warmUp, stopped := ciVerifyWatcher+" cache warm-up", ciVerifyWatcher+" watcher stopped"
	var steps []string
	done := func() string { return strings.Join(steps, ", ") }
	if err := awaitCount(s, warmUp, 1); err != nil {
		return done(), "", err
	}
	steps = append(steps, "first verify pass read the watch")
	ended := strings.Count(s.Output.String(), stopped)
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		return done(), "", err
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		return done(), "", fmt.Errorf("read %s: %w", stream, err)
	}
	deleted := time.Now()
	if err := js.DeleteStream(stream); err != nil {
		return done(), "", fmt.Errorf("delete %s: %w", stream, err)
	}
	since := func() string { return time.Since(deleted).Round(100 * time.Millisecond).String() }
	steps = append(steps, fmt.Sprintf("admin deleted %s at %d copies", stream, info.Config.Replicas))
	if err := awaitCount(s, stopped, ended+1); err != nil {
		return done(), "", err
	}
	steps = append(steps, ciVerifyWatcher+" watcher stopped at +"+since())
	reads := strings.Count(s.Output.String(), warmUp)
	made, log, err := create.run([]string{bus.CIStateBucket}, info.Config.Replicas)
	if err != nil {
		return done(), log, fmt.Errorf("envoy-infra buckets create: %w", err)
	}
	steps = append(steps, made+" at +"+since())
	if err := awaitCount(s, warmUp, reads+1); err != nil {
		return done(), log, err
	}
	steps = append(steps, "second verify pass made the watch again and read it at +"+since())
	return done(), log, nil
}

func awaitCount(s *started, text string, n int) error {
	var count int
	testwait.Holds(eventSettle, 100*time.Millisecond, func() bool {
		count = strings.Count(s.Output.String(), text)
		return count >= n || s.exited()
	})
	switch {
	case count >= n:
		return nil
	case s.exited():
		return fmt.Errorf("the process exited with %d lines of %q, before %d", count, text, n)
	}
	return fmt.Errorf("%d lines of %q within %s, before %d", count, text, eventSettle, n)
}

var dispatchPerson = map[string]string{"X-Dispatch-User": "storeaudit"}

func (s *started) call(t testing.TB, method, path, body string, header map[string]string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(s.port)+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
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

func newIssue(t testing.TB, s *started, project, fields string) (string, []string, error) {
	t.Helper()
	status, _ := s.call(t, http.MethodPost, "/api/v1/projects", `{"key":"`+project+`","name":"Store audit `+project+`"}`, dispatchPerson)
	out := []string{fmt.Sprintf("project %d", status)}
	status, body := s.call(t, http.MethodPost, "/api/v1/issues", `{"project":"`+project+`",`+fields+`,"force":true}`, dispatchPerson)
	out = append(out, fmt.Sprintf("issue %d", status))
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal([]byte(body), &issue); err != nil || issue.Key == "" {
		return "", out, fmt.Errorf("create an issue of %s: %d %s", project, status, body)
	}
	return issue.Key, out, nil
}

func githubStandIn(t testing.TB) string {
	t.Helper()
	key, _ := githubtest.Key(t)
	return githubtest.NewWebhook(t, &key.PublicKey, appClientID, nil).URL()
}

func lastLines(out string, n int) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
