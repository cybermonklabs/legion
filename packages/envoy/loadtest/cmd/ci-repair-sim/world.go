package main

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

// The CI kinds GitHub sends and the stand-in answers.
const (
	KindCheckRun    = "check_run"
	KindCheckSuite  = "check_suite"
	KindWorkflowRun = "workflow_run"
	KindWorkflowJob = "workflow_job"
)

// The kinds of head (plan D7, need 9): an open or merged pull request's head, a merge-group head,
// a default-branch push head, and any other.
const (
	HeadPullRequest = "pull_request"
	HeadMergeGroup  = "merge_group"
	HeadPush        = "push"
	HeadOther       = "other"
)

// The reasons a delivery is withheld (the brief's (a) to (e)).
const (
	ReasonA = "a" // 0.1 % of check_run created, check_run completed and check_suite completed
	ReasonB = "b" // 0.05 % of suites lose check_suite completed and workflow_run completed together
	ReasonC = "c" // 0.05 % of heads lose every delivery after their first check run's creation
	ReasonD = "d" // 10 % of re-runs lose attempt 2's workflow_run completed, 10 % its check_suite completed
	ReasonE = "e" // 0.1 % of workflow_run completions; 0.05 % of merge-group and push heads go quiet
)

// ActionsAppID is GitHub Actions' App id, the App of every suite and check run the run makes.
const ActionsAppID = 15368

// AppID is the numeric id of the App Dispatch authenticates as against the stand-in, and
// InstallationID the one installation that covers every repository of the run.
const (
	AppID          = 4242
	InstallationID = 7
)

// The rates file's 1x hour (rates-e1-intake.json, 2026-12-18T20Z) the run drives at its scale:
// workflow_run deliveries (requested, in progress, completed: three an attempt) and check_run
// deliveries (created, completed: two a check run).
const (
	rateWorkflowRuns = 14877.0
	rateCheckRuns    = 121212.0
)

// The brief's shares.
const (
	shareReRun        = 0.05
	sharePartial      = 0.5
	shareFed          = 0.5
	shareOneFewer     = 0.2
	shareLoseRun      = 0.1
	shareLoseSuite    = 0.1
	shareA            = 0.001
	shareB            = 0.0005
	shareC            = 0.0005
	shareE            = 0.001
	shareEQuiet       = 0.0005
	shareSuiteRequest = 994.0 / 5048.0 // check_suite requested of completed, rates-e1-intake.json's weights
	// sharePullRequestSync is the share of a new pull-request head that is a push to an open pull
	// request rather than a new one (synchronize 0.0892 against opened 0.0311 of the corpus mix of
	// rates-e1-intake.json), and shareMerge the share of pull-request heads whose pull request
	// merges (closed 0.0134 of those 0.1203).
	sharePullRequestSync = 0.0892 / (0.0892 + 0.0311)
	shareMerge           = 0.0134 / (0.0892 + 0.0311)
)

// skewMax is the largest skew the run draws between two related deliveries. Until Step 0b measures
// production's, plan §6 Step 6 ("Durations and skew") varies it from zero to two minutes, G's floor
// (cievents.DefaultWaits), in both arrival orders.
const skewMax = 2 * time.Minute

// skewPairs are Step 0b's pairs of related deliveries (plan §6 Step 0b), A and B: a job's
// workflow_job and check_run completions; a suite's completion and its last check run's (the
// attempt's check_run completed that arrives last); a workflow run's completion and its suite's.
var skewPairs = [3]struct{ A, B string }{
	{"workflow_job completed", "check_run completed"},
	{"check_suite completed", "last check_run completed"},
	{"workflow_run completed", "check_suite completed"},
}

// Phase is one stretch of the run at Scale times the rates file's 1x hour.
type Phase struct {
	Name     string
	Duration time.Duration
	Scale    float64
}

// Config is one run's world: its random seed, its traffic's start, its phases, its repositories,
// and the directory of the recorded bodies the deliveries are made from.
type Config struct {
	Seed     uint64
	Start    time.Time
	Phases   []Phase
	Owner    string
	Repos    int
	Fixtures string
}

// DefaultConfig is the brief's run: 1x for an hour, 10x for three, 1x for two, eight repositories
// of one owner, with the bodies of scripts/fixtures/github/recorded from this package's directory.
func DefaultConfig(seed uint64, start time.Time) Config {
	return Config{
		Seed:  seed,
		Start: start.UTC(),
		Phases: []Phase{
			{Name: "1x", Duration: time.Hour, Scale: 1},
			{Name: "10x", Duration: 3 * time.Hour, Scale: 10},
			{Name: "1x-after", Duration: 2 * time.Hour, Scale: 1},
		},
		Owner:    "simorg",
		Repos:    8,
		Fixtures: filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded"),
	}
}

// End is when the run's last phase ends: no head starts after it.
func (c Config) End() time.Time {
	end := c.Start
	for _, p := range c.Phases {
		end = end.Add(p.Duration)
	}
	return end
}

// PhaseAt is the phase t falls in, "" before the start or after the end.
func (c Config) PhaseAt(t time.Time) string {
	at := c.Start
	for _, p := range c.Phases {
		if !t.Before(at) && t.Before(at.Add(p.Duration)) {
			return p.Name
		}
		at = at.Add(p.Duration)
	}
	return ""
}

// Head is one commit the run's CI runs at.
type Head struct {
	ID      int
	Repo    string
	SHA     string
	Kind    string
	PushToo bool
	At      time.Time
	PR      *PullRequest
	Runs    []*WorkflowRun
	// Quiet is the reason (ReasonC or ReasonE) the head loses every delivery after Cut, its first
	// check run's created delivery; "" for a head that loses none.
	Quiet string
	Cut   time.Time
}

// PullRequest is one pull request of the run: its heads, in order, and when it merged (zero while
// open). Its last head is its current or final head.
type PullRequest struct {
	Repo     string
	Number   int
	Heads    []*Head
	MergedAt time.Time
}

// CurrentAt is the pull request's current head at t, nil before its first.
func (p *PullRequest) CurrentAt(t time.Time) *Head {
	var current *Head
	for _, h := range p.Heads {
		if !h.At.After(t) {
			current = h
		}
	}
	return current
}

// WorkflowRun is one GitHub Actions run and its one check suite.
type WorkflowRun struct {
	ID       int64
	Number   int
	Head     *Head
	Suite    *Suite
	Event    string
	Default  bool
	Branch   string
	Workflow int
	Attempts []*Attempt
	ReRun    *ReRun
	// LostTogether: its attempt 1's check_suite and workflow_run completions are withheld (b).
	LostTogether bool
}

// ReRun is how a run's second attempt goes: partial (only some jobs run again), fed (its jobs send
// workflow_job deliveries), one job fewer than attempt 1, and which completion of it is withheld
// (KindWorkflowRun, KindCheckSuite or none).
type ReRun struct {
	Partial, Fed, OneFewer bool
	Lose                   string
}

// Suite is a run's check suite: one for every attempt of the run.
type Suite struct {
	ID  int64
	Run *WorkflowRun
}

// Attempt is one attempt of a run: when it started, when its first job started, when its last job
// completed, when GitHub completed its suite and its workflow run, its jobs, and whether its jobs
// send workflow_job deliveries.
type Attempt struct {
	N                      int
	Start, FirstStart, End time.Time
	SuiteDoneAt, RunDoneAt time.Time
	Jobs                   []*CheckRun
	Fed                    bool
	Conclusion             string
	Run                    *WorkflowRun
}

// CheckRun is one job and its check run (the same id). Created, Started and Completed are when its
// state changes; StartedField and CompletedField are what its body says (a carried-over run holds
// attempt 1's).
type CheckRun struct {
	ID                           int64
	Name                         string
	Attempt                      *Attempt
	Created, Started, Completed  time.Time
	StartedField, CompletedField time.Time
	Conclusion                   string
	Ran                          bool
	CarriedFrom                  *CheckRun
}

// Delivery is one webhook delivery GitHub makes: when, of what kind and action, about which head,
// run, attempt and check run, and why it is withheld ("" for one that is sent).
type Delivery struct {
	At       time.Time
	Kind     string
	Action   string
	Head     *Head
	Run      *WorkflowRun
	Attempt  int
	Job      *CheckRun
	Withheld string
	// Seq is the delivery's place in World.Deliveries.
	Seq int
}

// EventAt is the moment the delivery's body describes, at or before its arrival: a completion's is
// when its object completed, which the skew from a related delivery can put before its arrival.
func (d *Delivery) EventAt() time.Time {
	if d.Action != "completed" {
		return d.At
	}
	switch d.Kind {
	case KindCheckRun, KindWorkflowJob:
		return d.Job.Completed
	case KindCheckSuite:
		return d.Run.Attempts[d.Attempt-1].SuiteDoneAt
	case KindWorkflowRun:
		return d.Run.Attempts[d.Attempt-1].RunDoneAt
	}
	return d.At
}

// World is the whole truth of one run: every head, run, suite and check run, and every delivery
// in the order GitHub makes them, withheld ones included.
type World struct {
	Config     Config
	Heads      []*Head
	Runs       []*WorkflowRun
	PRs        []*PullRequest
	Deliveries []*Delivery

	runs   map[int64]*WorkflowRun
	suites map[int64]*Suite
	checks map[int64]*CheckRun
	repos  map[string]int64
	// runLevel indexes the deliveries of a run's attempt by kind and action.
	runLevel map[runDelivery]*Delivery
	// jobIndex indexes the deliveries of a check run by kind and action, built once on first use.
	jobOnce  sync.Once
	jobIndex map[jobKey]*Delivery
}

type runDelivery struct {
	run     int64
	attempt int
	kind    string
	action  string
}

// The id ranges of the run's objects, above every seeded row's (seed.go).
const (
	checkRunBase = 30_000_000_000
	suiteBase    = 40_000_000_000
	runBase      = 50_000_000_000
)

// NewWorld is a world of cfg's repositories that holds no head yet: what the stand-in answers
// from before the run's traffic starts.
func NewWorld(cfg Config) *World {
	w := &World{Config: cfg, runs: map[int64]*WorkflowRun{}, suites: map[int64]*Suite{}, checks: map[int64]*CheckRun{},
		repos: map[string]int64{}, runLevel: map[runDelivery]*Delivery{}}
	for i := range cfg.Repos {
		w.repos[fmt.Sprintf("%s/repo-%02d", cfg.Owner, i)] = int64(1000 + i)
	}
	return w
}

// Generate is the world of cfg from shapes: heads arrive at the busiest hour's rate times each
// phase's scale, each the busiest hour's runs of a head picked at random, with its jobs kept at the
// share that gives the rates file's check runs; then re-runs, and the withheld deliveries.
func Generate(shapes *Shapes, cfg Config) *World {
	rng := rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x9e3779b97f4a7c15))
	w := NewWorld(cfg)
	repos := slices.Sorted(maps.Keys(w.repos))
	hourRuns, hourJobs := shapes.runsAndJobs()
	runsPerHour := rateWorkflowRuns / 3 / (1 + shareReRun)
	headsPerHour := float64(len(shapes.Heads)) * runsPerHour / float64(hourRuns)
	keep := rateCheckRuns / 2 / (runsPerHour * float64(hourJobs) / float64(hourRuns) * (1 + shareReRun))
	between := func(lo, hi time.Duration) time.Duration { return lo + time.Duration(rng.Int64N(int64(hi-lo))) }

	nextCheck, nextSuite, nextRun := int64(checkRunBase), int64(suiteBase), int64(runBase)
	openPRs := map[string][]*PullRequest{}
	prNumbers := map[string]int{}
	t, phaseStart := cfg.Start, cfg.Start
	for _, phase := range cfg.Phases {
		end := phaseStart.Add(phase.Duration)
		rate := headsPerHour * phase.Scale / time.Hour.Seconds()
		for {
			t = t.Add(time.Duration(rng.ExpFloat64() / rate * float64(time.Second)))
			if !t.Before(end) {
				t = end
				break
			}
			shape := shapes.Heads[rng.IntN(len(shapes.Heads))]
			h := &Head{ID: len(w.Heads), Repo: repos[rng.IntN(len(repos))], Kind: shape.Kind, PushToo: shape.PushToo, At: t.Truncate(time.Second)}
			sum := sha1.Sum([]byte(fmt.Sprintf("ci-repair-sim %d head %d", cfg.Seed, h.ID)))
			h.SHA = hex.EncodeToString(sum[:])
			w.Heads = append(w.Heads, h)
			if h.Kind == HeadPullRequest {
				w.pullRequestHead(rng, h, openPRs, prNumbers, between)
			}
			for i, rs := range shape.Runs {
				run := &WorkflowRun{ID: nextRun, Number: int(nextRun - runBase + 1), Head: h, Event: rs.Event, Default: rs.Default, Workflow: i}
				nextRun++
				run.Suite = &Suite{ID: nextSuite, Run: run}
				nextSuite++
				switch {
				case rs.Default:
					run.Branch = "main"
				case rs.Event == "merge_group":
					run.Branch = fmt.Sprintf("gh-readonly-queue/main/pr-%d-%s", h.ID, h.SHA[:8])
				case h.PR != nil:
					run.Branch = fmt.Sprintf("pr-%d", h.PR.Number)
				default:
					run.Branch = fmt.Sprintf("branch-%d", h.ID)
				}
				first := &Attempt{N: 1, Start: h.At.Add(time.Duration(rs.At) * time.Second), Fed: true, Run: run}
				for j, js := range rs.Jobs {
					if rng.Float64() >= keep {
						continue
					}
					first.Jobs = append(first.Jobs, newJob(&nextCheck, first, fmt.Sprintf("job-%d", j), first.Start, js))
				}
				if len(first.Jobs) == 0 {
					j := rng.IntN(len(rs.Jobs))
					first.Jobs = append(first.Jobs, newJob(&nextCheck, first, fmt.Sprintf("job-%d", j), first.Start, rs.Jobs[j]))
				}
				first.finish(between(time.Second, 5*time.Second), between(time.Second, 5*time.Second))
				run.Attempts = []*Attempt{first}
				if rng.Float64() < shareReRun {
					w.reRun(rng, run, &nextCheck, between)
				}
				h.Runs = append(h.Runs, run)
				w.Runs = append(w.Runs, run)
				w.runs[run.ID] = run
				w.suites[run.Suite.ID] = run.Suite
				for _, a := range run.Attempts {
					for _, job := range a.Jobs {
						w.checks[job.ID] = job
					}
				}
			}
		}
		phaseStart = end
	}
	w.deliveries(rng)
	w.withhold(rng)
	slices.SortStableFunc(w.Deliveries, func(a, b *Delivery) int { return a.At.Compare(b.At) })
	for i, d := range w.Deliveries {
		d.Seq = i
	}
	return w
}

// pullRequestHead makes h a push to an open pull request of its repository (that pull request's
// previous head becomes a former head, and its merge, if one was planned, is dropped) or a new
// pull request, and plans its pull request's merge at shareMerge.
func (w *World) pullRequestHead(rng *rand.Rand, h *Head, open map[string][]*PullRequest, numbers map[string]int, between func(lo, hi time.Duration) time.Duration) {
	candidates := slices.DeleteFunc(open[h.Repo], func(p *PullRequest) bool { return !p.MergedAt.IsZero() && !p.MergedAt.After(h.At) })
	open[h.Repo] = candidates
	var pr *PullRequest
	if len(candidates) > 0 && rng.Float64() < sharePullRequestSync {
		pr = candidates[rng.IntN(len(candidates))]
	} else {
		numbers[h.Repo]++
		pr = &PullRequest{Repo: h.Repo, Number: 100000 + numbers[h.Repo]}
		open[h.Repo] = append(open[h.Repo], pr)
		w.PRs = append(w.PRs, pr)
	}
	pr.Heads = append(pr.Heads, h)
	pr.MergedAt = time.Time{}
	if rng.Float64() < shareMerge {
		pr.MergedAt = h.At.Add(between(20*time.Minute, 120*time.Minute))
	}
	h.PR = pr
}

// newJob is a check run of attempt a from its shape js, created js.Offset after start.
func newJob(next *int64, a *Attempt, name string, start time.Time, js JobShape) *CheckRun {
	created := start.Add(time.Duration(js.Offset) * time.Second)
	started := created.Add(time.Duration(js.Queue) * time.Second)
	completed := started.Add(time.Duration(js.Duration) * time.Second)
	job := &CheckRun{ID: *next, Name: name, Attempt: a, Created: created, Started: started, Completed: completed,
		StartedField: started, CompletedField: completed, Conclusion: js.Conclusion, Ran: js.Duration > 0}
	*next++
	return job
}

// finish sets the attempt's first start, end, completions and conclusion from its jobs: its suite
// completes suiteAfter its last job, its workflow run runAfter it.
func (a *Attempt) finish(suiteAfter, runAfter time.Duration) {
	a.FirstStart, a.End = a.Jobs[0].Started, a.Jobs[0].Completed
	a.Conclusion = "success"
	for _, job := range a.Jobs {
		if job.Started.Before(a.FirstStart) {
			a.FirstStart = job.Started
		}
		if job.Completed.After(a.End) {
			a.End = job.Completed
		}
		switch job.Conclusion {
		case "failure":
			a.Conclusion = "failure"
		case "cancelled":
			if a.Conclusion != "failure" {
				a.Conclusion = "cancelled"
			}
		}
	}
	if a.FirstStart.Before(a.Start) {
		a.FirstStart = a.Start
	}
	a.SuiteDoneAt, a.RunDoneAt = a.End.Add(suiteAfter), a.End.Add(runAfter)
}

// reRun gives run its second attempt, 2 to 30 minutes after attempt 1 ended: every job again
// (full), or only the failed and cancelled ones (else about half), the rest carried over as new
// check runs holding attempt 1's times and conclusion (partial); one in five with one job fewer.
func (w *World) reRun(rng *rand.Rand, run *WorkflowRun, next *int64, between func(lo, hi time.Duration) time.Duration) {
	first := run.Attempts[0]
	r := &ReRun{Partial: rng.Float64() < sharePartial, Fed: rng.Float64() < shareFed, OneFewer: rng.Float64() < shareOneFewer}
	switch u := rng.Float64(); {
	case u < shareLoseRun:
		r.Lose = KindWorkflowRun
	case u < shareLoseRun+shareLoseSuite:
		r.Lose = KindCheckSuite
	}
	jobs := first.Jobs
	if r.OneFewer && len(jobs) > 1 {
		jobs = jobs[:len(jobs)-1]
	} else {
		r.OneFewer = false
	}
	again := make([]bool, len(jobs))
	if r.Partial {
		any := false
		for i, job := range jobs {
			again[i] = job.Conclusion == "failure" || job.Conclusion == "cancelled"
			any = any || again[i]
		}
		if !any {
			for i := range jobs {
				again[i] = rng.Float64() < 0.5
				any = any || again[i]
			}
		}
		if !any {
			again[rng.IntN(len(jobs))] = true
		}
		if len(jobs) > 1 && !slices.Contains(again, false) {
			again[rng.IntN(len(jobs))] = false
		}
	} else {
		for i := range again {
			again[i] = true
		}
	}
	second := &Attempt{N: 2, Start: first.End.Add(between(2*time.Minute, 30*time.Minute)).Truncate(time.Second), Fed: r.Fed, Run: run}
	for i, j1 := range jobs {
		if !again[i] {
			copied := &CheckRun{ID: *next, Name: j1.Name, Attempt: second, Created: second.Start.Add(time.Second),
				Started: second.Start.Add(time.Second), Completed: second.Start.Add(2 * time.Second),
				StartedField: j1.StartedField, CompletedField: j1.CompletedField, Conclusion: j1.Conclusion, CarriedFrom: j1}
			*next++
			second.Jobs = append(second.Jobs, copied)
			continue
		}
		offset := j1.Created.Sub(first.Start)
		job := &CheckRun{ID: *next, Name: j1.Name, Attempt: second, Conclusion: j1.Conclusion, Ran: j1.Ran}
		*next++
		job.Created = second.Start.Add(offset)
		job.Started = job.Created.Add(j1.Started.Sub(j1.Created))
		job.Completed = job.Started.Add(j1.Completed.Sub(j1.Started))
		job.StartedField, job.CompletedField = job.Started, job.Completed
		if job.Conclusion == "failure" && rng.Float64() < 0.5 {
			job.Conclusion = "success"
		}
		second.Jobs = append(second.Jobs, job)
	}
	second.finish(between(time.Second, 5*time.Second), between(time.Second, 5*time.Second))
	run.Attempts = append(run.Attempts, second)
	run.ReRun = r
}

// deliveries makes every delivery of the world: for each attempt its workflow_run requested, in
// progress and completed; for attempt 1 at shareSuiteRequest its check_suite requested; for each
// job its check_run created and completed, and, where the attempt is fed, its workflow_job queued,
// in progress (a job that ran) and completed (a carried-over run completed alone); and the
// attempt's check_suite completed. Each arrives at the moment it describes, but the completions
// Step 0b pairs arrive a drawn skew apart (apart, completions).
func (w *World) deliveries(rng *rand.Rand) {
	add := func(at time.Time, kind, action string, run *WorkflowRun, attempt int, job *CheckRun) *Delivery {
		d := &Delivery{At: at, Kind: kind, Action: action, Head: run.Head, Run: run, Attempt: attempt, Job: job}
		w.Deliveries = append(w.Deliveries, d)
		if job == nil {
			w.runLevel[runDelivery{run.ID, attempt, kind, action}] = d
		}
		return d
	}
	for _, run := range w.Runs {
		for _, a := range run.Attempts {
			add(a.Start, KindWorkflowRun, "requested", run, a.N, nil)
			if a.N == 1 && rng.Float64() < shareSuiteRequest {
				add(a.Start, KindCheckSuite, "requested", run, a.N, nil)
			}
			add(a.FirstStart, KindWorkflowRun, "in_progress", run, a.N, nil)
			var last, lastJob *Delivery
			for _, job := range a.Jobs {
				add(job.Created, KindCheckRun, "created", run, a.N, job)
				done := add(job.Completed, KindCheckRun, "completed", run, a.N, job)
				var jobDone *Delivery
				if a.Fed {
					if job.CarriedFrom == nil {
						add(job.Created, KindWorkflowJob, "queued", run, a.N, job)
						if job.Ran {
							add(job.Started, KindWorkflowJob, "in_progress", run, a.N, job)
						}
					}
					jobDone = add(job.Completed, KindWorkflowJob, "completed", run, a.N, job)
					apart(rng, jobDone, done)
				}
				if last == nil || done.At.After(last.At) {
					last, lastJob = done, jobDone
				}
			}
			suite := add(a.SuiteDoneAt, KindCheckSuite, "completed", run, a.N, nil)
			runDone := add(a.RunDoneAt, KindWorkflowRun, "completed", run, a.N, nil)
			completions(rng, last, lastJob, suite, runDone)
		}
	}
}

// skew is a skew drawn uniformly from 0 to skewMax.
func skew(rng *rand.Rand) time.Duration { return time.Duration(rng.Int64N(int64(skewMax) + 1)) }

// apart makes a and b, two deliveries of one moment (Step 0b's pair of a job's workflow_job and
// check_run completions), arrive a skew apart, either first, half each.
func apart(rng *rand.Rand, a, b *Delivery) {
	s := skew(rng)
	if rng.Float64() < 0.5 {
		b.At = a.At.Add(s)
	} else {
		a.At = b.At.Add(s)
	}
}

// completions sets when an attempt's suite and workflow-run completions arrive, from last, its
// check_run completed that arrives last, and lastJob, that run's workflow_job completed (nil where
// the attempt sends none). The suite's arrives a skew after last or a skew before it, half each
// (Step 0b's pair of a suite's completion and its last check run's). The workflow run's arrives a
// skew from the suite's on the same side as last (the pair of a workflow run's completion and its
// suite's), so no check run arrives more than skewMax after either completion, the proofs need 1
// waits G after. Where that puts a completion before the moment it describes, all four arrive later
// by the same time, which keeps each skew.
func completions(rng *rand.Rand, last, lastJob, suite, runDone *Delivery) {
	toSuite, toRun := skew(rng), skew(rng)
	if rng.Float64() < 0.5 {
		suite.At = last.At.Add(toSuite)
		runDone.At = suite.At.Add(-toRun)
	} else {
		suite.At = last.At.Add(-toSuite)
		runDone.At = suite.At.Add(toRun)
	}
	late := max(suite.EventAt().Sub(suite.At), runDone.EventAt().Sub(runDone.At), 0)
	for _, d := range [...]*Delivery{last, lastJob, suite, runDone} {
		if d != nil {
			d.At = d.At.Add(late)
		}
	}
}

// SkewSummary is the skew the run drew between related deliveries: the largest it allows, and each
// of Step 0b's pairs as drawn.
type SkewSummary struct {
	MaxSeconds float64
	Pairs      []PairSkew
}

// PairSkew is one of Step 0b's pairs as the world drew it: its two deliveries, how many pairs, how
// many arrived with B first, and the skew's p50, p99 and largest in seconds.
type PairSkew struct {
	A, B                               string
	Pairs, BFirst                      int
	P50Seconds, P99Seconds, MaxSeconds float64
}

// skewSummary reads each of skewPairs' skews, B's arrival less A's, from the world's deliveries.
func (w *World) skewSummary() SkewSummary {
	var skews [len(skewPairs)][]time.Duration
	for _, run := range w.Runs {
		for _, a := range run.Attempts {
			var last *Delivery
			for _, job := range a.Jobs {
				done := w.checkDelivery(job, "completed")
				if last == nil || done.At.After(last.At) {
					last = done
				}
				if jobDone := w.jobDelivery(job, "completed"); jobDone != nil {
					skews[0] = append(skews[0], done.At.Sub(jobDone.At))
				}
			}
			suite := w.runDeliveryOf(run, a.N, KindCheckSuite, "completed")
			skews[1] = append(skews[1], last.At.Sub(suite.At))
			skews[2] = append(skews[2], suite.At.Sub(w.runDeliveryOf(run, a.N, KindWorkflowRun, "completed").At))
		}
	}
	s := SkewSummary{MaxSeconds: skewMax.Seconds()}
	for i, pair := range skewPairs {
		p := PairSkew{A: pair.A, B: pair.B, Pairs: len(skews[i])}
		for j, d := range skews[i] {
			if d < 0 {
				p.BFirst++
				skews[i][j] = -d
			}
		}
		slices.Sort(skews[i])
		if n := len(skews[i]); n > 0 {
			p.P50Seconds, p.P99Seconds, p.MaxSeconds = skews[i][(n-1)/2].Seconds(), skews[i][(n-1)*99/100].Seconds(), skews[i][n-1].Seconds()
		}
		s.Pairs = append(s.Pairs, p)
	}
	return s
}

// withhold marks the withheld deliveries, each with its reason: first the quiet heads (c, and e's
// merge-group and push heads), then (b) and (d), then (a), then (e)'s workflow_run completions
// whose suite's completion is delivered.
func (w *World) withhold(rng *rand.Rand) {
	for _, h := range w.Heads {
		switch {
		case rng.Float64() < shareC:
			h.Quiet = ReasonC
		case (h.Kind == HeadMergeGroup || h.Kind == HeadPush) && rng.Float64() < shareEQuiet:
			h.Quiet = ReasonE
		default:
			continue
		}
		h.Cut = h.Runs[0].Attempts[0].Jobs[0].Created
		for _, run := range h.Runs {
			for _, job := range run.Attempts[0].Jobs {
				if job.Created.Before(h.Cut) {
					h.Cut = job.Created
				}
			}
		}
	}
	for _, d := range w.Deliveries {
		if h := d.Head; h.Quiet != "" && d.At.After(h.Cut) {
			d.Withheld = h.Quiet
		}
	}
	mark := func(run *WorkflowRun, attempt int, kind, reason string) {
		if d := w.runLevel[runDelivery{run.ID, attempt, kind, "completed"}]; d != nil && d.Withheld == "" {
			d.Withheld = reason
		}
	}
	for _, run := range w.Runs {
		if rng.Float64() < shareB {
			run.LostTogether = true
			mark(run, 1, KindCheckSuite, ReasonB)
			mark(run, 1, KindWorkflowRun, ReasonB)
		}
		if run.ReRun != nil && run.ReRun.Lose != "" {
			mark(run, 2, run.ReRun.Lose, ReasonD)
		}
	}
	for _, d := range w.Deliveries {
		if d.Withheld != "" {
			continue
		}
		if d.Kind == KindCheckRun && (d.Action == "created" || d.Action == "completed") || d.Kind == KindCheckSuite && d.Action == "completed" {
			if rng.Float64() < shareA {
				d.Withheld = ReasonA
			}
		}
	}
	for _, d := range w.Deliveries {
		if d.Withheld == "" && d.Kind == KindWorkflowRun && d.Action == "completed" &&
			w.delivered(d.Run, d.Attempt, KindCheckSuite, "completed") && rng.Float64() < shareE {
			d.Withheld = ReasonE
		}
	}
}

// delivered says whether the run's attempt's run-level delivery of kind and action is made and not
// withheld.
func (w *World) delivered(run *WorkflowRun, attempt int, kind, action string) bool {
	d := w.runLevel[runDelivery{run.ID, attempt, kind, action}]
	return d != nil && d.Withheld == ""
}

// runDeliveryOf is the run-level delivery of run's attempt of kind and action, nil where none.
func (w *World) runDeliveryOf(run *WorkflowRun, attempt int, kind, action string) *Delivery {
	return w.runLevel[runDelivery{run.ID, attempt, kind, action}]
}

// SuiteState is a suite as GitHub answers it at a moment.
type SuiteState struct {
	Attempt     *Attempt
	Status      string
	Conclusion  string
	LatestCount int
	UpdatedAt   time.Time
}

// SuiteAt is suite s at t: its newest attempt's state, and the runs of that attempt GitHub created
// by t. ok is false before its first attempt started.
func (w *World) SuiteAt(s *Suite, t time.Time) SuiteState {
	a := s.Run.AttemptAt(t)
	if a == nil {
		return SuiteState{}
	}
	state := SuiteState{Attempt: a, Status: "queued", UpdatedAt: a.Start}
	if !t.Before(a.FirstStart) {
		state.Status, state.UpdatedAt = "in_progress", a.FirstStart
	}
	if !t.Before(a.SuiteDoneAt) {
		state.Status, state.Conclusion, state.UpdatedAt = "completed", a.Conclusion, a.SuiteDoneAt
	}
	for _, job := range a.Jobs {
		if !job.Created.After(t) {
			state.LatestCount++
		}
	}
	return state
}

// AttemptAt is the run's newest attempt that started by t, nil before its first.
func (r *WorkflowRun) AttemptAt(t time.Time) *Attempt {
	var newest *Attempt
	for _, a := range r.Attempts {
		if !a.Start.After(t) {
			newest = a
		}
	}
	return newest
}

// RunStatusAt is the workflow-run status and conclusion of attempt a at t.
func (a *Attempt) RunStatusAt(t time.Time) (status, conclusion string) {
	switch {
	case !t.Before(a.RunDoneAt):
		return "completed", a.Conclusion
	case !t.Before(a.FirstStart):
		return "in_progress", ""
	}
	return "queued", ""
}

// StatusAt is the check run's status and conclusion at t; ok is false before GitHub created it.
func (c *CheckRun) StatusAt(t time.Time) (status, conclusion string, ok bool) {
	switch {
	case t.Before(c.Created):
		return "", "", false
	case !t.Before(c.Completed):
		return "completed", c.Conclusion, true
	case !t.Before(c.Started):
		return "in_progress", "", true
	}
	return "queued", "", true
}

// RepoID is the repository id of repo, 0 for one the run does not hold.
func (w *World) RepoID(repo string) int64 { return w.repos[repo] }

// Run, SuiteByID and Check look an object up by its id.
func (w *World) Run(id int64) *WorkflowRun { return w.runs[id] }
func (w *World) SuiteByID(id int64) *Suite { return w.suites[id] }
func (w *World) Check(id int64) *CheckRun  { return w.checks[id] }
func (w *World) Repos() map[string]int64   { return w.repos }
func formatID(id int64) string             { return strconv.FormatInt(id, 10) }
