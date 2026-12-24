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

	DefaultTrees = 42

	issuesPerTree = 6

	FinishedPerTree = 4

	treeSpan = 60 * time.Hour

	slotCap = 4
)

const person = `{"kind":"user","id":"alice"}`

type Spec struct {
	Project string
	Trees   int
	Now     time.Time

	// Spacing is how long before the tree after it each tree opens: one hour where zero. A wider
	// spacing spreads the same trees over more days.
	Spacing time.Duration
	// Unobserved is how many of the oldest trees the daemon's sampler never saw: their events
	// and handoffs are written and no observation of them is, so the project's first
	// observation falls partway through the history and the issues before it carry the event
	// log alone, as a project's issues did before Dispatch read its daemon. Each issue Legion
	// works in them also carries the status write that handed it to Legion (handOver).
	Unobserved int
	// Queued has each observed root wait for a slot: the sampler records it admitted from its
	// creation, an hour before it takes its slot, and the root of each odd tree gives its slot
	// up for the fourth hour of its history and waits again. Without it no issue of the history
	// ever waits for a slot.
	Queued bool
	// IssueOffset is how many of the project's issue numbers another history took already: the
	// issues are numbered from IssueOffset+1, so this history can be written beside that one.
	IssueOffset int
	// InBacklogOrIcebox has one finished child of every tree spend part of its work in `icebox`
	// or `backlog`, each move both a Dispatch status and what the daemon observes. In an even
	// tree a person puts the implemented child in `icebox` for the two hours between its
	// implementer's handoff and its tester. In an odd tree the root's architect moves the reviewed
	// child to `backlog` for three hours of its implementing, then back. The sampler records phase
	// `held` over each, then the phase the child goes to next: testing for the implemented child,
	// implementing again for the reviewed one.
	InBacklogOrIcebox bool
	// Merged gives each issue the merger closes (each root and its implemented and reviewed
	// children) a merged pull request naming it, merged an hour before its close, so the facts
	// read its merge (metrics' Issue.MergedAt) and store it.
	Merged bool
	// Filings has each tree's Legion sessions file one issue of each class metric 4 counts besides
	// the architect's own at design (metrics.ClassInTreeAtDesign): the implemented child's
	// implementer one into the tree after its first implementer event (in_tree_later), the
	// reviewed child's reviewer one with no parent (out_of_tree), and the project's controller one
	// (by_the_controller). A person closes each an hour after it is filed, and no Legion role works
	// it. They are numbered after every tree's issues, so the trees keep their numbers.
	Filings bool
	// AwaitingChildren has each observed root spend hours 40 to 48 of its history in
	// `awaiting_children` before returning to `accepting` at hour 48. Its open child is still in
	// `testing` from hour 40 to 44 (attributed to the working child) and sits `held` from hour 44
	// on with every other child closed, so hours 44 to 48 stand as nonzero `awaiting_children`
	// hours on the root. Off by default so the golden files keep their recorded rows.
	AwaitingChildren bool
	// PlannedTree adds one tree the sampler never saw, older than every other tree and numbered
	// after every other issue of the history, whose issues ran a plan of the steps
	// plannedSteps: each issue Legion works in it carries the plan of its one run, written as the
	// daemon writes it (workflowstore.PutPlan) at the hour its work starts. Before observations
	// the facts order an issue's phases by its plan, so the tree's events give hours that the
	// default steps' order would put in another phase: the implemented child's `implement`
	// handoff starts reviewing, not testing, and its tester's first event and `test` handoff
	// start nothing, so its three hours from that handoff to the `test` handoff are reviewing
	// rather than testing. Off by default so the golden files keep their recorded rows.
	PlannedTree bool
	// DeploymentStep has each tree's implemented child, after its second review, stand at a step
	// of `checker` (deploymentRole), a role the issue's plan defines, from hour 22 to its close at
	// hour 24. The checker's session writes on the child at hour 22, and in a tree the sampler saw
	// the sampler records phase `step` and step_role `checker` at hour 22, the checker's claim
	// working from hour 22 to hour 24, and step_role `null` at hour 24, so the child's last 2 h
	// of reviewing become 2 h under the board's step column. Off by default so the golden files
	// keep their recorded rows.
	DeploymentStep bool
	// CheckedTree adds one more tree the sampler never saw, older than every other tree and
	// numbered after every other issue of the history, PlannedTree's included, whose issues ran a
	// plan of the steps checkedSteps, which holds a step of `checker` (deploymentRole), a role the
	// issue's plan defines: each issue Legion works in it carries the plan of its one run, as under
	// PlannedTree. Its implemented child also carries a run of the checker's step, written as the
	// daemon writes it (workflowstore.PutStep), from its `implement` handoff at hour 12 to hour 13,
	// where the run fails and returns the task to the implementer's step. Before observations the
	// facts read that run: the handoff starts nothing, since the checker's step comes next, the run
	// stands the child at that step for an hour, on the checker's bar, and its return sends the
	// child back to implementing, so its tester's first event and `test` handoff start nothing and
	// it implements to its close at hour 24. Off by default so the golden files keep their
	// recorded rows.
	CheckedTree bool
}

func (s Spec) spacing() time.Duration {
	if s.Spacing <= 0 {
		return time.Hour
	}
	return s.Spacing
}

type Fixture struct {
	// Project is the project every issue below belongs to.
	Project string
	// Keys is every issue of the history, in the order Write wrote them, tree by tree: each
	// tree's root, then its five children, then, under Spec.Filings, the three issues Filings
	// writes for that tree (its implementer's, its reviewer's and the controller's). Those three
	// are numbered after every tree's issues, so under Filings the keys need not be in number order.
	// Spec.PlannedTree's tree and then Spec.CheckedTree's come last, and are numbered after all of
	// them, in that order.
	Keys []string
	// Roots is each tree's root, in the same order.
	Roots []string
	// PhaseWork is the keys that carry Legion phase work, which is the set
	// metrics.ProjectFactsClosed answers an entry for.
	PhaseWork []string
	// Open is the keys of the issues that never closed, whose hours run to the moment of the
	// computation.
	Open []string
	// NoMeasuredWork is the keys whose work took no measured time, whose facts therefore hold an
	// entry with no phase hours at all.
	NoMeasuredWork []string
	// NoPhaseWork is the keys no Legion role ever worked, which get no facts entry: that is what
	// makes "has an entry" mean "Legion worked it".
	NoPhaseWork []string
	// Planned is the keys of the issues of Spec.PlannedTree's tree that ran its plan, which are
	// the ones of that tree that carry Legion phase work.
	Planned []string
	// Checked is the keys of the issues of Spec.CheckedTree's tree that ran its plan, which are
	// the ones of that tree that carry Legion phase work.
	Checked []string
	// SlotHours is how long each issue that held an admission slot of its own held it, from the
	// slot observations Write wrote as a history of taking one and giving it up.
	SlotHours map[string]float64
	// From and To are the two ends of the window the history falls in. To is the Spec's own Now.
	From, To     time.Time
	Observations int
}

func (f Fixture) Summary() string {
	return fmt.Sprintf("seeded %s: %d issues, %d with Legion phase work, %d open, %d with no measured work, from %s to %s",
		f.Project, len(f.Keys), len(f.PhaseWork), len(f.Open), len(f.NoMeasuredWork),
		f.From.Format(time.RFC3339), f.To.Format(time.RFC3339))
}

func Seed(t testing.TB, pool *store.Pool, spec Spec) Fixture {
	t.Helper()
	fixture, err := Write(t.Context(), pool, spec)
	if err != nil {
		t.Fatalf("seed the Legion history: %v", err)
	}
	t.Log(fixture.Summary())
	return fixture
}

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
	run.readObservations()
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

type OneTreeCases struct {
	Child string
	// Keys is every issue a case wrote an event on, sorted.
	Keys []string
}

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

func (s *seeding) readObservations() {
	r := &s.rows
	s.fixture.Observations = len(r.observeAt)
	taken := map[string]time.Time{}
	for row, at := range r.observeAt {
		issue, value := r.observeIssues[row], r.observeValues[row]
		if r.observeFields[row] == legion.FieldSlot {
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
