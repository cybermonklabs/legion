// Package legiontest seeds one project's Legion history into a Dispatch database and answers
// what it wrote. The per-issue facts (dispatch://INFRA-2915) are counted over hundreds of issues
// at once, and a check of them can count nothing until a history that size exists. It is an
// ordinary package rather than a _test.go file, as store/storetest is, so every package whose
// tests need such a history can import it (Go cannot share test-only code across packages), and
// a command can write the same history through Write, as cybermonklabs/legion#3976's loader of
// its eval checks does.
//
// Write stores the rows a running Legion leaves behind: the project and its issues, an event of
// each role's session, the handoffs, and the observations of the phase, the slot, each role's
// claim and the waits the daemon recorded. It writes them with plain Exec, as every other Legion
// test seeder does, and it batches each table into one statement. A history of 200 issues is
// some thousands of rows, and a statement per row takes minutes against a real Postgres. Its
// events bypass events.Broker.Append, so a page that was open when they were written may not see
// them until it reloads; a reader of the tables, which every check of them is, sees them all.
//
// Fixture answers every key the history holds and which set each key belongs to, so a caller
// asserts against the names Write wrote and never reads the database back to learn them. Seed
// also logs one line naming the project, the counts and the window (Fixture.Summary), so a
// reader of a check's record can see which history the check ran over.
package legiontest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var askNamespace = uuid.MustParse("6f1b4b0e-2f1a-4a5f-9a3d-8c7c1f0b2d41")

var commentNamespace = uuid.MustParse("cd835789-4cf8-41e1-9b33-90c563970371")

var planNamespace = uuid.MustParse("4e45026c-8936-49c3-8af1-4b6b3b661afd")

var plannedSteps = []string{"implementer", "reviewer", "acceptance:owner"}

var checkedSteps = []string{"implementer", deploymentRole, "reviewer", "acceptance:owner"}

const (
	defaultProject = "LEGION"

	// DefaultTrees is how many trees a Spec that asks for no number writes. Each tree holds
	// issuesPerTree issues and five of them carry Legion phase work, so the default answers
	// facts for 210 issues, above the 200 the facts' own checks count.
	DefaultTrees = 42

	issuesPerTree = 6

	// FinishedPerTree is how many issues of one tree finish with Legion phase work, which are the
	// issues a Legion measure counts: the root and three of its children, since one child never
	// closes and the follow-up a person filed carries no phase work.
	FinishedPerTree = 4

	treeSpan = 60 * time.Hour

	slotCap = 4
)

const person = `{"kind":"user","id":"alice"}`

// Spec is the history Write writes: the project the issues belong to, how many trees of a root
// and its children it holds, and the moment the history ends. The caller gives its own Now, so
// the hours an open issue has run are the hours the caller's own computation measures. A zero
// field takes its default: the package's own project, DefaultTrees, and this moment.
//
// The other fields are off where zero, and a Spec that sets none of them writes the history every
// golden file of this change was recorded over, row for row. They shape the history a check of
// the eval registry's Legion measures reads (dispatch://INFRA-2916, k6 and k17), which needs a
// window before the project's first observation and one after it, finished issues that sat
// parked, merged pull requests and filings of every class.
type Spec struct {
	Project string
	Trees   int
	Now     time.Time

	Spacing           time.Duration
	Unobserved        int
	Queued            bool
	IssueOffset       int
	InBacklogOrIcebox bool
	Merged            bool
	Filings           bool
	AwaitingChildren  bool
	PlannedTree       bool
	DeploymentStep    bool
	CheckedTree       bool
	Coalesce          int
}

func (s Spec) spacing() time.Duration {
	if s.Spacing <= 0 {
		return time.Hour
	}
	return s.Spacing
}

// Fixture is what Write wrote, in the terms a caller asserts against.
type Fixture struct {
	Project               string
	Keys                  []string
	Roots                 []string
	PhaseWork             []string
	Open                  []string
	NoMeasuredWork        []string
	NoPhaseWork           []string
	Planned               []string
	Checked               []string
	SlotHours             map[string]float64
	From, To              time.Time
	Observations, Sampled int
}

// Summary is one line naming the history and its counts, which Seed logs and a command prints.
func (f Fixture) Summary() string {
	return fmt.Sprintf("seeded %s: %d issues, %d with Legion phase work, %d open, %d with no measured work, from %s to %s",
		f.Project, len(f.Keys), len(f.PhaseWork), len(f.Open), len(f.NoMeasuredWork),
		f.From.Format(time.RFC3339), f.To.Format(time.RFC3339))
}

// Seed writes one project's Legion history into the database (Write), fails the test if it
// cannot, logs one line naming what it wrote, and answers it.
func Seed(t testing.TB, pool *store.Pool, spec Spec) Fixture {
	t.Helper()
	fixture, err := Write(t.Context(), pool, spec)
	if err != nil {
		t.Fatalf("seed the Legion history: %v", err)
	}
	t.Log(fixture.Summary())
	return fixture
}

// Write writes the history spec names into pool's database and answers what it wrote. The
// project's row is written where the project has none and kept where it has one, so the history
// can join a project another history, or a person, made first.
func Write(ctx context.Context, pool *store.Pool, spec Spec) (Fixture, error) {
	run := build(spec)
	if err := run.write(ctx, pool); err != nil {
		return Fixture{}, err
	}
	return run.fixture, nil
}

func build(spec Spec) *seeding {
	if spec.Project == "" {
		spec.Project = defaultProject
	}
	if spec.Trees <= 0 {
		spec.Trees = DefaultTrees
	}
	if spec.Now.IsZero() {
		spec.Now = time.Now().UTC()
	}
	run := &seeding{
		spec:      spec,
		seq:       map[string]int32{},
		titles:    map[string]string{},
		phaseWork: map[string]bool{},
		fixture: Fixture{
			Project:   spec.Project,
			SlotHours: map[string]float64{},
			From:      spec.Now.Add(-(treeSpan + time.Duration(spec.Trees)*spec.spacing())),
			To:        spec.Now,
		},
	}
	for index := range spec.Trees {
		run.tree(index, noPlan)
	}
	index := spec.Trees
	if spec.PlannedTree {
		run.tree(index, plannedPlan)
		index++
	}
	if spec.CheckedTree {
		run.tree(index, checkedPlan)
	}
	run.keepObservations()
	return run
}

const (
	oneTreeTrees      = 7
	oneTreeUnobserved = 3
	oneTreeFirst      = 0
	oneTreeSeen       = 1
	oneTreeUnseen     = oneTreeTrees - oneTreeUnobserved
	oneTreePlanned    = oneTreeTrees
	oneTreeChecked    = oneTreeTrees + 1
)

// SeedOneTree writes the history the checks of main's pass and main's four reads of events run
// over (legionfacts' TestAPassWritesMainsFactsAndFilings, legion/metrics'
// TestEachFactsReadAnswersMainsRows): Seed's nine trees with every shape a Spec turns on, joined
// into one tree of at least 54 issues, so that a pass after an event on any issue of it computes
// every issue of it, and each read that pass sends answers all of them at once.
//
// The nine trees are Spec.Trees' seven, the oldest three of which the sampler never saw
// (Spec.Unobserved), then Spec.PlannedTree's and Spec.CheckedTree's, which it never saw either,
// with Spec.Filings, Queued, InBacklogOrIcebox, Merged, AwaitingChildren and DeploymentStep on and
// the history ending at now. Plain SQL then joins them as a person joins a project's trees by
// moving one under another: each later tree's root takes the first tree's root as its parent
// (issues.parent_key), and the root of each later tree the sampler saw also carries a `tree`
// observation naming the first root (legion.FieldTree), observed when the root was created, which
// the tree rule reads before the parent link (legion.TreeAbove). Each of the nine trees holds its
// root, its five children and the issue Spec.Filings files into it, so the one tree holds 63 issues;
// the two issues Spec.Filings files of each tree outside any tree stay outside it.
//
// It uses only what this package's Spec, Seed and plain SQL already had at cybermonklabs/legion's
// 6fe28d84, so the checks can record main's answers over the same history in a copy of that
// commit. It answers Seed's Fixture, whose Roots are the nine trees' roots in tree order: the
// first is the one tree's root, and every later one now hangs under it.
func SeedOneTree(t testing.TB, pool *store.Pool, now time.Time) Fixture {
	t.Helper()
	fixture := Seed(t, pool, Spec{
		Now: now, Trees: oneTreeTrees, Unobserved: oneTreeUnobserved,
		Queued: true, InBacklogOrIcebox: true, Merged: true, Filings: true, AwaitingChildren: true,
		DeploymentStep: true, PlannedTree: true, CheckedTree: true,
	})
	if err := joinTrees(t.Context(), pool, fixture); err != nil {
		t.Fatalf("join the trees of %s into one: %v", fixture.Project, err)
	}
	t.Logf("joined the %d trees of %s under %s", len(fixture.Roots), fixture.Project, fixture.Roots[0])
	return fixture
}

func joinTrees(ctx context.Context, pool *store.Pool, fixture Fixture) error {
	root, later := fixture.Roots[0], fixture.Roots[1:]
	if _, err := pool.Exec(ctx, `update issues set parent_key = $1 where key = any($2)`, root, later); err != nil {
		return fmt.Errorf("move the later roots under %s: %w", root, err)
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		legion.QueueLockObservations(batch)
		store.QueueExec(batch, "write the tree of the later roots the sampler saw", `
			insert into legion_observations (project, issue_key, field, value, observed_at)
			select project_key, key, $1, to_jsonb($2::text), created_at
			from issues
			where key = any($3)
				and exists (select from legion_observations seen where seen.issue_key = issues.key)`,
			legion.FieldTree, root, later)
		return tx.SendBatch(ctx, batch).Close()
	})
}

// OneTreeCases is what WriteOneTreeCases wrote over SeedOneTree's history: the issue an event
// drives a check's narrow pass by, and every issue a case wrote an event on.
type OneTreeCases struct {
	Child string
	Keys  []string
}

// WriteOneTreeCases writes the events of the cases writeOneTreeCases names over SeedOneTree's
// history fixture, as rows the history's own events are not: each is a row one of the four reads
// of events that main's pass sends answers, or a row it must not answer, of a shape the history
// does not hold. Each goes in at its issue's next seq, with the fields Write gives an event of its
// kind (eventPayload), through insertEvents, in one transaction that also moves each issue's
// last_seq to its last event's seq. It uses only what this package and plain SQL had at
// cybermonklabs/legion's 6fe28d84, as SeedOneTree does, and it answers what it wrote.
func WriteOneTreeCases(t testing.TB, pool *store.Pool, fixture Fixture) OneTreeCases {
	t.Helper()
	cases, err := writeOneTreeCases(t.Context(), pool, fixture)
	if err != nil {
		t.Fatalf("write the cases of the one tree of %s: %v", fixture.Project, err)
	}
	t.Logf("wrote the cases of the one tree of %s on %v", fixture.Project, cases.Keys)
	return cases
}

func writeOneTreeCases(ctx context.Context, pool *store.Pool, fixture Fixture) (OneTreeCases, error) {
	if len(fixture.Roots) != oneTreeChecked+1 {
		return OneTreeCases{}, fmt.Errorf("the history holds %d trees, and SeedOneTree's holds %d", len(fixture.Roots), oneTreeChecked+1)
	}
	s := &seeding{spec: Spec{Project: fixture.Project}, seq: map[string]int32{}, titles: map[string]string{}}
	opened := map[string]time.Time{}
	rows, err := pool.Query(ctx, `select key, title, last_seq, created_at from issues where project_key = $1`, fixture.Project)
	if err != nil {
		return OneTreeCases{}, fmt.Errorf("read the issues of %s: %w", fixture.Project, err)
	}
	for rows.Next() {
		var key, title string
		var last int32
		var created time.Time
		if err := rows.Scan(&key, &title, &last, &created); err != nil {
			rows.Close()
			return OneTreeCases{}, fmt.Errorf("read an issue of %s: %w", fixture.Project, err)
		}
		s.seq[key], s.titles[key], opened[key] = last, title, created
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return OneTreeCases{}, fmt.Errorf("read the issues of %s: %w", fixture.Project, err)
	}
	tree := func(index int) ([]string, func(hours float64) time.Time) {
		root := fixture.Roots[index]
		first := slices.Index(fixture.Keys, root)
		return fixture.Keys[first : first+issuesPerTree], func(hours float64) time.Time {
			return opened[root].Add(time.Duration(hours * float64(time.Hour)))
		}
	}
	const implemented, reviewed, open = 1, 2, 3
	first, _ := tree(oneTreeFirst)
	cases := OneTreeCases{Child: first[open]}

	issues, at := tree(oneTreeSeen)
	again := issues[implemented]
	s.event(again, "comment.created", SessionActor("implementer", again), `{}`, at(8))

	issues, at = tree(oneTreeUnseen)
	renamedFrom, renamedTo := issues[implemented], issues[open]
	renamed := sessionID("tester", renamedFrom)
	s.event(renamedTo, "comment.created", titledSession(renamed, "Legion tester · "+renamedTo), `{}`, at(38))

	issues, at = tree(oneTreeUnseen + 1)
	handedBack := issues[reviewed]
	ask := fmt.Sprintf(`{"id":%q}`, uuid.NewSHA1(askNamespace, []byte(handedBack+"/handed back")).String())
	reviewer := SessionActor("reviewer", handedBack)
	s.event(handedBack, "ask.opened", reviewer, ask, at(31.25))
	s.event(handedBack, "ask.answered", person, ask, at(31.5))
	s.event(handedBack, "ask.handed_back", reviewer, ask, at(32))
	s.event(handedBack, "ask.resolved", reviewer, ask, at(32.5))

	issues, at = tree(oneTreeUnseen + 2)
	pullRequestClosed := issues[open]
	s.event(pullRequestClosed, "issue.pull_request_closed", `{"kind":"system","id":"pull-request-close"}`,
		fmt.Sprintf(`{"repo":"acme/%s","number":1,"url":"https://github.com/acme/%s/pull/1","rule":"backlog","status":"backlog","since":%q}`,
			strings.ToLower(fixture.Project), strings.ToLower(fixture.Project), at(20).UTC().Format(time.RFC3339)), at(22))
	earlier := issues[implemented]
	s.event(earlier, "comment.created", SessionActor("implementer", earlier), `{}`, at(3.5))

	issues, at = tree(oneTreePlanned)
	claimed := issues[reviewed]
	claimer := SessionActor("reviewer", claimed)
	s.event(claimed, "issue.claimed", claimer, `{"status":"needs_review","reason":"claimed"}`, at(26.25))
	s.event(claimed, "issue.released", claimer, `{"status":"needs_review","reason":"released"}`, at(33))

	issues, at = tree(oneTreeChecked)
	daemon, daemonSession := issues[open], ciphertoken.LegionDaemonSessionPrefix+fixture.Project
	s.event(daemon, "issue.updated", fmt.Sprintf(`{"kind":"session","id":%q}`, daemonSession),
		`{"status":"in_progress"}`, at(12.5))

	cases.Keys = slices.Compact(slices.Sorted(slices.Values(s.rows.eventIssues)))
	lastSeqs := make([]int32, len(cases.Keys))
	for index, key := range cases.Keys {
		lastSeqs[index] = s.seq[key]
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := insertEvents(ctx, tx, s.rows.eventRows); err != nil {
			return fmt.Errorf("write the events: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			update issues set last_seq = seeded.last_seq
			from unnest($1::text[], $2::int[]) as seeded(key, last_seq)
			where issues.key = seeded.key`, cases.Keys, lastSeqs); err != nil {
			return fmt.Errorf("move the issues' last_seq: %w", err)
		}
		return nil
	}); err != nil {
		return OneTreeCases{}, err
	}
	return cases, nil
}

type seeding struct {
	spec      Spec
	fixture   Fixture
	rows      rows
	seq       map[string]int32
	titles    map[string]string
	phaseWork map[string]bool
	observed  bool
	plan      treePlan
}

type treePlan int

const (
	noPlan treePlan = iota
	plannedPlan
	checkedPlan
)

type rows struct {
	issueKeys       []string
	issueNumbers    []int32
	issueTitles     []string
	issueStatuses   []string
	issueRanks      []string
	issuePriorities []int16
	issueParents    []*string
	issueOpened     []time.Time
	issueClosed     []*time.Time

	eventRows

	handoffIssues  []string
	handoffPhases  []string
	handoffAuthors []string
	handoffAt      []time.Time

	observeIssues []string
	observeFields []string
	observeValues []string
	observeAt     []time.Time

	prRepos   []string
	prNumbers []int32
	prTitles  []string
	prURLs    []string
	prIssues  []string
	prCreated []time.Time
	prMerged  []time.Time

	planIssues []string
	planAt     []time.Time
	planSteps  [][]string

	runIssues  []string
	runStarted []time.Time
	runEnded   []time.Time
}

type eventRows struct {
	eventIssues   []string
	eventSeqs     []int32
	eventTypes    []string
	eventActors   []string
	eventPayloads []string
	eventAt       []time.Time
}

// SessionActor is the actor JSON of a Legion role's session working issue, carrying the title
// Dispatch learns the session by. Every reader of the phase-work rule resolves a session's newest
// title (delivery.ResolveSessionTitles) from the session's own events, whose insert records it
// (migration 20261117100015's trigger, which fires for this package's bare inserts too), so the
// title belongs on the actor of each event it writes.
func SessionActor(role, issue string) string {
	return titledSession(sessionID(role, issue), "Legion "+role+" · "+issue)
}

func sessionID(role, issue string) string {
	return "s-" + role + "-" + issue
}

func titledSession(id, title string) string {
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, id, title)
}

type phaseMark struct {
	hour  float64
	phase string
}

func (s *seeding) tree(index int, plan treePlan) {
	start := s.spec.Now.Add(-(treeSpan + time.Duration(index)*s.spec.spacing()))
	at := func(hours float64) time.Time {
		return start.Add(time.Duration(hours * float64(time.Hour)))
	}
	if start.Before(s.fixture.From) {
		s.fixture.From = start
	}
	number, extra := s.numbers(index)
	s.observed = index < s.spec.Trees-s.spec.Unobserved
	s.plan = plan

	root := s.issue(number, "A Legion root", "", 1, at(0), new(at(56)))
	s.fixture.Roots = append(s.fixture.Roots, root)
	s.event(root, "issue.created", person, `{"status":"triage"}`, at(0))
	s.handOver(root, person, at(1))
	s.roleEvent(root, "architect", "comment.created", `{"status":"in_progress"}`, at(1))
	s.ran(root, at(1))
	s.roleEvent(root, "planner", "comment.created", `{}`, at(6))
	s.handoff(root, "plan", "planner", at(8))
	s.ask(root, "architect", at(30), at(34))
	s.roleEvent(root, "merger", "issue.closed", `{"status":"done"}`, at(56))
	if s.spec.Merged {
		s.pullRequest(root, number, at(1), at(55))
	}
	admitted := 1.0
	if s.spec.Queued {
		admitted = 0
	}
	if s.spec.Queued && index%2 == 1 {
		s.slot(root, index%slotCap, at(1), at(3))
		s.slot(root, index%slotCap, at(4), at(50))
	} else {
		s.slot(root, index%slotCap, at(1), at(50))
	}
	s.claim(root, "architect", at(1), at(6))
	s.claim(root, "planner", at(6), at(8))
	rootPhases := []phaseMark{
		{admitted, legion.PhaseAdmitted},
		{6, legion.PhasePlanning},
		{20, legion.PhaseAccepting},
		{30, legion.PhaseAwaitingPerson},
		{34, legion.PhaseAccepting},
	}
	if s.spec.AwaitingChildren {
		rootPhases = append(rootPhases,
			phaseMark{40, legion.PhaseAwaitingChildren},
			phaseMark{48, legion.PhaseAccepting},
		)
	}
	rootPhases = append(rootPhases, phaseMark{50, legion.PhaseAwaitingMerge})
	s.phases(root, at, append(rootPhases,
		phaseMark{56, legion.PhaseDone},
	))
	s.waiting(root, "gate", at(30), at(34))

	implemented := s.issue(number+1, "An implemented child", root, 2, at(2), new(at(24)))
	s.event(implemented, "issue.created", SessionActor("architect", root), filing(root), at(2))
	s.handOver(implemented, SessionActor("architect", root), at(3))
	s.roleEvent(implemented, "implementer", "comment.created", `{"status":"in_progress"}`, at(4))
	s.ran(implemented, at(4))
	s.handoff(implemented, "implement", "implementer", at(12))
	s.checkerRan(implemented, at(12), at(13))
	icebox := s.spec.InBacklogOrIcebox && index%2 == 0
	if icebox {
		s.event(implemented, "issue.updated", person, `{"status":"icebox"}`, at(12))
		s.event(implemented, "issue.updated", person, `{"status":"in_progress"}`, at(14))
	}
	s.roleEvent(implemented, "tester", "comment.created", `{}`, at(14))
	s.handoff(implemented, "test", "tester", at(15))
	if s.spec.DeploymentStep {
		s.roleEvent(implemented, deploymentRole, "comment.created", `{}`, at(22))
	}
	s.roleEvent(implemented, "merger", "issue.closed", `{"status":"done"}`, at(24))
	if s.spec.Merged {
		s.pullRequest(implemented, number+1, at(4), at(23))
	}
	s.slot(implemented, slotCap+index%slotCap, at(4), at(24))
	s.claim(implemented, "implementer", at(4), at(12))
	s.claim(implemented, "tester", at(14), at(15))
	implementedPhases := []phaseMark{{4, legion.PhaseImplementing}}
	if icebox {
		implementedPhases = append(implementedPhases, phaseMark{12, legion.PhaseHeld})
	}
	implementedPhases = append(implementedPhases,
		phaseMark{14, legion.PhaseTesting},
		phaseMark{16, legion.PhaseReviewing},
		phaseMark{18, legion.PhaseImplementing},
		phaseMark{20, legion.PhaseReviewing},
	)
	if s.spec.DeploymentStep {
		implementedPhases = append(implementedPhases, phaseMark{22, legion.PhaseStep})
		s.claim(implemented, deploymentRole, at(22), at(24))
		s.stepRole(implemented, deploymentRole, at(22), at(24))
	}
	s.phases(implemented, at, append(implementedPhases, phaseMark{24, legion.PhaseDone}))

	reviewed := s.issue(number+2, "A reviewed child", root, 2, at(5), new(at(40)))
	s.event(reviewed, "issue.created", SessionActor("architect", root), filing(root), at(5))
	s.handOver(reviewed, SessionActor("architect", root), at(6))
	s.roleEvent(reviewed, "implementer", "comment.created", `{"status":"in_progress"}`, at(10))
	s.ran(reviewed, at(10))
	backlog := s.spec.InBacklogOrIcebox && index%2 == 1
	if backlog {
		s.event(reviewed, "issue.updated", SessionActor("architect", root), `{"status":"backlog"}`, at(16))
		s.event(reviewed, "issue.updated", SessionActor("architect", root), `{"status":"in_progress"}`, at(19))
	}
	s.roleEvent(reviewed, "reviewer", "comment.created", `{"status":"needs_review"}`, at(26))
	s.ask(reviewed, "reviewer", at(28), at(31))
	s.handoff(reviewed, "review", "reviewer", at(33))
	s.roleEvent(reviewed, "merger", "comment.created", `{}`, at(34))
	s.event(reviewed, "issue.closed", SessionActor("merger", reviewed), `{"status":"done"}`, at(40))
	if s.spec.Merged {
		s.pullRequest(reviewed, number+2, at(10), at(39))
	}
	s.claim(reviewed, "implementer", at(10), at(26))
	s.claim(reviewed, "reviewer", at(26), at(33))
	s.claim(reviewed, "merger", at(34), at(38))
	reviewedPhases := []phaseMark{{10, legion.PhaseImplementing}}
	if backlog {
		reviewedPhases = append(reviewedPhases, phaseMark{16, legion.PhaseHeld}, phaseMark{19, legion.PhaseImplementing})
	}
	s.phases(reviewed, at, append(reviewedPhases,
		phaseMark{26, legion.PhaseReviewing},
		phaseMark{28, legion.PhaseAwaitingPerson},
		phaseMark{31, legion.PhaseAccepting},
		phaseMark{34, legion.PhaseRetro},
		phaseMark{36, legion.PhaseMerging},
		phaseMark{40, legion.PhaseDone},
	))
	s.waiting(reviewed, "ask", at(28), at(31))

	open := s.issue(number+3, "An open child", root, 2, at(8), nil)
	s.fixture.Open = append(s.fixture.Open, open)
	s.event(open, "issue.created", SessionActor("architect", root), filing(root), at(8))
	s.handOver(open, SessionActor("architect", root), at(9))
	s.roleEvent(open, "implementer", "comment.created", `{"status":"in_progress"}`, at(12))
	s.ran(open, at(12))
	s.event(open, "issue.updated", person, `{"status":"backlog"}`, at(20))
	s.event(open, "issue.updated", person, `{"status":"in_progress"}`, at(26))
	s.claim(open, "implementer", at(12), at(20))
	s.claim(open, "tester", at(38), at(44))
	s.phases(open, at, []phaseMark{
		{12, legion.PhaseImplementing},
		{20, legion.PhaseHeld},
		{26, legion.PhaseImplementing},
		{38, legion.PhaseTesting},
		{44, legion.PhaseHeld},
	})

	instant := s.issue(number+4, "A child that closed where it opened", root, 3, at(46), new(at(46)))
	s.fixture.NoMeasuredWork = append(s.fixture.NoMeasuredWork, instant)
	s.event(instant, "issue.created", person, `{"status":"triage"}`, at(46))
	s.handOver(instant, person, at(46))
	s.handoff(instant, "implement", "implementer", at(46))
	s.ran(instant, at(46))
	s.event(instant, "issue.closed", person, `{"status":"done"}`, at(46))

	untouched := s.issue(number+5, "A follow-up nobody worked", root, 3, at(48), new(at(52)))
	s.fixture.NoPhaseWork = append(s.fixture.NoPhaseWork, untouched)
	s.event(untouched, "issue.created", person, `{"status":"triage"}`, at(48))
	s.event(untouched, "issue.closed", person, `{"status":"done"}`, at(52))

	if s.spec.Filings {
		later := s.issue(extra, "A follow-up the implementer filed", implemented, 3, at(10), new(at(11)))
		s.event(later, "issue.created", SessionActor("implementer", implemented),
			fmt.Sprintf(`{"status":"triage","parent":%q,"ancestors":[%q,%q]}`, implemented, implemented, root), at(10))
		s.event(later, "issue.closed", person, `{"status":"done"}`, at(11))
		outside := s.issue(extra+1, "An issue the reviewer filed outside the tree", "", 3, at(30), new(at(31)))
		s.event(outside, "issue.created", SessionActor("reviewer", reviewed), `{"status":"triage"}`, at(30))
		s.event(outside, "issue.closed", person, `{"status":"done"}`, at(31))
		controlled := s.issue(extra+2, "An issue the controller filed", "", 3, at(48), new(at(49)))
		s.event(controlled, "issue.created", controller(s.spec.Project), `{"status":"triage"}`, at(48))
		s.event(controlled, "issue.closed", person, `{"status":"done"}`, at(49))
		s.fixture.NoPhaseWork = append(s.fixture.NoPhaseWork, later, outside, controlled)
	}
}

const filingsPerTree = 3

func (s *seeding) numbers(index int) (tree, filed int) {
	after := s.spec.IssueOffset + s.spec.Trees*issuesPerTree
	if index < s.spec.Trees {
		return s.spec.IssueOffset + index*issuesPerTree + 1, after + index*filingsPerTree + 1
	}
	numbered := issuesPerTree
	if s.spec.Filings {
		after += s.spec.Trees * filingsPerTree
		numbered += filingsPerTree
	}
	after += (index - s.spec.Trees) * numbered
	return after + 1, after + issuesPerTree + 1
}

func controller(project string) string {
	return fmt.Sprintf(`{"kind":"session","id":"s-controller-%s","origin":{"session_title":%q}}`, project, "Legion controller · "+project)
}

func (s *seeding) pullRequest(issue string, number int, opened, merged time.Time) {
	repo := "acme/" + strings.ToLower(s.spec.Project)
	s.rows.prRepos = append(s.rows.prRepos, repo)
	s.rows.prNumbers = append(s.rows.prNumbers, int32(number))
	s.rows.prTitles = append(s.rows.prTitles, "The work of "+issue)
	s.rows.prURLs = append(s.rows.prURLs, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))
	s.rows.prIssues = append(s.rows.prIssues, issue)
	s.rows.prCreated = append(s.rows.prCreated, opened)
	s.rows.prMerged = append(s.rows.prMerged, merged)
}

func filing(root string) string {
	return fmt.Sprintf(`{"status":"triage","parent":%q,"ancestors":[%q]}`, root, root)
}

func (s *seeding) issue(number int, title, parent string, priority int16, opened time.Time, closed *time.Time) string {
	key := fmt.Sprintf("%s-%d", s.spec.Project, number)
	status := "in_progress"
	if closed != nil {
		status = "done"
	}
	var parentKey *string
	if parent != "" {
		parentKey = &parent
	}
	s.rows.issueKeys = append(s.rows.issueKeys, key)
	s.rows.issueNumbers = append(s.rows.issueNumbers, int32(number))
	s.rows.issueTitles = append(s.rows.issueTitles, title)
	s.titles[key] = title
	s.rows.issueStatuses = append(s.rows.issueStatuses, status)
	s.rows.issueRanks = append(s.rows.issueRanks, fmt.Sprintf("%08d", number))
	s.rows.issuePriorities = append(s.rows.issuePriorities, priority)
	s.rows.issueParents = append(s.rows.issueParents, parentKey)
	s.rows.issueOpened = append(s.rows.issueOpened, opened)
	s.rows.issueClosed = append(s.rows.issueClosed, closed)
	s.fixture.Keys = append(s.fixture.Keys, key)
	return key
}

func (s *seeding) event(issue, kind, actor, payload string, at time.Time) {
	s.seq[issue]++
	s.rows.eventIssues = append(s.rows.eventIssues, issue)
	s.rows.eventSeqs = append(s.rows.eventSeqs, s.seq[issue])
	s.rows.eventTypes = append(s.rows.eventTypes, kind)
	s.rows.eventActors = append(s.rows.eventActors, actor)
	s.rows.eventPayloads = append(s.rows.eventPayloads, s.eventPayload(issue, kind, s.seq[issue], payload))
	s.rows.eventAt = append(s.rows.eventAt, at)
}

func (s *seeding) eventPayload(issue, kind string, seq int32, fields string) string {
	var carried string
	switch {
	case strings.HasPrefix(kind, "issue."):
		carried = fmt.Sprintf(`"key":%q,"title":%q`, issue, s.titles[issue])
	case strings.HasPrefix(kind, "comment."):
		carried = fmt.Sprintf(`"id":%q,"issue_key":%q,"body":"Comment %d of this issue"`, CommentID(issue, seq), issue, seq)
	case strings.HasPrefix(kind, "ask."):
		carried = fmt.Sprintf(`"issue_key":%q,"question":"Does this issue go ahead?"`, issue)
	default:
		return fields
	}
	if fields == "{}" {
		return "{" + carried + "}"
	}
	return "{" + carried + "," + fields[1:]
}

// CommentID is the id of the comment that the comment event at seq of issue writes. It is a uuid
// derived from the issue's key and seq under commentNamespace, so it is this rig's own, every
// seeding of one history writes the same one, and a reader that casts a comment's id to uuid can
// read it.
func CommentID(issue string, seq int32) string {
	return uuid.NewSHA1(commentNamespace, fmt.Appendf(nil, "%s/%d", issue, seq)).String()
}

func (s *seeding) roleEvent(issue, role, kind, payload string, at time.Time) {
	s.event(issue, kind, SessionActor(role, issue), payload, at)
	s.carriesPhaseWork(issue)
}

func (s *seeding) handOver(issue, actor string, at time.Time) {
	if s.observed {
		return
	}
	s.event(issue, "issue.updated", actor, `{"status":"todo"}`, at)
}

func (s *seeding) ask(issue, role string, opened, answered time.Time) {
	payload := fmt.Sprintf(`{"id":%q}`, askID(issue))
	s.roleEvent(issue, role, "ask.opened", payload, opened)
	s.event(issue, "ask.answered", person, payload, answered)
}

func askID(issue string) string {
	return uuid.NewSHA1(askNamespace, []byte(issue)).String()
}

func (s *seeding) handoff(issue, phase, role string, at time.Time) {
	s.rows.handoffIssues = append(s.rows.handoffIssues, issue)
	s.rows.handoffPhases = append(s.rows.handoffPhases, phase)
	s.rows.handoffAuthors = append(s.rows.handoffAuthors, SessionActor(role, issue))
	s.rows.handoffAt = append(s.rows.handoffAt, at)
	s.carriesPhaseWork(issue)
}

func (s *seeding) carriesPhaseWork(issue string) {
	if s.phaseWork[issue] {
		return
	}
	s.phaseWork[issue] = true
	s.fixture.PhaseWork = append(s.fixture.PhaseWork, issue)
}

func (s *seeding) ran(issue string, at time.Time) {
	switch s.plan {
	case plannedPlan:
		s.rows.planSteps = append(s.rows.planSteps, plannedSteps)
		s.fixture.Planned = append(s.fixture.Planned, issue)
	case checkedPlan:
		s.rows.planSteps = append(s.rows.planSteps, checkedSteps)
		s.fixture.Checked = append(s.fixture.Checked, issue)
	default:
		return
	}
	s.rows.planIssues = append(s.rows.planIssues, issue)
	s.rows.planAt = append(s.rows.planAt, at)
}

func (s *seeding) planWrite(issue string, steps []string) workflowstore.PlanWrite {
	return workflowstore.PlanWrite{
		ID:         uuid.NewSHA1(planNamespace, []byte(issue)).String(),
		Issue:      issue,
		Project:    &s.spec.Project,
		Source:     new(workflowstore.PlanSourceOwner),
		Generation: new(int64(1)),
		Document: workflowstore.PlanDocument{
			ArtifactID: uuid.NewSHA1(planNamespace, []byte(issue+"/document")).String(),
			Version:    1,
		},
		Tasks: []workflowstore.PlanTask{{ID: "work", Steps: steps}},
	}
}

func (s *seeding) checkerRan(issue string, started, ended time.Time) {
	if s.plan != checkedPlan {
		return
	}
	s.rows.runIssues = append(s.rows.runIssues, issue)
	s.rows.runStarted = append(s.rows.runStarted, started)
	s.rows.runEnded = append(s.rows.runEnded, ended)
}

func (s *seeding) stepWrite(issue string) workflowstore.StepWrite {
	return workflowstore.StepWrite{
		ID:         uuid.NewSHA1(planNamespace, []byte(issue+"/"+deploymentRole)).String(),
		Issue:      issue,
		Project:    &s.spec.Project,
		Task:       new("work"),
		Place:      new(2),
		Kind:       new(workflowstore.StepKindStep),
		Role:       new(deploymentRole),
		Generation: new(int64(1)),
	}
}

func (s *seeding) observe(issue, field, value string, at time.Time) {
	s.rows.observeIssues = append(s.rows.observeIssues, issue)
	s.rows.observeFields = append(s.rows.observeFields, field)
	s.rows.observeValues = append(s.rows.observeValues, value)
	s.rows.observeAt = append(s.rows.observeAt, at)
}

func (s *seeding) keepObservations() {
	s.fixture.Sampled = len(s.rows.observeAt)
	s.coalesce()
	s.readObservations()
}

func (s *seeding) coalesce() {
	size := s.spec.Coalesce
	if size <= 0 {
		return
	}
	r := &s.rows
	order := make([]int, len(r.observeAt))
	for row := range order {
		order[row] = row
	}
	slices.SortStableFunc(order, func(a, b int) int { return r.observeAt[a].Compare(r.observeAt[b]) })
	type field struct{ issue, name string }
	keep := make([]bool, len(order))
	published := map[field]bool{}
	for start := 0; start < len(order); start += size {
		clear(published)
		batch := order[start:min(start+size, len(order))]
		for index := len(batch) - 1; index >= 0; index-- {
			row := batch[index]
			if key := (field{r.observeIssues[row], r.observeFields[row]}); !published[key] {
				published[key] = true
				keep[row] = true
			}
		}
	}
	kept := 0
	for row, publish := range keep {
		if !publish {
			continue
		}
		r.observeIssues[kept], r.observeFields[kept] = r.observeIssues[row], r.observeFields[row]
		r.observeValues[kept], r.observeAt[kept] = r.observeValues[row], r.observeAt[row]
		kept++
	}
	r.observeIssues, r.observeFields = r.observeIssues[:kept], r.observeFields[:kept]
	r.observeValues, r.observeAt = r.observeValues[:kept], r.observeAt[:kept]
}

func (s *seeding) readObservations() {
	r := &s.rows
	s.fixture.Observations = len(r.observeAt)
	taken := map[string]time.Time{}
	for row, at := range r.observeAt {
		issue, value := r.observeIssues[row], r.observeValues[row]
		switch r.observeFields[row] {
		case legion.FieldSlot:
			since, holds := taken[issue]
			switch {
			case value == "null" && holds:
				s.fixture.SlotHours[issue] += at.Sub(since).Hours()
				delete(taken, issue)
			case value != "null" && !holds:
				taken[issue] = at
			}
		}
	}
}

func (s *seeding) phases(issue string, at func(float64) time.Time, marks []phaseMark) {
	if !s.observed {
		return
	}
	for _, mark := range marks {
		s.observe(issue, legion.FieldPhase, fmt.Sprintf("%q", mark.phase), at(mark.hour))
	}
}

func (s *seeding) slot(issue string, index int, taken, released time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.FieldSlot, fmt.Sprintf("%d", index), taken)
	s.observe(issue, legion.FieldSlot, "null", released)
}

func (s *seeding) claim(issue, role string, started, ended time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.ClaimFieldPrefix+role, `"working"`, started)
	s.observe(issue, legion.ClaimFieldPrefix+role, `"idle"`, ended)
}

const deploymentRole = "checker"

func (s *seeding) stepRole(issue, role string, started, ended time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.FieldStepRole, fmt.Sprintf("%q", role), started)
	s.observe(issue, legion.FieldStepRole, "null", ended)
}

func (s *seeding) waiting(issue, kind string, since, answered time.Time) {
	if !s.observed {
		return
	}
	held := fmt.Sprintf(`{"kind":%q,"since":%q}`, kind, since.Format(time.RFC3339))
	done := fmt.Sprintf(`{"kind":%q,"since":%q,"answeredAt":%q}`,
		kind, since.Format(time.RFC3339), answered.Format(time.RFC3339))
	s.observe(issue, legion.FieldWaitingOn, held, since)
	s.observe(issue, legion.FieldWaitingOn, done, answered)
}

func (s *seeding) write(ctx context.Context, pool *store.Pool) error {
	exec := func(what, statement string, args ...any) error {
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			return fmt.Errorf("write the %s of %s: %w", what, s.spec.Project, err)
		}
		return nil
	}
	if err := exec("project", `insert into projects (key, name, default_assignee, next_number) values ($1, $1, 'alice', $2) on conflict (key) do nothing`,
		s.spec.Project, s.spec.IssueOffset+len(s.rows.issueKeys)+1); err != nil {
		return err
	}
	lastSeqs := make([]int32, len(s.rows.issueKeys))
	for index, key := range s.rows.issueKeys {
		lastSeqs[index] = s.seq[key]
	}
	if err := exec("issues", `
		insert into issues (key, project_key, number, title, status, rank, priority, parent_key,
			created_by, created_at, closed_at, last_seq)
		select key, $1, number, title, status, rank, priority, parent, $2::jsonb, opened, closed, last_seq
		from unnest($3::text[], $4::int[], $5::text[], $6::text[], $7::text[], $8::smallint[],
			$9::text[], $10::timestamptz[], $11::timestamptz[], $12::int[])
			as seeded(key, number, title, status, rank, priority, parent, opened, closed, last_seq)`,
		s.spec.Project, person, s.rows.issueKeys, s.rows.issueNumbers, s.rows.issueTitles,
		s.rows.issueStatuses, s.rows.issueRanks, s.rows.issuePriorities, s.rows.issueParents,
		s.rows.issueOpened, s.rows.issueClosed, lastSeqs); err != nil {
		return err
	}
	if len(s.rows.prRepos) > 0 {
		if err := exec("pull requests", `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key,
				attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
				attribution_body_trailer_keys, attribution_commit_trailer_keys)
			select repo, number, title, url, 'legion-bot', opened, merged, issue, array[issue], '{}', '{}', '{}', '{}', '{}'
			from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::timestamptz[])
				as seeded(repo, number, title, url, issue, opened, merged)`,
			s.rows.prRepos, s.rows.prNumbers, s.rows.prTitles, s.rows.prURLs, s.rows.prIssues,
			s.rows.prCreated, s.rows.prMerged); err != nil {
			return err
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return insertEvents(ctx, tx, s.rows.eventRows)
	}); err != nil {
		return fmt.Errorf("write the events of %s: %w", s.spec.Project, err)
	}
	if err := exec("handoffs", `
		insert into handoffs (issue_key, phase, version, body, author, created_at)
		select issue, phase, 1, '{}', author::jsonb, at
		from unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[])
			as seeded(issue, phase, author, at)`,
		s.rows.handoffIssues, s.rows.handoffPhases, s.rows.handoffAuthors, s.rows.handoffAt); err != nil {
		return err
	}
	if len(s.rows.planIssues) > 0 {
		daemon := model.Actor{Kind: "session", ID: ciphertoken.LegionDaemonSessionPrefix + s.spec.Project}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			for index, issue := range s.rows.planIssues {
				if _, _, err := workflowstore.PutPlan(ctx, tx, s.planWrite(issue, s.rows.planSteps[index]), daemon, s.rows.planAt[index]); err != nil {
					return err
				}
			}
			for index, issue := range s.rows.runIssues {
				started := s.stepWrite(issue)
				started.StartedAt = new(s.rows.runStarted[index])
				if _, _, err := workflowstore.PutStep(ctx, tx, started, daemon, s.rows.runStarted[index]); err != nil {
					return err
				}
				ended := s.stepWrite(issue)
				ended.Result, ended.ReturnedTo, ended.EndedAt = new(workflowstore.ResultFailed), new(1), new(s.rows.runEnded[index])
				if _, _, err := workflowstore.PutStep(ctx, tx, ended, daemon, s.rows.runEnded[index]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("write the plans and runs of %s: %w", s.spec.Project, err)
		}
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		legion.QueueLockObservations(batch)
		store.QueueExec(batch, "write the observations of "+s.spec.Project, `
			insert into legion_observations (project, issue_key, field, value, observed_at)
			select $1, issue, field, value::jsonb, at
			from unnest($2::text[], $3::text[], $4::text[], $5::timestamptz[])
				as seeded(issue, field, value, at)`,
			s.spec.Project, s.rows.observeIssues, s.rows.observeFields, s.rows.observeValues,
			s.rows.observeAt)
		return tx.SendBatch(ctx, batch).Close()
	})
}

func insertEvents(ctx context.Context, writer pgx.Tx, events eventRows) error {
	statement := `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue, seq, kind, actor::jsonb, payload::jsonb, false, at
		from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[], $6::timestamptz[])
			as seeded(issue, seq, kind, actor, payload, at)`
	var keywordFill bool
	if err := writer.QueryRow(ctx, `select to_regclass('public.search_text_versions_fill') is not null, pg_current_xact_id()`).Scan(&keywordFill, nil); err != nil {
		return fmt.Errorf("read whether the database has a keyword fill: %w", err)
	}
	if keywordFill {
		statement = `
		with reset as (update public.search_text_versions_fill set reach = null where id = 1)` + statement
	}
	if _, err := writer.Exec(ctx, statement, events.eventIssues, events.eventSeqs, events.eventTypes, events.eventActors,
		events.eventPayloads, events.eventAt); err != nil {
		return err
	}
	return nil
}
