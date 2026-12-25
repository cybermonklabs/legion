package storeaudit_test

import (
	"bytes"
	"cmp"
	"context"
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

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The hubs a run's account holds.
const (
	firstHub   = "first"
	emptyHub   = "empty"
	appliedHub = "applied"
	controlHub = "control"
	// neededHub holds the stores a process needs and each it probes without needing as
	// production's hub holds it (fillNeeded).
	neededHub = "needed"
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
	during func(t testing.TB, start int, s *started)
	// sample, where set, is called every sampleEvery through each start's window, while the process
	// runs.
	sample func(t testing.TB)
	// starts is how many times the run starts the process, 0 for a start and its one restart.
	starts int
	// withoutAdded leaves the register's added settings out of the launch, but for those a run
	// without them keeps (keptSetting).
	withoutAdded bool
	// unread reads no readiness probe after the serving point and lets a start serve none: a run on
	// a hub that lacks a store the process needs at its start judges neither. Each start of any
	// other untagged run must serve (judgeRun), and so must each of an unread run that mustServe
	// marks, whose process serves without the store.
	unread    bool
	mustServe bool
	// repeats runs each start that serves on until two log periods (logPeriod) after its serving
	// point and until it has named the missing store twice from there (names), and at most until two
	// log periods and passMargin after the later of its serving point and its first naming line.
	repeats bool
	// floor, where set, is how long the run's starts last at least together, each from its serving
	// point, or from its start where it serves none, to its end: the last start runs on until they
	// have.
	floor time.Duration
	// until, where set, ends each start's window, and in a run that is unread and that mustServe
	// does not mark its wait for the serving point, once it answers true of the process's output; the start then runs on for
	// untilHold and ends.
	until     func(out string) bool
	untilHold time.Duration
	// missing are the stores the process needs and the hub lacks, each with its maker's message:
	// the report counts the lines that name each while a start serves (startReport.MissingNamed).
	missing map[string]missingMessage
	// lacks is the one store a missing-alone run's hub lacks, names says a line of output names it
	// with its maker's message, and retryEvents are the events that retry its open.
	lacks       string
	names       func(line string) bool
	retryEvents []string
	// drives, where set, names the events of the register the run drives (drive): each other is left
	// undriven. Unset, it drives each one.
	drives func(event string) bool
	// notes are the run's lines of how it departs from a run's usual shape, such as one start in
	// place of a start and a restart, for the report.
	notes []string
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

// window is how long a start runs after its serving point and its events, or after the start where
// it has none; the ci-state-recreated event runs beside it (recreateCIState), and the start runs on
// until that ends. Under the rig's timing setting each periodic loop runs at least every periodCap,
// so where a loop of the register (storesites.ByLoop) reaches the process's sites under the run, a
// window of periodCap holds a pass of each, and passMargin gives the last pass time to answer. So
// each loop that can change the readiness probe's answer, the keeper and the bucket monitor among
// them, passes inside the window; and the rig reads the probe every 100 ms through the whole window
// and fails the run on any one failed read, so the window waits out no failure threshold of
// production's probe.
func (r run) window(list storesites.List) time.Duration {
	if len(registeredTasks(list, r.process.Name, r.settings)) == 0 {
		return passMargin
	}
	return periodCap + passMargin
}

// logPeriod is the longest time between two lines that name a store the process waits for: a minute
// in production, and periodCap under the rig's timing setting, which no wait's own period passes.
const logPeriod = min(time.Minute, periodCap)

// passMargin is how long a periodic pass that began before a window's end has to answer.
const passMargin = 3 * time.Second

// result is what a run showed, its report line's fields.
type result struct {
	Process     string            `json:"process"`
	Build       build             `json:"build"`
	Command     []string          `json:"command"`
	Settings    map[string]string `json:"settings"`
	Hub         string            `json:"hub"`
	Cluster     string            `json:"cluster"`
	Account     string            `json:"account"`
	AccountRead []string          `json:"account_read"`
	Grant       string            `json:"grant"`
	Starts      []startReport     `json:"starts"`
	Events      []string          `json:"events"`
	// Timing is the rig's timing setting the launch held (timingSettings), which Settings leaves out:
	// it changes when a loop runs, never which store it touches.
	Timing map[string]string `json:"rig_timing"`
	// Sessions are the sessions the run's events registered with the process (drive), whose
	// consumers are the sessions', not the process's own binds.
	Sessions []string `json:"sessions_driven,omitempty"`
	// Tasks are the periodic tasks the register names for the run's sites, each with what the run
	// showed of it: in the untagged pass a request or a line that is the task's alone (shownTasks),
	// and in the storeaudit pass its own line or whether a site of it was reached (reachedTasks).
	Tasks      []string            `json:"periodic_tasks"`
	Writes     map[string][]string `json:"writes"`
	Requested  []string            `json:"requested"`
	Sites      []string            `json:"sites,omitempty"`
	Unrecorded []string            `json:"unrecorded,omitempty"`
	// Unlisted are the storeaudit pass's records none of whose callers holds a site the register
	// lists, each as its call path.
	Unlisted  []string `json:"records_with_no_listed_site,omitempty"`
	Readiness []string `json:"failed_readiness_reads"`
	Waited    []string `json:"stores_named"`
	Binds     []string `json:"binds"`
	// Outbox is each message of the outbox's subjects the run's process published, with when the
	// admin received it: Dispatch's outbox events.
	Outbox []string `json:"outbox_published"`
	Fill   []string `json:"fill,omitempty"`
	Notes  []string `json:"notes,omitempty"`
	// AccountProblems are the connections the account read refuses, and the starts it holds no
	// connection of.
	AccountProblems []string `json:"account_problems,omitempty"`
	// Floor is how long the run's starts were to last at least together (run.floor), and Lasted how
	// long they did, each from its serving point, or from its start where it served none, to its end.
	Floor  string `json:"floor,omitempty"`
	Lasted string `json:"starts_lasted"`
	// Took is the run's time, from its listen to its report.
	Took          string `json:"took"`
	reached       map[storesites.SiteKey]bool
	requested     map[storeVerb]bool
	written       map[string]map[storeVerb]bool
	startsServe   bool
	readsJudged   bool
	tasks         map[string]string
	floor, lasted time.Duration
	// sent is each $JS.API.STREAM. request the members' client-ingress trace shows from a connection
	// of the run's account other than the rig's: every request of the run's process, each once,
	// refused ones too, since a server traces a publish before it checks the grant.
	sent []streamObservation
	// ObservationProblems are the observations the rig could not classify or tie to a connection.
	ObservationProblems []string `json:"observation_problems,omitempty"`
	// RecorderLimit names the case in which the recorder may confirm a request no server saw, and
	// those in which it drops one a server saw.
	RecorderLimit string `json:"recorder_accepted_limit,omitempty"`
	// records are the storeaudit pass's confirmed records, nil in the untagged pass, and
	// recordFiles each start's record file, line by line.
	records     []siteRecord
	recordFiles [][]siteRecord
	outbox      []watchedEvent
	// waitedEach are each start's lines that name a store, and remade the stores the first start's
	// events deleted and made again.
	waitedEach [][]string
	remade     []string
}

// startReport is one start of a run's process.
type startReport struct {
	// Began and Ended are when the start began and when the rig ended it (started.ended), so the
	// report shows how long each start ran.
	Began string `json:"began"`
	Ended string `json:"ended"`
	// PeriodCapLine is the line in which the process warned that the rig's timing setting caps its
	// periods (periodCapLine), "" where it wrote none before its stop.
	PeriodCapLine string `json:"period_cap_line"`
	ServedAfter   string `json:"served_after,omitempty"`
	// NamedAfter is how long after the start the run's until answered true, where it has one.
	NamedAfter string `json:"named_after,omitempty"`
	// MissingNamed is, for a start that served, the lines that name each needed store its hub lacks
	// (run.missing). NamedServing is their count for the one store a missing-alone run's hub lacks
	// (run.lacks), 0 for a start that served no point, and nil in any other run.
	MissingNamed []storeNaming `json:"missing_stores_named_after_serving,omitempty"`
	NamedServing *int          `json:"naming_lines_after_serving,omitempty"`
	// ServedFor is how long the start ran on from its serving point, in a run that repeats.
	ServedFor     string `json:"served_for,omitempty"`
	servedFor     time.Duration
	ReadinessRead bool `json:"readiness_read"`
	// ReadinessReads is how many readiness reads the start made, and FirstRead and LastRead when
	// the first and the last began, so a reader sees the span the reads cover.
	ReadinessReads int    `json:"readiness_reads"`
	FirstRead      string `json:"first_readiness_read,omitempty"`
	LastRead       string `json:"last_readiness_read,omitempty"`
	NamingHold     string `json:"naming_hold,omitempty"`
	namingHold     time.Duration
	Retries        []retryProgress `json:"retries_after_naming,omitempty"`
	Exited         bool            `json:"exited_before_stop"`
	ExitCode       int             `json:"exit_code"`
}

func (s startReport) endedItsStart() bool { return s.Exited && s.ServedAfter == "" }

type storeNaming struct {
	Store string   `json:"store"`
	Lines int      `json:"lines"`
	At    []string `json:"at"`
}

// countNaming keeps a store of r.missing that no line of output names from served on, with 0 lines:
// a wait that is silent while its store is missing.
func (s *startReport) countNaming(r run, output string, served time.Time) error {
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
		s.MissingNamed = append(s.MissingNamed, storeNaming{Store: store, Lines: len(at), At: at})
		if store == r.lacks {
			*s.NamedServing = len(at)
		}
	}
	return nil
}

// storeVerb is one store request: its store ("" for the names and the list) and its verb.
type storeVerb struct {
	store string
	verb  storesites.Verb
}

func (s storeVerb) String() string { return string(s.verb) + " " + s.store }

// The three sources of a write.
const (
	sourceAuditEvents = "audit events"
	sourceSubscriber  = "request subscriber"
	sourceViolations  = "permissions violations"
)

// execute runs r on acc, whose stores the caller has made, and logs its report line.
func (c *cluster) execute(t testing.TB, list storesites.List, acc *runAccount, r run, fill []string) *result {
	t.Helper()
	grant := r.grant
	if grant == "" {
		grant = "release"
	}
	res := &result{Process: r.process.Name, Build: r.build, Command: r.process.Command, Settings: r.settings, Hub: r.hub,
		Cluster: fmt.Sprintf("%s, whose start began %s after the test binary did and was ready %s later, its meta leader elected %s after its members were ready",
			c.name, c.began.Sub(binaryBegan).Round(time.Millisecond), c.ready.Sub(c.began).Round(time.Millisecond), c.Elected.Round(time.Millisecond)),
		Account: acc.name, Grant: grant, Writes: map[string][]string{}, Fill: fill, Notes: r.notes,
		written: map[string]map[storeVerb]bool{}, startsServe: !r.unread || r.mustServe, readsJudged: !r.unread, floor: r.floor}
	if r.floor > 0 {
		res.Floor = r.floor.String()
	}
	ran := time.Now()
	if r.build == storeaudit {
		res.RecorderLimit = "A cancellation or close between RequestSent and nats.go's pre-publish check can leave one unsent candidate covering one request of the same run and subject. Three kinds of request that a server saw are dropped, so their run fails: one published after its call's start plus its wait, whose reply comes too late or never; one that opens while a close waits for the PONG of its last fence; and one still unanswered when a start fails at its first read of ENVOY_NOTIFICATIONS, whose connection closes with no fence. Write judgments use the untagged server evidence."
	}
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
	res.Timing = l.timing
	retries := c.watchRetries(t, acc, marks, r, conn.database)
	if retries != nil {
		defer retries.close()
	}
	began := time.Now()
	c.startCallout(t, acc, tokens, r.grants, []string{id.entry()})
	stores := storeNames(list)
	starts := r.starts
	if starts == 0 {
		starts = 2
	}
	var startedAt []time.Time
	var lasted time.Duration
	var output strings.Builder
	var exitMarker string
	for i := range starts {
		if r.process.Name == storesites.Dispatch && r.hub == firstHub && r.build == untagged && i > 0 {
			if exitMarker == "" {
				t.Fatalf("tester9444: start %d began with no exit marker written for start 1", i+1)
			}
			marker := exitMarker
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("tester9444: exit marker remains before start %d: %v", i+1, err)
			}
			t.Logf("tester9444: exit marker absent before start %d", i+1)
		}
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
		if r.unread && !r.mustServe {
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
		if !served.IsZero() && !r.unread {
			reads = l.readiness(t, s, stop)
			report.ReadinessRead = true
		}
		var recreating *recreation
		if i == 0 && !served.IsZero() {
			var driven, remade, sessions []string
			driven, remade, sessions, recreating = c.drive(t, list, acc, r, l, s, retries, recordPath)
			res.Events, res.remade, res.Sessions = append(res.Events, driven...), remade, sessions
		}
		if i == 0 && recreating != nil && r.process.Name == storesites.Dispatch && r.hub == firstHub && r.build == untagged {
			res.Events = append(res.Events, "ci-state-recreated: "+recreating.join(t))
			recreating = nil
			marker := filepath.Join(l.env["HOME"], fmt.Sprintf("tester9444-exit-%d", s.Cmd.Process.Pid))
			exitMarker = marker
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				t.Fatalf("tester9444: write the exit marker: %v", err)
			}
			t.Logf("tester9444: start %d (pid %d) served after %s and its events were driven by %s after it began; exit marker written", i+1, s.Cmd.Process.Pid, report.ServedAfter, time.Since(s.began).Round(time.Millisecond))
		}
		end := time.Now().Add(r.window(list))
		if served.IsZero() {
			// A start that served no point within r.serving has run since it began: it runs on
			// to one window from its start, and no further.
			end = s.began.Add(r.window(list))
		}
		if floored := from.Add(r.floor - lasted); i == starts-1 && r.floor > 0 && floored.After(end) {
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
		var proof []retryProgress
		var holdEnded bool
		pollRetries := func() bool {
			if retries == nil || namedAt.IsZero() {
				return retries == nil
			}
			proof = retries.read(t, proof, s.Output.String())
			return len(proof) > 0 && !slices.ContainsFunc(proof, func(p retryProgress) bool { return !p.complete() })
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
				if !namedAt.IsZero() && pollRetries() && time.Since(namedAt) >= r.untilHold {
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
				if r.untilHold <= 0 {
					break window
				}
				wait.Reset(r.untilHold)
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
				proof = retries.read(t, []retryProgress{{}}, s.Output.String())
				report.Retries = proof
				t.Errorf("%s start %d never named %s before its observation deadline: initial/final event attempts %+v", r.process.Name, i+1, r.lacks, proof)
			} else {
				pollRetries()
				report.Retries = proof
				if len(proof) == 0 || slices.ContainsFunc(proof, func(p retryProgress) bool { return !p.complete() }) {
					t.Errorf("%s start %d ended its observation window before two retries of %s: initial/final event attempts %+v (deadline reached %t)", r.process.Name, i+1, r.lacks, proof, holdEnded)
				}
			}
		}
		if r.repeats && !served.IsZero() {
			deadline := served
			if namedAt.After(served) {
				deadline = namedAt
			}
			testwait.Holds(time.Until(deadline.Add(2*logPeriod+passMargin)), 100*time.Millisecond, func() bool {
				named, err := namedSince(s.Output.String(), r.names, served)
				return s.exited() || (err == nil && len(named) >= 2 && time.Since(served) >= 2*logPeriod)
			})
		}
		if r.repeats && served.IsZero() && !s.exited() && l.serves(s) {
			t.Errorf("%s start %d serves on the hub that lacks %s, a store the rig takes no start to serve without (startNeeds)", r.process.Name, i+1, r.lacks)
		}
		if !namedAt.IsZero() {
			report.namingHold = time.Since(namedAt)
			report.NamingHold = report.namingHold.Round(time.Millisecond).String()
		}
		if recreating != nil {
			res.Events = append(res.Events, "ci-state-recreated: "+recreating.join(t))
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
		if err := report.countNaming(r, s.beforeStop(), served); err != nil {
			t.Error(err)
		}
		if r.repeats && !served.IsZero() {
			report.servedFor = s.ended.Sub(served)
			report.ServedFor = report.servedFor.Round(time.Millisecond).String()
		}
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
	}
	slices.Sort(res.Requested)
	res.outbox = listening.outbox.all()
	for _, e := range res.outbox {
		res.Outbox = append(res.Outbox, fmt.Sprintf("%s at %s", e.subject, e.at.Format(time.RFC3339Nano)))
	}
	if r.build == storeaudit {
		res.Unrecorded = append(res.Unrecorded, unrecorded(res.sent, res.records, res.recordFiles, c.memberPorts(t))...)
		res.reached, res.Unlisted = attribute(t, list, r.process, res.records)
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
	return res
}

// taskLines are, for a periodic task whose store another task or an event opens too, the line that
// its own pass alone writes. The CI reconcile pass writes its line after its open of the bucket, and
// the closing quote tells it from the line of a pass that bound none. The pass's row in Dispatch's
// ci_reconcile_passes comes before that open, so a row shows none.
var taskLines = map[string]string{
	"ci-reconcile":    `msg="ci reconcile pass"`,
	"ci-verify":       ciVerifyWatcher + " cache warm-up",
	"intake-takeover": "dispatch delivery: the CI record watch attached",
}

func loggedTask(task, output string) string {
	if line := taskLines[task]; line != "" && strings.Contains(output, line) {
		return fmt.Sprintf("logged %q", line)
	}
	return ""
}

func registeredTasks(list storesites.List, p string, run storesites.Settings) []string {
	tasks := map[string]bool{}
	for _, site := range list.Sites {
		for _, reach := range reachesOf(site, p, run) {
			if task, ok := strings.CutPrefix(reach.By, storesites.ByLoop); ok {
				tasks[task] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(tasks))
}

// shownTasks is what an untagged run showed of each of registeredTasks, "" where nothing it showed
// is the task's alone: the task's own line in output (taskLines), or one of requested on a store
// that no other reach of p opens or probes, since a call on a store already open follows its open.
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
	for _, task := range registeredTasks(list, p, run) {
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

// reachedTasks is what a storeaudit run showed of each of registeredTasks. A task with a line of its
// own (taskLines) is shown by that line alone, since another task can reach its site too.
func reachedTasks(list storesites.List, p string, run storesites.Settings, reached map[storesites.SiteKey]bool, output string) map[string]string {
	tasks := map[string]string{}
	for _, task := range registeredTasks(list, p, run) {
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

// readAccount reads each connection of every account opened since the run's calloutd started, open
// or closed, and keeps each one of the run's process or of the run's account: a connection of the
// process in another account, or one in the account that is neither the process's nor of the
// target's own user, the account's admin, fails the run, and so does a start of the process
// (startedAt, by when each began) that opened no connection (unconnectedStarts): a start that exits
// by itself connects before it finds a store missing.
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

// readWrites reads the run's three write sources: its account's audit events and stream requests,
// as the admin's subscriptions took them, and the members' permissions violation lines of its
// account since marks. Each records the store requests it shows and each write, and names a
// $JS.API.STREAM. subject it cannot read. Each leaves out the target's own requests: an audit event
// or a violation line by the admin's user, and a request whose reply has targetInbox. It leaves out
// an audit event the server stamped before l began, which answered a maker of the run's fill: a
// server sends its audit events through a queue that a loaded host can hold for seconds. None
// credits a record: the client-ingress trace (streamIngress) gives the requests the records answer
// for.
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
			t.Errorf("read an audit event: %v: %s", err, msg.Data)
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

// streamRequest is the store request of a $JS.API.STREAM. subject.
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
	v := storesites.Verb(verb)
	if !slices.Contains(storesites.Verbs, v) {
		return storeVerb{}, false
	}
	if v == storesites.VerbNames || v == storesites.VerbList {
		return storeVerb{verb: v}, !hasStore
	}
	if !hasStore || store == "" || strings.ContainsAny(store, ".*> \t\r\n") {
		return storeVerb{}, false
	}
	return storeVerb{store: store, verb: v}, true
}

// storeNames are the names a process's output can give the register's stores (namesOf).
func storeNames(list storesites.List) []string {
	var names []string
	for _, s := range list.Stores {
		names = append(names, namesOf(s.Name)...)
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

// drive drives each event of the register that r's process's sites name and r drives, once its
// first start serves, and answers each it drove, never one whose driver failed (droveEvent); each
// store an event deleted and made again, which the process may then name as missing in that start;
// each session an event registered with the process; and the ci-state-recreated event, which it
// starts after the others and which runs on beside the start's window (recreateCIState): a failure
// names an event the rig has no driver for.
func (c *cluster) drive(t testing.TB, list storesites.List, acc *runAccount, r run, l *launch, s *started, retries retryWatch, recordPath string) (driven, remade, sessions []string, recreating *recreation) {
	t.Helper()
	for _, event := range list.Events {
		if event.Process != r.process.Name || (r.drives != nil && !r.drives(event.Name)) {
			continue
		}
		var steps string
		var err error
		switch event.Name {
		case "reconnect":
			steps, err = c.reconnect(t, acc, r, l, s, recordPath)
		case "ci-copy-reference":
			var registered bool
			steps, registered, err = c.ciCopyReference(t, acc, l, s)
			if registered {
				sessions = append(sessions, ciFollower)
			}
		case "role-routed-outbox":
			var claimed, routed string
			if claimed, err = c.claimRole(t, acc); err == nil {
				routed, err = roleRoutedComment(t, s, l.env["DATABASE_URL"], retries)
			}
			steps = claimed + ", " + routed
		case "ci-verification-read":
			steps, err = ciVerificationRead(t, s)
		case "ci-state-recreated":
			remade = append(remade, "KV_"+bus.CIStateBucket)
			continue
		default:
			t.Errorf("the register names the event %s of %s, which the rig has no driver for", event.Name, event.Process)
			continue
		}
		driven = droveEvent(t, r, acc.name, driven, event.Name, steps, err)
	}
	if slices.Contains(remade, "KV_"+bus.CIStateBucket) {
		recreating = c.recreateCIState(t, acc, s)
	}
	return driven, remade, sessions, recreating
}

// droveEvent is driven with event and its driver's steps, or, where the driver failed, driven alone:
// the run then fails, since a run held to one that drove the event would else pass for it.
func droveEvent(t testing.TB, r run, account string, driven []string, event, steps string, err error) []string {
	t.Helper()
	if err != nil {
		t.Errorf("%s %s on the %s hub %s: the event %s was not driven: %v (its steps before: %s)", r.process.Name, r.build, r.hub, account, event, err, steps)
		return driven
	}
	return append(driven, event+": "+steps)
}

// ciFollower is the session the ci-copy-reference event registers with the listener.
const ciFollower = "storeaudit-ci-follower"

// ciCopyReference registers, through l's API with the rig's bearer, a session that follows a CI
// subject, waits for a durable consumer of the notification stream to follow that subject, and
// then publishes as acc's admin one copy reference on it, which l's relay for the session resolves
// by reading the copy from ENVOY_CI_COPIES (cmd/listener's resolveCICopy). The reference names a
// copy no hub of the rig holds: a hub with the stream answers that it lacks the message, and the
// relay withholds the frame; a hub without it answers that the stream is missing, and the consumer
// redelivers the reference, so each later read of the stream is a redelivery of this one reference.
// Either way the relay logs a line with the reference's subject. A reference published before the
// consumer follows its subject reaches no relay, so it publishes none until then. It answers each
// step, for the report, and whether the listener took the session's registration.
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

// eventSettle bounds the rig's wait for what an event's driver waits on: a session's consumer, the
// relay's line, the outbox's first attempt. Each comes within seconds.
const eventSettle = 30 * time.Second

// followed is whether the durable consumer of the notification stream of session (consumerSession),
// as conn, an admin's connection, lists it, follows subject.
func followed(t testing.TB, conn *nats.Conn, session, subject string) bool {
	t.Helper()
	infos, _ := listAll[nats.ConsumerInfo](t, conn, "$JS.API.CONSUMER.LIST."+bus.Stream, 10*time.Second)
	return slices.ContainsFunc(infos, func(info nats.ConsumerInfo) bool {
		filters := append([]string{info.Config.FilterSubject}, info.Config.FilterSubjects...)
		return info.Config.Durable != "" && consumerSession(info.Name, info.Config.Metadata) == session &&
			slices.ContainsFunc(filters, func(filter string) bool { return filter != "" && server.SubjectsCollide(filter, subject) })
	})
}

// consumerSession is the session whose consumer of the notification stream the durable name, with
// its consumer's metadata, is, or "" where it is no session's: under fixed names the session's
// name is its consumer's (bus.SessionConsumerName), which carries no metadata of it; under fresh
// names its consumer carries consumernames.SessionIDMetadataKey.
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

// auditRole is the role the driven comment mentions.
const auditRole = "reviewer"

// claimRole puts, as acc's admin, a claim of auditRole held by a session no listener serves, so
// the outbox's routing of the mention reads the role's claim and then its holder's session record
// (roles.Buckets.Holder). It publishes to the bucket's subject, which sends no JetStream API
// request the run's sources would count. A hub that holds no role bucket, as Dispatch's control hub,
// takes no claim, and the outbox still routes the mention there.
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

// roleRoutedComment posts, through Dispatch's API as a person, an issue's comment that mentions a
// role, which Dispatch's outbox routes by the role's claim (outbox.resolveRole): its first read of
// the role and session buckets. Where retries watch the outbox's retries, they track the comment's
// event; else it waits for the outbox's first attempt of that event in database (outboxAttempted),
// in which it routes the mention.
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

// outboxAttempted waits up to eventSettle for Dispatch's outbox, on database, to publish the comment
// event of issue or count a failed attempt of it, and answers which, for the report.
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

// The repository and pull request of the head the CI verification read asks about, of which the CI
// record bucket holds no record.
const (
	ciReadOwner = "storeaudit"
	ciReadRepo  = "ci-verification"
)

// ciVerificationRead reads, through Dispatch's API as a person, the CI verification stamp of a head
// of the repository of an issue it creates. The read's reader of the CI record bucket opens it
// (cistore.OpenReader, through cmd/dispatch's ciRecordStamps), finds no record of the head and
// answers 404.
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

// ciVerifyWatcher is the name of Dispatch's watch of the CI verify requests (cistore.VerifyWatch),
// which each read of it logs as "<name> cache warm-up" and its own end as "<name> watcher stopped".
const ciVerifyWatcher = "ci verify requests"

// recreation is the ci-state-recreated event (recreateCIState) running beside its start's window:
// done closes once it has ended, with its steps for the report, the log of its buckets create and
// its error.
type recreation struct {
	done        chan struct{}
	steps, made string
	err         error
}

// recreateCIState starts, on a goroutine of its own, the deletion as acc's admin of the CI record
// bucket under Dispatch's watch of the verify requests, once the first verify pass has made and
// read that watch, and then its making again with its maker, `envoy-infra buckets create`, at the
// copies it had. nats.go cannot make the watch's ordered consumer again on a missing stream, so the
// watcher ends, which nats.go finds only at its next check of the consumer's heartbeats, up to 10 s
// on; only then is the bucket made, since a consumer made again on a new stream would follow it and
// the watcher would not end. The next verify pass's listing makes the watcher again on the new
// bucket (cistore.VerifyWatch.repair, kvwatch.Watcher.Rewatch), whose read logs another warm-up.
// The start's window runs beside it, and the start joins it before it ends (recreation.join).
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

// join waits for r to end, fails t on its error, and answers each of its steps, with its time since
// the delete, for the report.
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

// recreate is recreateCIState's work, over conn, acc's admin's, and create, acc's bucketsCommand:
// it answers its steps so far, the log of its buckets create and its error.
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

// awaitCount waits up to eventSettle until s's output holds text n times, and answers an error where
// s exits first or the bound passes first.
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

// dispatchPerson is the identity header with which the rig calls Dispatch's API as a person.
var dispatchPerson = map[string]string{"X-Dispatch-User": "storeaudit"}

// call sends one JSON request to s's API with header, and answers its status and body, or 0 and the
// error where no answer came.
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

// newIssue creates, through Dispatch's API as a person, the project whose key is project and in it
// an issue of fields, the members of the issue's create beside its project. It answers the issue's
// key and each call's status, for the report.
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

// githubStandIn is a stand-in for GitHub's API that Dispatch's App calls: the webhook delivery
// list its redelivery sweep reads, checked against the App's key; any other call is answered 404.
func githubStandIn(t testing.TB) string {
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
