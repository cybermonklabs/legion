package main

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
)

// How the bars decide (the services plan's "How the bars decide", D1 and D2).
const (
	suiteBar            = 480.0 // seconds: a suite's work path with no cache
	minOwnedRounds      = 2     // distinct original CI run_id/run_attempt pairs with owned starts
	minNoServiceResults = 2     // the separate, unchanged no-service proof minimum
	smallMargin         = 30.0  // seconds: half of small's limit, each Envoy target's margin (E4)
	envoyPrefix         = "//packages/envoy/"
	serviceTestKind     = "service_test rule"
)

// measurement is one executed result of a member.
type measurement struct {
	run     *runData
	art     *artifact
	res     bepResult
	shards  int // its target's shard count, from the testSummary
	member  member
	config  string // the --config values and the runner's CPU: plain@x86-64, race@arm64
	seconds float64
	moved   bool        // the target ran wrapped in a service_test, which may own only non-Postgres services
	start   *startTimes // its start's parts; nil when this result measured none
	timing  *startTimes // observed phases, including templates that join no measured start
	pgOwn   bool        // its Postgres ran on its own server, with initdb, start and healthy measured
	natsOwn bool        // its NATS servers ran in its process (or as processes it started), with their start measured
	process bool        // its test started a server itself, each process-start with its process-ready
	tags    []string    // its target's tags, as the BEP's targetConfigured gives them
	// tagged is true when the BEP shows the target tagged no-test-services: bazel/go/defs.bzl then
	// gave it no server and an empty URL for each in its env. The tag says nothing of its job.
	tagged bool
	// noService is true for a tagged result of a no-service member that passed with each case run,
	// in a job that started no service container.
	noService bool
	// serviceJob is true for a tagged result of a no-service member that met every other proof of
	// the class in a job that started service containers, or in an artifact that no job maps to.
	serviceJob bool
	// unrelatedSkips are the cases of such a result that skipped for a reason naming no service.
	unrelatedSkips []string
	services       []startedService
}

// own is true for a result that measured the start of the services its target moves: a Postgres
// target's own Postgres, with its NATS beside it only where that result started a NATS server
// (natsOwn), a NATS target's NATS, or, for a target that starts its servers itself, a server it
// started. A Postgres target that kept the job's Postgres and ran only its NATS or its processes in
// its test is no such result. The servers that a result of a Postgres or NATS target started as
// processes are in its start, and its start does not need them: its selected tests may start none.
func (m *measurement) own() bool {
	switch {
	case m.member.postgres():
		return m.pgOwn
	case m.member.natsLike():
		return m.natsOwn
	}
	return m.pgOwn || m.process
}

// retained is true for a result of a Postgres target that kept the job's Postgres and started
// servers in its test all the same, its NATS servers in its process or servers as processes: the
// state a waiting target keeps, whose start is its start's inProcess.
func (m *measurement) retained() bool {
	return m.member.postgres() && !m.pgOwn && m.start != nil &&
		(m.natsOwn || m.process || m.start.has("process-prepare"))
}

type actionKey struct {
	Label         string
	Shard, Shards int
}

func (k actionKey) shard() string {
	if k.Shards <= 1 {
		return "—"
	}
	return fmt.Sprintf("%d of %d", k.Shard, k.Shards)
}

func (k actionKey) suffix() string {
	if k.Shards <= 1 {
		return ""
	}
	return fmt.Sprintf(" (shard %d of %d)", k.Shard, k.Shards)
}

// configLine is one test action in one configuration: a line of the record.
type configLine struct {
	Config            string
	Results           []*measurement
	OnJob             []float64 // seconds of the results on the job's servers
	Own               []float64 // seconds of the results on the target's own servers
	Starts            []startTimes
	Retained          []float64 // what the results that kept the job's Postgres started in their test (retained): NATS and processes
	Suites            []string
	Runs              []string // in the order the command line names them
	Strategy          []string
	Rounds            []runRef // original resolved job identities with owned starts, not Bazel attempts
	NoServiceRequired bool     // a current selection carried no-test-services in this configuration
}

// action is one test action of a member (each shard is one, E1), with a line for each configuration.
type action struct {
	Key     actionKey
	Member  member
	Size    string
	Configs []*configLine
}

// decision is a member's outcome: it moves, it waits for a cut on the job's server, it needs no
// service, R10 excepts it, or the pilot has not measured it.
type decision struct {
	Member  member
	Status  string // "moves", "waits", "needs no service", "excepted" or "not measured"
	Bar     string // the bar it breaks, in the kept file's form; "" for none
	Reason  string
	Service string // the job's service a waiting Postgres target keeps: postgres or postgres-5433
}

// suiteRun is one suite in one run.
type suiteRun struct {
	Suite string
	Run   *runData
	Path  chain
	Moved bool // a member of the suite ran on its own servers in this run
	Added []*addedStart
}

// addedStart is S, the start a suite's moved targets add to the job of its longest chain, and the
// diagnostic B = S / J + max(s).
type addedStart struct {
	Job            *apiJob
	S, Max         float64
	J              int
	Measured       bool
	Derived        float64
	DerivedSamples int
}

// suiteRule is the suite rule's outcome for one suite, over the runs read.
type suiteRule struct {
	Suite        string
	Before, With []float64 // the work paths of the runs before the move and with it
	Over         bool      // over 480 s before the move: the move goes ahead, and S is recorded
	TakesOver    bool      // within 480 s before the move and over it with it: its moved Postgres targets wait
	Text         string
	// Unfinished gives each run read in which a job of the suite failed, was cancelled or had not
	// ended, with those jobs: no work path of the suite is read from it.
	Unfinished map[*runData]string
}

// A suite fits only if every measured work path fits. A median must not hide a run over 480 s.
func (r *suiteRule) before() float64 {
	if len(r.Before) == 0 {
		return 0
	}
	return slices.Min(r.Before)
}

func (r *suiteRule) with() float64 {
	if len(r.With) == 0 {
		return 0
	}
	return slices.Max(r.With)
}

// unfinished answers the jobs of the suite that did not finish in run, when they did not; a suite
// with no rule (no run of it read) has none.
func (r *suiteRule) unfinished(run *runData) (string, bool) {
	if r == nil {
		return "", false
	}
	why, ok := r.Unfinished[run]
	return why, ok
}

type rankLine struct {
	Key     actionKey
	Config  string
	Median  float64
	Configs []string
}

type skipLine struct {
	Key      actionKey
	Case     string
	Config   string
	OwnRuns  []string
	Baseline string
}

type record struct {
	Command, Commit string
	Runs            []*runData
	Actions         []*action
	Decisions       []decision
	SuiteRuns       []*suiteRun
	Rules           []*suiteRule
	Ranking         []rankLine
	Skips           []skipLine
	SkipNotes       []string
	Unmapped        []string
	Processes       []processRow
	// Evidence names each artifact the record reads no result from: a second copy of a Bazel
	// invocation read elsewhere, or the files of another attempt than the job this snapshot lists.
	Evidence []string
}

// bepReading is one artifact of one run, its BEP file read and its job resolved.
type bepReading struct {
	run *runData
	art *artifact
	bep *bepFile
}

func (b bepReading) where() string { return fmt.Sprintf("run %s, %s", b.run.name(), b.art.Name) }

// readings reads each artifact of the runs, in the order the command line names the runs, and
// keeps each Bazel invocation once: run R and R@n of its latest attempt download the same files,
// and an attempt's snapshot holds the artifacts its job-only re-run carried from the attempt before.
// A copy that its run maps to the job whose run holds its command is kept before one that no job
// maps; between two such, the first is kept. An artifact whose command ran in none of the jobs that
// write it (an earlier attempt read after a re-run uploaded over its files) is read nowhere it does
// not belong. Each copy left out is named in the record's evidence.
func readings(runs []*runData, wf *workflows) ([]bepReading, []string, refused, error) {
	var all []bepReading
	var problems refused
	type staleCopy struct {
		reading bepReading
		why     string
	}
	var stale []staleCopy
	for _, run := range runs {
		for _, art := range run.Artifacts {
			bep, err := readBEP(filepath.Join(art.Dir, "bep.json"))
			if err != nil {
				return nil, nil, nil, err
			}
			r := bepReading{run: run, art: art, bep: bep}
			switch {
			case bep.Command == "":
				problems = append(problems, r.where()+": its bep.json names no command in a started event, so the reader cannot tell which members it selected to test")
				continue
			case bep.UUID == "" || bep.StartMillis == 0:
				problems = append(problems, r.where()+": its bep.json's started event names no invocation id or no start time, so the reader cannot tell one copy of its results from another, or the job that ran them")
				continue
			}
			if why := art.resolve(bep, wf); why != "" {
				stale = append(stale, staleCopy{r, why})
				continue
			}
			all = append(all, r)
		}
	}
	kept := map[string]bepReading{}
	for _, r := range all {
		if first, ok := kept[r.bep.UUID]; !ok || first.art.Job == nil && r.art.Job != nil {
			kept[r.bep.UUID] = r
		}
	}
	var out []bepReading
	var evidence []string
	readJobs := map[int64]bool{}
	for _, r := range all {
		k := kept[r.bep.UUID]
		if k.run == r.run && k.art == r.art {
			out = append(out, r)
			if r.art.Job != nil {
				readJobs[r.art.Job.ID] = true
			}
			continue
		}
		evidence = append(evidence, fmt.Sprintf("%s holds the same Bazel invocation (%s) as %s, which the record reads: this copy adds no result", r.where(), r.bep.UUID, k.where()))
	}
	for _, s := range stale {
		line := fmt.Sprintf("%s: %s; the record reads no result of it here", s.reading.where(), s.why)
		if k, ok := kept[s.reading.bep.UUID]; ok && k.art.Job != nil {
			line += fmt.Sprintf(", and reads them under %s (job %d, attempt %d)", k.where(), k.art.Job.ID, k.art.Job.RunAttempt)
		}
		for _, job := range s.reading.art.Candidates {
			if !readJobs[job.ID] {
				line += fmt.Sprintf("; job %d's own files of attempt %d are in no snapshot read (an attempt's files stay only in a --dir that downloaded them before the next re-run), so the record reads none of its results", job.ID, job.RunAttempt)
			}
		}
		evidence = append(evidence, line)
	}
	return out, evidence, problems, nil
}

// processRow is one result whose test started servers itself, or paid their preparation, each
// start and each preparation named in the record apart from the phases of its rules_itest services
// and its embedded NATS servers.
type processRow struct {
	Key    actionKey
	Config string
	Meas   *measurement
}

// waiting is the record's waiting Postgres targets in the kept file's form.
func (r *record) waiting() map[string]waitingTarget {
	w := map[string]waitingTarget{}
	for _, d := range r.Decisions {
		if d.Status == "waits" {
			w[d.Member.Label] = waitingTarget{Service: d.Service, Bar: d.Bar}
		}
	}
	return w
}

// median is the median of values: the middle one, or the mean of the middle two.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	s := slices.Clone(values)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// analyze reads each member's results from the runs and decides each target, the targets excepted
// names among them.
func analyze(runs []*runData, members []member, wf *workflows, excepted exceptions) (*record, error) {
	index := memberIndex(members)
	rec := &record{Runs: runs}
	var all []*measurement
	sizes := map[string]string{}
	sel := selection{Configs: map[string][]string{}, Shards: map[string]int{}, NoServiceConfigs: map[string][]string{}}
	read, evidence, problems, err := readings(runs, wf)
	if err != nil {
		return nil, err
	}
	rec.Evidence = evidence
	for _, r := range read {
		run, art, bep := r.run, r.art, r.bep
		art.LocalTestJobs = bep.LocalTestJobs
		holdsMember := false
		// A configuration a test command selected a member in is one it runs in, whether or not
		// an attempt of it ran there (its build or its analysis failed, or the job stopped
		// first): with no executed result, it stays not measured.
		for _, label := range slices.Sorted(maps.Keys(bep.Selected)) {
			if _, ok := index[label]; !ok {
				continue
			}
			holdsMember = true
			expected := sel.Configs[label]
			config := bep.Configs + "@" + bep.Selected[label]
			addOnce(&expected, config)
			sel.Configs[label] = expected
			sel.Shards[label] = max(sel.Shards[label], bep.Shards[label])
			if slices.Contains(bep.Tags[label], noTestServices) {
				current := sel.NoServiceConfigs[label]
				addOnce(&current, config)
				sel.NoServiceConfigs[label] = current
			}
			if size := strings.ToUpper(bep.Size[label]); size != "" {
				sizes[label] = size
			}
		}
		for _, res := range bep.Results {
			m, ok := index[res.Label]
			if !ok {
				continue
			}
			holdsMember = true
			where := fmt.Sprintf("run %s, %s: %s (shard %d, run %d, attempt %d)", run.name(), art.Name, res.Label, res.Shard, res.Run, res.Attempt)
			if res.CachedLocally || res.Remote {
				how := "cachedLocally"
				if res.Remote {
					how = "cachedRemotely"
				}
				problems = append(problems, fmt.Sprintf("%s is a cached result (%s): the pilot reads only results the run executed (--config=ci holds --nocache_test_results)", where, how))
				continue
			}
			if !executed(res.Status) {
				continue
			}
			if size := strings.ToUpper(bep.Size[res.Label]); size != "" {
				if size != "SMALL" && size != "MEDIUM" {
					problems = append(problems, fmt.Sprintf("%s has size %s: the pilot permits only small (60 s) and medium (300 s)", where, size))
				}
				sizes[res.Label] = size
			}
			meas := &measurement{
				run: run, art: art, res: res, shards: bep.Shards[res.Label], member: m,
				config:  bep.Configs + "@" + cpuOf(bep, res.ConfigID),
				seconds: float64(res.Millis) / 1000,
				moved:   bep.Kind[res.Label] == serviceTestKind,
				tagged:  slices.Contains(bep.Tags[res.Label], noTestServices),
				tags:    bep.Tags[res.Label],
			}
			if m.noService() {
				problems = append(problems, checkNoService(meas, where)...)
			} else {
				problems = append(problems, readStart(meas, where)...)
			}
			all = append(all, meas)
		}
		if holdsMember && art.Job == nil {
			rec.Unmapped = append(rec.Unmapped, r.where())
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	rec.Actions = group(all, sel, members, sizes)
	rec.Processes = processRows(rec.Actions)
	rec.SuiteRuns, rec.Rules = suites(runs, all, wf)
	ruleOf := map[string]*suiteRule{}
	for _, rule := range rec.Rules {
		ruleOf[rule.Suite] = rule
	}
	status := map[string]string{}
	for _, m := range members {
		d := decide(m, rec.Actions, ruleOf, excepted)
		rec.Decisions = append(rec.Decisions, d)
		status[m.Label] = d.Status
	}
	for _, sr := range rec.SuiteRuns {
		// A run whose suite did not finish has no work path, and no S or B rests on it.
		if ruleOf[sr.Suite].Over && sr.Moved && len(sr.Path.Unfinished) == 0 {
			sr.Added = added(sr, all, status)
		}
	}
	rec.Ranking = rank(rec.Actions, excepted)
	rec.Skips, rec.SkipNotes = skips(rec.Actions)
	return rec, nil
}

func cpuOf(bep *bepFile, configID string) string {
	if cpu, ok := bep.CPU[configID]; ok {
		return cpu
	}
	return "unknown-cpu"
}

// readStart reads the parts of a result's start, and answers each part that a result which ran a
// service on its own misses. A Postgres member that ran wrapped in a service_test holds initdb,
// start and healthy (a target that makes no template has no template line, which reads as 0), and,
// when it is a NATS member too whose file holds a line of an embedded NATS server, nats-start and
// nats-ready: the testnats helpers write both on each embedded server's first launch, so one whose
// file holds no such line and no nats-server process's pair started no NATS server, and measured
// its own Postgres start alone, never a NATS start of 0. A NATS member whose file holds a line of
// an embedded NATS server holds both of those, and one whose test started nats-server processes
// (the infra/gcp cluster tests) has their pairs as its NATS start: so does a Postgres member that
// kept the job's Postgres and ran its NATS in its process (retained), whose NATS start counts and
// whose Postgres start this result does not measure. Each server a test started itself is in its
// result's start, each pair of process-start and process-ready once (readTiming refuses half of
// one) and each process-prepare once. A target that starts its servers itself and takes no other
// (member.inside) measured its start only where a server started: a process's pair, or the
// Postgres phases of a service_test of its own; a process-prepare readies no server. Any other
// result ran on the job's servers and measured no start: its start stays nil, never a start of 0.
// Beside those parts, the file must hold the start of each server the result is shown to have
// started: each itest_service svcinit started (serviceStarts), and each server a passing test of
// it declares that it starts itself (checkDeclared). The class alone requires none: a wrapped
// member is in the runfiles-binary class by its service's pinned Postgres.
func readStart(meas *measurement, where string) []string {
	m := meas.member
	path := ""
	if meas.res.Log != "" {
		path = filepath.Join(meas.art.Dir, "testlogs", outputsDir(meas.res.Log), "services-start.jsonl")
	} else if meas.moved {
		return []string{where + " ran in a service_test, and its BEP TestResult names no test.log beside which its services-start.jsonl would be"}
	}
	s := newStartTimes()
	found := false
	if path != "" {
		var err error
		if s, found, err = readTiming(path); err != nil {
			return []string{fmt.Sprintf("%s: %v", where, err)}
		}
	}
	pids, problems := serviceStarts(meas, where, s)
	missing := problems
	needs := func(why string, parts ...string) {
		for _, part := range parts {
			if !s.has(part) || (part == "nats-ready" && !s.hasLaunchReady()) {
				state := ""
				if !found {
					state = " (it wrote no services-start.jsonl)"
				}
				missing = append(missing, fmt.Sprintf("%s %s, and its services-start.jsonl holds no %s line%s", where, why, part, state))
			}
		}
	}
	if s.natsLines() {
		for _, server := range s.servers() {
			if server.Service != "nats" || server.Server == "" ||
				!slices.ContainsFunc(natsParts, func(part string) bool { _, ok := server.Parts[part]; return ok }) {
				continue
			}
			if _, ok := server.Parts["nats-start"]; !ok {
				missing = append(missing, fmt.Sprintf("%s: server %q, pids %v has no nats-start line", where, server.Server, server.PIDs))
			}
			if _, ok := server.Parts["nats-ready"]; !ok {
				missing = append(missing, fmt.Sprintf("%s: server %q, pids %v has no nats-ready line for launch (admission and cluster readiness do not replace it)", where, server.Server, server.PIDs))
			}
		}
	}
	switch {
	case m.postgres() && ownsPostgres(meas):
		needs("ran on its own Postgres server (a service_test)", "initdb", "start", "healthy")
		if m.natsLike() && s.natsLines() {
			needs("ran its NATS server in its own process beside its own Postgres", "nats-start", "nats-ready")
		}
		meas.pgOwn, meas.natsOwn = true, m.natsLike() && (s.natsLines() || s.started("nats"))
	case m.natsLike() && s.natsLines():
		if m.postgres() {
			needs("ran its NATS server in its own process beside the job's Postgres", "nats-start", "nats-ready")
		} else {
			needs("ran its NATS server in its own process", "nats-start", "nats-ready")
		}
		meas.natsOwn = true
	case m.natsLike() && s.started("nats"):
		meas.natsOwn = true
	case m.inside() && ownsPostgres(meas):
		needs("ran on its own Postgres server (a service_test)", "initdb", "start", "healthy")
		meas.pgOwn = true
	}
	missing = append(missing, checkDeclared(meas, where, s, pids)...)
	if len(missing) > 0 {
		meas.pgOwn, meas.natsOwn = false, false
		return missing
	}
	if len(s.Observations) > 0 {
		meas.timing = &s
	}
	meas.process = len(s.Processes) > 0
	if meas.pgOwn || meas.natsOwn || meas.process || (m.postgres() && s.has("process-prepare")) {
		meas.start = &s
	}
	return nil
}

// serviceStarts answers each itest_service that svcinit started for a result of a service_test,
// by its lines in the result's test.log, whose start the result's services-start.jsonl does not
// hold: the Postgres phases of the pid svcinit names, or the process-start and process-ready of
// that pid, which an itest_service other than Postgres (SeaweedFS) writes. It gives the pids of
// those services, whose processes no test of the result started.
func serviceStarts(meas *measurement, where string, s startTimes) ([]int, []string) {
	if !meas.moved {
		return nil, nil
	}
	started, err := readSvcinit(filepath.Join(meas.art.Dir, "testlogs", meas.res.Log))
	if err != nil {
		return nil, []string{fmt.Sprintf("%s ran in a service_test, and its test.log, whose svcinit lines name the servers started for it, cannot be read: %v", where, err)}
	}
	meas.services = started
	if len(started) == 0 {
		return nil, []string{where + ` ran in a service_test, and its test.log holds no svcinit line that starts a service ("<time> Starting @@<label>")`}
	}
	var pids []int
	var problems []string
	for _, service := range started {
		switch {
		case service.PID == 0:
			problems = append(problems, fmt.Sprintf("%s: svcinit started %s, and its test.log names no pid of it in a health check line, so its start cannot be found", where, service.Label))
		case !s.startOf(service.PID):
			problems = append(problems, fmt.Sprintf("%s: svcinit started %s (pid %d), and its services-start.jsonl holds no start of that pid: neither its initdb, start and healthy lines nor its process-start and process-ready", where, service.Label, service.PID))
		default:
			pids = append(pids, service.PID)
		}
	}
	return pids, problems
}

// ownsPostgres uses svcinit's actual labels, not the wrapper's rule kind.
func ownsPostgres(meas *measurement) bool {
	return slices.ContainsFunc(meas.services, func(s startedService) bool {
		return s.Label == pgService || s.Label == pgStatService
	})
}

// checkDeclared answers each server that a passing test of a result starts itself by its target's
// declaration (processTag) and whose start the result's services-start.jsonl does not hold: each
// declared test that passed in the result's test.xml starts at least one server of its service, so
// the file holds at least as many process pairs of that service, the pids of the result's
// itest_services left out. A declared test that the action did not run (a part's -test.run, a
// shard, a skip) or that failed declares nothing of the action.
func checkDeclared(meas *measurement, where string, s startTimes, services []int) []string {
	declared, bad := declaredStarts(meas.tags)
	var problems []string
	for _, tag := range bad {
		problems = append(problems, fmt.Sprintf("%s: its tag %q is no %s<service>:<TopLevelTestName> with a service of %v and a top-level test's name", where, tag, processTag, processServices))
	}
	if len(declared) == 0 {
		return problems
	}
	if meas.res.XML == "" {
		return append(problems, fmt.Sprintf("%s declares servers its tests start (its %s tags), and its BEP TestResult names no test.xml that shows which of those tests passed", where, processTag))
	}
	c, err := readCases(filepath.Join(meas.art.Dir, "testlogs", meas.res.XML))
	if err != nil {
		return append(problems, fmt.Sprintf("%s declares servers its tests start (its %s tags), and its test.xml cannot be read: %v", where, processTag, err))
	}
	for _, service := range slices.Sorted(maps.Keys(declared)) {
		var passed []string
		for _, test := range declared[service] {
			if c.Ran[test] && !c.Failed[test] {
				passed = append(passed, test)
			}
		}
		if len(passed) == 0 {
			continue
		}
		n := 0
		for _, p := range s.Processes {
			if p.Service == service && !slices.Contains(services, p.PID) {
				n++
			}
		}
		if n < len(passed) {
			problems = append(problems, fmt.Sprintf("%s: %s passed, and its tags (%s%s:<test>) declare that each starts a %s server itself, and its services-start.jsonl holds %s of a %s server its tests started, fewer than %d", where, strings.Join(passed, ", "), processTag, service, service, plural(n, "start"), service, len(passed)))
		}
	}
	return problems
}

// outputsDir is the directory of a test action's undeclared outputs beside its test.log:
// test.outputs, or attempt_<n>.outputs beside test_attempts/attempt_<n>.log, the name Bazel gives
// each output of an attempt it retried (StandaloneTestStrategy renames "test" to "attempt_<n>").
func outputsDir(log string) string {
	dir, base := filepath.Dir(log), filepath.Base(log)
	if strings.HasPrefix(base, "attempt_") && strings.HasSuffix(base, ".log") {
		return filepath.Join(dir, strings.TrimSuffix(base, ".log")+".outputs")
	}
	return filepath.Join(dir, "test.outputs")
}

// selection is what the runs' BEP files show of the members their test commands selected, whether
// or not an attempt of one ran: the configurations each member was selected in, and its shard count.
type selection struct {
	Configs          map[string][]string
	Shards           map[string]int
	NoServiceConfigs map[string][]string // only selections tagged no-test-services
}

// group puts the results into test actions and their configurations. Each shard of a member has
// a line in each configuration a test command selected it in or a result of it ran in, one with no
// result among them; a member that no run selected has an action with no configuration, so each
// member has a line. No line is made up from what the runs did not select.
func group(all []*measurement, sel selection, members []member, sizes map[string]string) []*action {
	shards := map[string]int{}
	configs := map[string][]string{}
	for label, expected := range sel.Configs {
		configs[label] = slices.Clone(expected)
		shards[label] = sel.Shards[label]
	}
	for _, meas := range all {
		shards[meas.res.Label] = max(shards[meas.res.Label], meas.shards, meas.res.Shard, 1)
		expected := configs[meas.res.Label]
		addOnce(&expected, meas.config)
		configs[meas.res.Label] = expected
	}
	byKey := map[actionKey]*action{}
	var actions []*action
	for _, meas := range all {
		key := actionKey{Label: meas.res.Label, Shard: meas.res.Shard, Shards: shards[meas.res.Label]}
		a := byKey[key]
		if a == nil {
			a = &action{Key: key, Member: meas.member, Size: sizes[key.Label]}
			byKey[key] = a
			actions = append(actions, a)
		}
		i := slices.IndexFunc(a.Configs, func(c *configLine) bool { return c.Config == meas.config })
		if i < 0 {
			a.Configs = append(a.Configs, &configLine{Config: meas.config})
			i = len(a.Configs) - 1
		}
		c := a.Configs[i]
		c.Results = append(c.Results, meas)
		if meas.own() {
			c.Own = append(c.Own, meas.seconds)
			c.Starts = append(c.Starts, *meas.start)
			if round, ok := meas.art.Job.round(); ok && meas.res.ConfigID != "" && !strings.HasSuffix(meas.config, "@unknown-cpu") {
				addOnce(&c.Rounds, round)
			}
		} else {
			c.OnJob = append(c.OnJob, meas.seconds)
		}
		if meas.retained() {
			c.Retained = append(c.Retained, meas.start.inProcess())
		}
		if meas.art.Suite != "" {
			addOnce(&c.Suites, meas.art.Suite)
		}
		addOnce(&c.Runs, meas.run.name())
		addOnce(&c.Strategy, meas.res.Strategy)
	}
	for _, m := range members {
		count := max(shards[m.Label], 1)
		for shard := range count {
			key := actionKey{Label: m.Label, Shard: shard + 1, Shards: count}
			if byKey[key] == nil {
				actions = append(actions, &action{Key: key, Member: m, Size: sizes[m.Label]})
			}
		}
	}
	for _, a := range actions {
		// A missing shard/configuration must not disappear and let the target move.
		for _, config := range configs[a.Key.Label] {
			if !slices.ContainsFunc(a.Configs, func(c *configLine) bool { return c.Config == config }) {
				a.Configs = append(a.Configs, &configLine{Config: config})
			}
		}
		slices.SortFunc(a.Configs, func(x, y *configLine) int { return cmp.Compare(x.Config, y.Config) })
		for _, c := range a.Configs {
			c.NoServiceRequired = slices.Contains(sel.NoServiceConfigs[a.Key.Label], c.Config)
			slices.SortFunc(c.Rounds, func(x, y runRef) int {
				return cmp.Or(cmp.Compare(x.ID, y.ID), cmp.Compare(x.Attempt, y.Attempt))
			})
			slices.Sort(c.Suites)
			slices.Sort(c.Strategy)
		}
	}
	slices.SortFunc(actions, func(x, y *action) int {
		return cmp.Or(cmp.Compare(x.Key.Label, y.Key.Label), cmp.Compare(x.Key.Shard, y.Key.Shard))
	})
	return actions
}

// processRows are the results whose start holds a server their test started itself or its
// preparation, in the record's order of actions and configurations.
func processRows(actions []*action) []processRow {
	var rows []processRow
	for _, a := range actions {
		for _, c := range a.Configs {
			for _, meas := range c.Results {
				if meas.start != nil && (len(meas.start.Processes) > 0 || len(meas.start.Prepares) > 0) {
					rows = append(rows, processRow{Key: a.Key, Config: c.Config, Meas: meas})
				}
			}
		}
	}
	return rows
}

func addOnce[T comparable](list *[]T, v T) {
	if !slices.Contains(*list, v) {
		*list = append(*list, v)
	}
}

// suites gives each suite that holds a member its work path in each run, and the suite rule's
// outcome over the runs: a run is before the move when no member of the suite ran on its own
// servers in it (its own Postgres, its NATS in its process, or a server it started itself from its
// runfiles), and with the move otherwise. A run in which a job of the suite failed, was cancelled
// or had not ended has no work path: the rule reads none from it, it is named in the rule's
// Unfinished, and the record still shows the times the jobs API gave.
func suites(runs []*runData, all []*measurement, wf *workflows) ([]*suiteRun, []*suiteRule) {
	var out []*suiteRun
	rules := map[string]*suiteRule{}
	var names []string
	for _, run := range runs {
		var held []string
		moved := map[string]bool{}
		for _, meas := range all {
			if meas.run != run || meas.art.Suite == "" {
				continue
			}
			addOnce(&held, meas.art.Suite)
			if meas.own() || meas.retained() {
				moved[meas.art.Suite] = true
			}
		}
		slices.Sort(held)
		for _, suite := range held {
			sr := &suiteRun{Suite: suite, Run: run, Path: workPath(run, wf, suite), Moved: moved[suite]}
			out = append(out, sr)
			rule := rules[suite]
			if rule == nil {
				rule = &suiteRule{Suite: suite, Unfinished: map[*runData]string{}}
				rules[suite] = rule
				names = append(names, suite)
			}
			switch {
			case len(sr.Path.Unfinished) > 0:
				rule.Unfinished[run] = strings.Join(sr.Path.Unfinished, "; ")
			case sr.Moved:
				rule.With = append(rule.With, sr.Path.Seconds)
			default:
				rule.Before = append(rule.Before, sr.Path.Seconds)
			}
		}
	}
	slices.Sort(names)
	var out2 []*suiteRule
	for _, name := range names {
		rule := rules[name]
		before, with := rule.before(), rule.with()
		switch {
		case len(rule.Before) > 0 && before > suiteBar:
			rule.Over = true
			rule.Text = "over 480 s before the move: the move goes ahead"
		case len(rule.Before) > 0 && len(rule.With) > 0 && with > suiteBar:
			rule.TakesOver = true
			rule.Text = "within 480 s before the move and over it with the move: its moved Postgres targets wait for a cut"
		case len(rule.Before) > 0 && len(rule.With) > 0:
			rule.Text = "within 480 s before the move and with it"
		case len(rule.Before) > 0:
			rule.Text = "within 480 s before the move; no finished run read moved a target of it"
		case len(rule.With) == 0:
			rule.Text = "not measured: no run read finished the suite"
		case with > suiteBar:
			rule.Over = true
			rule.Text = "over 480 s with the move; no before-move path was measured, so the Postgres suite decision is not measured"
		default:
			rule.Text = "within 480 s with the move; no before-move path was measured, so the Postgres suite decision is not measured"
		}
		if n := len(rule.Unfinished); n > 0 {
			rule.Text += fmt.Sprintf("; %s of it read no work path, since a job of the suite did not finish there", plural(n, "run"))
		}
		out2 = append(out2, rule)
	}
	slices.SortStableFunc(out, func(x, y *suiteRun) int { return cmp.Compare(x.Suite, y.Suite) })
	return out, out2
}

// decide applies the bars to one member: each configuration and shard needs owned starts from
// two original CI rounds before a move or a wait can receive a bar. A median over half the limit,
// or a suite the move takes over 480 s, is a bar. Postgres targets with a bar wait; NATS and
// process-only targets move with it named (D2). An image-subject exception is decided
// before any of that: it keeps Docker in a no-sandbox target of its own and takes no service URL
// from the job, so it has no start to measure and no job's server to keep.
func decide(m member, actions []*action, ruleOf map[string]*suiteRule, excepted exceptions) decision {
	d := decision{Member: m}
	if version, ok := excepted.Version[m.Label]; ok {
		d.Status = "excepted"
		d.Reason = fmt.Sprintf("a line of %s excepts it from R10 by the approved test-isolation spec version %s: it keeps Docker in a no-sandbox target of its own and takes no service URL from the job, so it owns no server and keeps none of the job's", excepted.File, version)
		return d
	}
	if m.noService() {
		return decideNoService(d, actions)
	}
	var mine []*action
	for _, a := range actions {
		if a.Key.Label != m.Label {
			continue
		}
		if len(a.Configs) == 0 {
			d.Status, d.Reason = "not measured", "no executed result in the runs read"+a.Key.suffix()
			return d
		}
		mine = append(mine, a)
	}
	var short []string
	for _, a := range mine {
		for _, c := range a.Configs {
			if len(c.Rounds) < minOwnedRounds {
				if len(c.Own) < minOwnedRounds {
					short = append(short, fmt.Sprintf("%s%s has %s with its start, of %d executed", c.Config, a.Key.suffix(), plural(len(c.Own), "result"), len(c.Results)))
				} else {
					short = append(short, fmt.Sprintf("%s%s has %s with its start, of %d results with their start and %d executed: at least %d distinct original (run_id, run_attempt) pairs are required", c.Config, a.Key.suffix(), plural(len(c.Rounds), "qualifying CI round"), len(c.Own), len(c.Results), minOwnedRounds))
				}
			}
			if slices.ContainsFunc(c.Results, func(meas *measurement) bool { return meas.own() && meas.art.Job == nil }) {
				short = append(short, c.Config+a.Key.suffix()+": no job mapping for a measured start, so its suite cannot be checked")
			}
			// A Postgres target moves only on suite paths that the runs of its own results finished:
			// a cut-short path could hide a suite the move takes over 480 s.
			for _, meas := range c.Results {
				if !m.postgres() || !meas.own() {
					continue
				}
				if why, ok := ruleOf[meas.art.Suite].unfinished(meas.run); ok {
					addOnce(&short, fmt.Sprintf("run %s holds its start in %s%s, and its suite %s did not finish there (%s), so no work path of the suite is read from it", meas.run.name(), c.Config, a.Key.suffix(), meas.art.Suite, why))
				}
			}
		}
	}
	if len(short) > 0 {
		d.Status, d.Reason = "not measured", strings.Join(short, "; ")
		return d
	}
	worst := 0.0
	var suitesOf []string
	for _, a := range mine {
		limit := limitSeconds(a.Size)
		for _, c := range a.Configs {
			for _, s := range c.Suites {
				addOnce(&suitesOf, s)
			}
			med := median(c.Own)
			if med > limit/2 && med/limit > worst {
				worst = med / limit
				d.Bar = fmt.Sprintf("half-limit %s %ss/%ss", c.Config, oneDecimal(med), integer(limit))
				d.Reason = fmt.Sprintf("its median with its start in %s%s, %s s, is over half its limit of %s s", c.Config, a.Key.suffix(), seconds3(med), integer(limit))
			}
		}
	}
	if d.Bar == "" {
		slices.Sort(suitesOf)
		for _, s := range suitesOf {
			if rule := ruleOf[s]; rule != nil && rule.TakesOver {
				d.Bar = fmt.Sprintf("suite %s %ss", s, integer(rule.with()))
				d.Reason = fmt.Sprintf("its suite %s was within 480 s before the move (%s s) and is over it with the move (%s s)", s, integer(rule.before()), integer(rule.with()))
				break
			}
		}
	}
	if d.Bar == "" && m.postgres() {
		for _, suite := range suitesOf {
			if rule := ruleOf[suite]; rule == nil || len(rule.Before) == 0 {
				d.Status = "not measured"
				d.Reason = "suite " + suite + ": no work path before the move"
				return d
			}
		}
	}
	switch {
	case d.Bar != "" && m.postgres():
		d.Status = "waits"
		d.Service = waitingService(mine)
		d.Reason += ": it keeps the job's server until a cut brings it within its bars"
	case d.Bar != "" && m.natsLike():
		d.Status = "moves"
		d.Reason = "a NATS target moves (D2), and its line names the bar for the later suite cuts: " + d.Reason
	case d.Bar != "":
		d.Status = "moves"
		d.Reason = "a target that starts its servers itself from its runfiles has no job's server to keep, so it moves, and its line names the bar for the later suite cuts: " + d.Reason
	default:
		d.Status = "moves"
		d.Reason = "within half its limit with its start in each configuration, and within its suites' rule"
	}
	return d
}

// pgService is the itest_service of the primary job server's settings.
const pgService = "//bazel/postgres:server"

// pgStatService is the itest_service of the second job server's settings.
const pgStatService = "//bazel/postgres:server_pg_stat"

// waitingService is the job's service a waiting Postgres target keeps: postgres-5433, the second
// server, for a target that ran on //bazel/postgres:server_pg_stat (svcinit's "Starting" line in its
// test.log, read through its colour escapes), whose env names DISPATCH_PG_STAT_DATABASE_URL;
// postgres for any other.
func waitingService(actions []*action) string {
	for _, a := range actions {
		for _, c := range a.Configs {
			for _, meas := range c.Results {
				if !meas.own() || !meas.moved || meas.res.Log == "" {
					continue
				}
				if slices.ContainsFunc(meas.services, func(s startedService) bool { return s.Label == pgStatService }) {
					return "postgres-5433"
				}
			}
		}
	}
	return "postgres"
}

// added records S and B separately for each job of the longest chain.
// Waiting targets use measured retained starts when the cohort has them for that action and configuration.
// Otherwise, their owned samples supply only inProcess components, explicitly marked as derived.
// J is the job's --local_test_jobs, else its observed CPU count. Without either, J and B are unknown.
func added(sr *suiteRun, all []*measurement, status map[string]string) []*addedStart {
	type cohortAction struct {
		label, config string
		shard         int
	}
	key := func(m *measurement) cohortAction {
		return cohortAction{m.res.Label, m.config, m.res.Shard}
	}
	retained := map[cohortAction]bool{}
	for _, meas := range all {
		if meas.retained() {
			retained[key(meas)] = true
		}
	}
	var rows []*addedStart
	for _, job := range sr.Path.Jobs {
		a := &addedStart{Job: job, J: concurrency(sr.Run, job)}
		for _, meas := range all {
			if meas.run != sr.Run || meas.art.Job != job {
				continue
			}
			var start float64
			switch {
			case status[meas.res.Label] == "moves" && meas.own():
				start = meas.start.total()
				a.Measured = true
			case status[meas.res.Label] == "waits" && meas.retained():
				start = meas.start.inProcess()
				a.Measured = true
			case status[meas.res.Label] == "waits" && meas.member.postgres() && meas.pgOwn && !retained[key(meas)]:
				start = meas.start.inProcess()
				a.Derived += start
				a.DerivedSamples++
			default:
				continue
			}
			a.S += start
			a.Max = max(a.Max, start)
		}
		if a.Measured || a.DerivedSamples > 0 {
			rows = append(rows, a)
		}
	}
	if len(rows) == 0 && len(sr.Path.Jobs) > 0 {
		job := sr.Path.Jobs[len(sr.Path.Jobs)-1]
		rows = append(rows, &addedStart{Job: job, J: concurrency(sr.Run, job)})
	}
	return rows
}

// concurrency is a job's test concurrency: the --local_test_jobs a BEP of the job shows, else the
// runner's CPU count its log printed, else 0 (unknown).
func concurrency(run *runData, job *apiJob) int {
	for _, art := range run.Artifacts {
		if art.Job == job && art.LocalTestJobs > 0 {
			return art.LocalTestJobs
		}
	}
	return run.Cache[job.ID].RunnerCPUs
}

// rank orders the Postgres test actions by the median of all their executed results in the runs
// read. The half-limit decision remains per configuration. The ranking keeps those medians as
// diagnostics, but does not substitute their maximum for the requested target median.
func rank(actions []*action, excepted exceptions) []rankLine {
	var lines []rankLine
	for _, a := range actions {
		if _, ok := excepted.Version[a.Key.Label]; ok {
			continue
		}
		if !a.Member.postgres() || a.Member.noService() || len(a.Configs) == 0 {
			continue
		}
		line := rankLine{Key: a.Key, Config: "all configurations"}
		var durations []float64
		for _, c := range a.Configs {
			seconds := append(slices.Clone(c.OnJob), c.Own...)
			durations = append(durations, seconds...)
			if len(seconds) == 0 {
				line.Configs = append(line.Configs, c.Config+" not measured (0)")
			} else {
				line.Configs = append(line.Configs, fmt.Sprintf("%s %s (%d)", c.Config, seconds3(median(seconds)), len(seconds)))
			}
			if len(a.Configs) == 1 {
				line.Config = c.Config
			}
		}
		if len(durations) == 0 {
			continue
		}
		line.Median = median(durations)
		lines = append(lines, line)
	}
	slices.SortStableFunc(lines, func(x, y rankLine) int {
		return cmp.Or(cmp.Compare(y.Median, x.Median), cmp.Compare(x.Key.Label, y.Key.Label), cmp.Compare(x.Key.Shard, y.Key.Shard))
	})
	return lines
}

// skips compares each configuration separately. The comparison uses the last result on the job's
// servers, so a case excluded in race cannot hide a new skip in a plain configuration.
func skips(actions []*action) ([]skipLine, []string) {
	var lines []skipLine
	var notes []string
	xmlOf := func(meas *measurement) string {
		if meas.res.XML == "" {
			return ""
		}
		return filepath.Join(meas.art.Dir, "testlogs", meas.res.XML)
	}
	for _, a := range actions {
		for _, c := range a.Configs {
			var own []*measurement
			var baseline *measurement
			for _, meas := range c.Results {
				switch {
				case meas.own():
					own = append(own, meas)
				case !meas.moved && (baseline == nil || meas.res.StartMillis > baseline.res.StartMillis):
					baseline = meas
				}
			}
			if len(own) == 0 {
				continue
			}
			where := a.Key.Label + a.Key.suffix() + " in " + c.Config
			if baseline == nil {
				notes = append(notes, where+": skip comparison not measured: no result on the job's server")
				continue
			}
			before, err := readCases(xmlOf(baseline))
			if err != nil {
				notes = append(notes, fmt.Sprintf("%s: cannot read test.xml from baseline run %s: %v", where, baseline.run.name(), err))
				continue
			}
			skipped := map[string][]string{}
			for _, meas := range own {
				after, err := readCases(xmlOf(meas))
				if err != nil {
					notes = append(notes, fmt.Sprintf("%s: cannot read test.xml from moved run %s: %v", where, meas.run.name(), err))
					continue
				}
				for name := range after.Skipped {
					if before.Ran[name] {
						runs := skipped[name]
						addOnce(&runs, meas.run.name())
						skipped[name] = runs
					}
				}
			}
			names := make([]string, 0, len(skipped))
			for name := range skipped {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				lines = append(lines, skipLine{Key: a.Key, Config: c.Config, Case: name, OwnRuns: skipped[name], Baseline: baseline.run.name()})
			}
		}
	}
	return lines, notes
}

func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func seconds3(v float64) string { return fmt.Sprintf("%.3f", v) }

// Keep the sub-millisecond precision of a median without rounding a broken bar back to its limit.
func oneDecimal(v float64) string {
	s := strings.TrimRight(fmt.Sprintf("%.4f", v), "0")
	if strings.HasSuffix(s, ".") {
		s += "0"
	}
	return s
}

func integer(v float64) string { return fmt.Sprintf("%d", int64(math.Round(v))) }
