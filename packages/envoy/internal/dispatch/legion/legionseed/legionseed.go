// Package legionseed writes one project's Legion history into a Dispatch database and answers
// what it wrote. The per-issue facts (dispatch://INFRA-2915) are counted over hundreds of issues
// at once, and a check of them can count nothing until a history that size exists. Write is the
// one writer of that history: the tests of several packages seed it through legiontest.Seed,
// which only test files may import. It is no test support.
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
// asserts against the names Write wrote and never reads the database back to learn them.
// legiontest.Seed also logs one line naming the project, the counts and the window
// (Fixture.Summary), so a reader of a check's record can see which history the check ran over.
package legionseed

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// askNamespace is the uuid namespace every ask id this rig writes is derived under (askID), so
// the ids are deterministic, are this rig's own, and read as the uuid every reader of an ask
// casts them to.
var askNamespace = uuid.MustParse("6f1b4b0e-2f1a-4a5f-9a3d-8c7c1f0b2d41")

// commentNamespace is the uuid namespace every comment id this rig writes is derived under
// (CommentID), as askNamespace is the asks'.
var commentNamespace = uuid.MustParse("cd835789-4cf8-41e1-9b33-90c563970371")

// planNamespace is the uuid namespace the ids of Spec.PlannedTree's and Spec.CheckedTree's plans,
// of the documents they were read from and of Spec.CheckedTree's runs are derived under (planWrite,
// stepWrite), as askNamespace is the asks'.
var planNamespace = uuid.MustParse("4e45026c-8936-49c3-8af1-4b6b3b661afd")

// plannedSteps is the one task of the plan each issue of Spec.PlannedTree's tree ran: no planner
// and no tester, and the reviewer before the owner's acceptance.
var plannedSteps = []string{"implementer", "reviewer", "acceptance:owner"}

// checkedSteps is the one task of the plan each issue of Spec.CheckedTree's tree ran: the steps of
// plannedSteps with the step of deploymentRole, a role the deployment defines, between the
// implementer's and the reviewer's.
var checkedSteps = []string{"implementer", deploymentRole, "reviewer", "acceptance:owner"}

const (
	// defaultProject is the project a Spec that names none is written under. The key is what
	// projects.key admits, an upper-case letter and up to nine letters or digits. A caller reads
	// the project it got back off the Fixture, so the name itself is this package's own.
	defaultProject = "LEGION"

	// DefaultTrees is how many trees a Spec that asks for no number writes. Each tree holds
	// issuesPerTree issues and five of them carry Legion phase work, so the default answers
	// facts for 210 issues, above the 200 the facts' own checks count.
	DefaultTrees = 42

	// issuesPerTree is the root and the five children one tree writes. Every one of them but
	// the follow-up a person filed carries Legion phase work.
	issuesPerTree = 6

	// FinishedPerTree is how many issues of one tree finish with Legion phase work, which are the
	// issues a Legion measure counts: the root and three of its children, since one child never
	// closes and the follow-up a person filed carries no phase work.
	FinishedPerTree = 4

	// treeSpan is how long before the history's end the first tree opens. Each later tree opens
	// one hour (Spec.Spacing) before the tree before it, so the trees overlap as a project's trees
	// do, and the whole window is treeSpan plus one hour per tree.
	treeSpan = 60 * time.Hour

	// slotCap is how many slot numbers the roots share out. A root takes index%slotCap and the
	// child it files first takes slotCap plus that, so one tree holds two numbers and the
	// history uses eight. Two roots slotCap trees apart take one number between them, and the
	// stretches they hold it over overlap, so the number alone never says which issue held it.
	slotCap = 4
)

// person is the actor of every write a person made in the history.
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
	// Verifying has each observed root wait in `verifying`, the phase a merged issue stands in while
	// its close waits for the checks of its Verification document, from hour 52 of its history to its
	// close at hour 56, in place of the `awaiting_merge` it would hold there. No role works that
	// phase, so the hours are on the "no role" bar and under the board's own `verifying` column. Off
	// by default so the golden files keep their recorded rows.
	Verifying bool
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
	// of `checker` (deploymentRole), a role the deployment defines, from hour 22 to its close at
	// hour 24. The checker's session writes on the child at hour 22, and in a tree the sampler saw
	// the sampler records phase `step` and step_role `checker` at hour 22, the checker's claim
	// working from hour 22 to hour 24, and step_role `null` at hour 24, so the child's last 2 h
	// of reviewing become 2 h under the board's step column. Off by default so the golden files
	// keep their recorded rows.
	DeploymentStep bool
	// CheckedTree adds one more tree the sampler never saw, older than every other tree and
	// numbered after every other issue of the history, PlannedTree's included, whose issues ran a
	// plan of the steps checkedSteps, which holds a step of `checker` (deploymentRole), a role the
	// deployment defines: each issue Legion works in it carries the plan of its one run, as under
	// PlannedTree. Its implemented child also carries a run of the checker's step, written as the
	// daemon writes it (workflowstore.PutStep), from its `implement` handoff at hour 12 to hour 13,
	// where the run fails and returns the task to the implementer's step. Before observations the
	// facts read that run: the handoff starts nothing, since the checker's step comes next, the run
	// stands the child at that step for an hour, on the checker's bar, and its return sends the
	// child back to implementing, so its tester's first event and `test` handoff start nothing and
	// it implements to its close at hour 24. Off by default so the golden files keep their
	// recorded rows.
	CheckedTree bool
	// Coalesce has the daemon's publisher publish only the last value of each issue's field in
	// each batch of Coalesce observations, to show whether such a publisher moves Dispatch's
	// Legion metrics. The observations, in time order with ties in the order this rig recorded
	// them, are cut into consecutive batches of Coalesce, and of each batch only the last
	// observation of each issue's field is written, at its own time
	// (coalesce). Zero writes every observation without cutting them, and one cuts them into
	// batches of one, which keeps every observation, row for row. The issues, events, handoffs and
	// pull requests are written whole, and the Fixture's fields that come from the observations
	// are read off the ones written (readObservations).
	Coalesce int
}

// spacing is how long before the tree after it each tree opens.
func (s Spec) spacing() time.Duration {
	if s.Spacing <= 0 {
		return time.Hour
	}
	return s.Spacing
}

// Fixture is what Write wrote, in the terms a caller asserts against.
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
	// Phases is the keys the written observations put in each phase, by the daemon's own phase
	// name. A caller reads it to state which of legion.PhaseColumns the history reaches.
	Phases map[string][]string
	// SlotHours is how long each issue that held an admission slot of its own held it, from the
	// slot observations Write wrote as a history of taking one and giving it up.
	SlotHours map[string]float64
	// From and To are the two ends of the window the history falls in. To is the Spec's own Now.
	From, To time.Time
	// FirstObserved is the moment of the oldest observation the history holds, which is where
	// the project's observed history begins; zero for a history with none. FirstFinished is the
	// earliest close of an issue with Legion phase work, the first day a Legion measure has
	// input.
	FirstObserved, FirstFinished time.Time
	// Observations is how many observations Write wrote, and Sampled how many the sampler
	// recorded before Spec.Coalesce kept the last value of each field per batch. Without
	// Coalesce the two are equal.
	Observations, Sampled int
}

// Summary is one line naming the history and its counts, which legiontest.Seed logs.
func (f Fixture) Summary() string {
	return fmt.Sprintf("seeded %s: %d issues, %d with Legion phase work, %d open, %d with no measured work, from %s to %s",
		f.Project, len(f.Keys), len(f.PhaseWork), len(f.Open), len(f.NoMeasuredWork),
		f.From.Format(time.RFC3339), f.To.Format(time.RFC3339))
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

// build makes the rows of the history spec names, and the Fixture that answers them, and writes
// nothing, so a check of the rows alone needs no database.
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
			Phases:    map[string][]string{},
			SlotHours: map[string]float64{},
			From:      spec.Now.Add(-(treeSpan + time.Duration(spec.Trees)*spec.spacing())),
			To:        spec.Now,
		},
	}
	for index := range spec.Trees {
		run.tree(index, noPlan)
	}
	// Spec.PlannedTree's tree and Spec.CheckedTree's take the indexes after the spec's own trees,
	// in that order, so each is older than every tree before it.
	index := spec.Trees
	if spec.PlannedTree {
		run.tree(index, plannedPlan)
		index++
	}
	if spec.CheckedTree {
		run.tree(index, checkedPlan)
	}
	run.keepObservations()
	for index, key := range run.rows.issueKeys {
		closed := run.rows.issueClosed[index]
		if closed != nil && run.phaseWork[key] && (run.fixture.FirstFinished.IsZero() || closed.Before(run.fixture.FirstFinished)) {
			run.fixture.FirstFinished = *closed
		}
	}
	return run
}

// The trees of WriteOneTree's history, by their index in Fixture.Roots, which is the order Write
// writes them in (Write's tree): oneTreeFirst is the first, whose root is the one tree's root, and
// oneTreeSeen a later tree the sampler saw. Spec.Trees is oneTreeTrees, the oldest
// oneTreeUnobserved of which the sampler never saw, so oneTreeUnseen is the first index of a tree
// it never saw; Spec.PlannedTree's and Spec.CheckedTree's trees, oneTreePlanned and
// oneTreeChecked, come after them, and it never saw those either.
const (
	oneTreeTrees      = 7
	oneTreeUnobserved = 3
	oneTreeFirst      = 0
	oneTreeSeen       = 1
	oneTreeUnseen     = oneTreeTrees - oneTreeUnobserved
	oneTreePlanned    = oneTreeTrees
	oneTreeChecked    = oneTreeTrees + 1
)

// WriteOneTree writes the history the checks of main's pass and main's four reads of events run
// over (legionfacts' TestAPassWritesMainsFactsAndFilings, legion/metrics'
// TestEachFactsReadAnswersMainsRows): Write's nine trees with every shape a Spec turns on, joined
// into one tree of at least 54 issues, so that a pass after an event on any issue of it computes
// every issue of it, and each read that pass sends answers all of them at once. The tests seed it
// through legiontest.SeedOneTree.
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
// legionfacts' checks compare a pass over this history with main's recorded answers over the same
// history (main_pass_oracle_test.go). WriteOneTree answers Write's Fixture, whose Roots are the
// nine trees' roots in tree order: the first is the one tree's root, and every later one now hangs
// under it.
func WriteOneTree(ctx context.Context, pool *store.Pool, now time.Time) (Fixture, error) {
	fixture, err := Write(ctx, pool, Spec{
		Now: now, Trees: oneTreeTrees, Unobserved: oneTreeUnobserved,
		Queued: true, InBacklogOrIcebox: true, Merged: true, Filings: true, AwaitingChildren: true,
		DeploymentStep: true, PlannedTree: true, CheckedTree: true,
	})
	if err != nil {
		return Fixture{}, err
	}
	if err := joinTrees(ctx, pool, fixture); err != nil {
		return Fixture{}, fmt.Errorf("join the trees of %s into one: %w", fixture.Project, err)
	}
	return fixture, nil
}

// joinTrees hangs every later tree of fixture under its first tree's root (WriteOneTree): the
// parent link of each later root, and the `tree` observation of each later root the sampler saw,
// which is a root that holds an observation already. The observation goes in as every insert into
// legion_observations does, under the observations' lock (write).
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

// OneTreeCases is what WriteOneTreeCases wrote over WriteOneTree's history: the issue an event
// drives a check's narrow pass by, and every issue a case wrote an event on.
type OneTreeCases struct {
	// Child is the first tree's open child, which no case writes on. A check writes an event on it
	// to drive a narrow pass, which computes every issue of the one tree (legionfacts'
	// treeScopeKeys).
	Child string
	// Keys is every issue a case wrote an event on, sorted.
	Keys []string
}

// WriteOneTreeCases writes the events of the cases it names over WriteOneTree's history fixture,
// as rows the history's own events are not: each is a row one of the four reads of events that
// main's pass sends answers, or a row it must not answer, of a shape the history does not hold.
// Each goes in at its issue's next seq, with the fields Write gives an event of its kind
// (eventPayload), through insertEvents, in one transaction that also moves each issue's last_seq
// to its last event's seq, and it answers what it wrote. The recording of main's pass that
// legionfacts' checks compare with holds these cases too (WriteOneTree). The tests write the cases
// through legiontest.WriteOneTreeCases.
//
// Each case is dated in hours of its tree's history, as Write's tree dates its events, from the
// moment its root was created.
func WriteOneTreeCases(ctx context.Context, pool *store.Pool, fixture Fixture) (OneTreeCases, error) {
	if len(fixture.Roots) != oneTreeChecked+1 {
		return OneTreeCases{}, fmt.Errorf("the history holds %d trees, and WriteOneTree's holds %d", len(fixture.Roots), oneTreeChecked+1)
	}
	// The seqs and the titles the events take are read back from the issues, so each case's event
	// takes its issue's next seq and carries the title Write wrote it with.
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
	// tree is the root and the five children of the tree at index, in the order Write's tree writes
	// them (root, implemented, reviewed, open, instant, untouched), and the moment hours into its
	// history.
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

	// again is the issue on which its implementer's session wrote a later event, its second
	// comment: a session already on the issue. It is the implemented child of a later tree the
	// sampler saw.
	issues, at := tree(oneTreeSeen)
	again := issues[implemented]
	s.event(again, "comment.created", SessionActor("implementer", again), `{}`, at(8))

	// renamed is the session renamed after it wrote: the tester of the implemented child of the
	// first tree of Fixture.Roots the sampler never saw, renamedFrom, on which it wrote at hour 14,
	// writes on that tree's open child, renamedTo, at hour 38 under a title naming renamedTo, after
	// every event it wrote on renamedFrom. Its newest title names renamedTo
	// (delivery.ResolveSessionTitles), so its events on renamedFrom are that issue's phase work no
	// longer, and its event on renamedTo is renamedTo's.
	issues, at = tree(oneTreeUnseen)
	renamedFrom, renamedTo := issues[implemented], issues[open]
	renamed := sessionID("tester", renamedFrom)
	s.event(renamedTo, "comment.created", titledSession(renamed, "Legion tester · "+renamedTo), `{}`, at(38))

	// handedBack is the issue of an ask its reviewer's session opened after its first ask was
	// answered, a person answered, and the reviewer then handed back and resolved before its
	// handoff at hour 33: two turns of the ask on a person, the second opened by a hand-back and
	// closed by a resolution, both a Legion session's. It is the reviewed child of the second tree
	// of Fixture.Roots the sampler never saw.
	issues, at = tree(oneTreeUnseen + 1)
	handedBack := issues[reviewed]
	ask := fmt.Sprintf(`{"id":%q}`, uuid.NewSHA1(askNamespace, []byte(handedBack+"/handed back")).String())
	reviewer := SessionActor("reviewer", handedBack)
	s.event(handedBack, "ask.opened", reviewer, ask, at(31.25))
	s.event(handedBack, "ask.answered", person, ask, at(31.5))
	s.event(handedBack, "ask.handed_back", reviewer, ask, at(32))
	s.event(handedBack, "ask.resolved", reviewer, ask, at(32.5))

	// pullRequestClosed is the issue that took an `issue.pull_request_closed` event with a status,
	// as prclose records a close of its pull request while it sat in `backlog`, two hours into the
	// six it sat there: the open child of the third tree of Fixture.Roots the sampler never saw.
	// earlier is the issue on which its implementer's session wrote an event half an hour older
	// than the first one it wrote there, written after every other event of the pair: the
	// implemented child of the same tree.
	issues, at = tree(oneTreeUnseen + 2)
	pullRequestClosed := issues[open]
	s.event(pullRequestClosed, "issue.pull_request_closed", `{"kind":"system","id":"pull-request-close"}`,
		fmt.Sprintf(`{"repo":"acme/%s","number":1,"url":"https://github.com/acme/%s/pull/1","rule":"backlog","status":"backlog","since":%q}`,
			strings.ToLower(fixture.Project), strings.ToLower(fixture.Project), at(20).UTC().Format(time.RFC3339)), at(22))
	earlier := issues[implemented]
	s.event(earlier, "comment.created", SessionActor("implementer", earlier), `{}`, at(3.5))

	// claimed is the issue that took an `issue.claimed` and an `issue.released` event from its
	// reviewer's session, each with the status it stood at, from its first review event to its
	// handoff: Spec.PlannedTree's reviewed child.
	issues, at = tree(oneTreePlanned)
	claimed := issues[reviewed]
	claimer := SessionActor("reviewer", claimed)
	s.event(claimed, "issue.claimed", claimer, `{"status":"needs_review","reason":"claimed"}`, at(26.25))
	s.event(claimed, "issue.released", claimer, `{"status":"needs_review","reason":"released"}`, at(33))

	// daemon is the issue that took an event of the project's daemon session, daemonSession
	// (legion.DaemonSession), which carries no title and moved it to `in_progress` half an hour
	// after its implementer's first event: Spec.CheckedTree's open child.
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

// seeding is one run of Write: the spec it was given, what it has written so far, the next event
// sequence number of each issue, which events.seq is unique on, the title it wrote each issue
// with, the issues it has already recorded Legion phase work for, whether the sampler saw the
// tree it is writing, and the plan the issues of that tree ran.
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

// treePlan is the plan the issues Legion works in one tree ran: none this history writes, the plan
// of the steps plannedSteps (Spec.PlannedTree), or the plan of the steps checkedSteps
// (Spec.CheckedTree).
type treePlan int

const (
	noPlan treePlan = iota
	plannedPlan
	checkedPlan
)

// rows is the five tables one seed writes beside its project's row (issues, the pull requests,
// events, handoffs and observations), each held as the columns of one batched insert (the events'
// as eventRows), the plans of Spec.PlannedTree and Spec.CheckedTree, each the issue that ran it,
// the moment its run's work started and its steps, and the runs of Spec.CheckedTree's checker,
// each the issue that ran it and the moments it started and ended.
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

// eventRows is the events one insert writes (insertEvents), each held as a column of it: the
// history Write writes, or the cases WriteOneTreeCases writes over WriteOneTree's history.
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

// sessionID is the id of the session of role working issue, which SessionActor names.
func sessionID(role, issue string) string {
	return "s-" + role + "-" + issue
}

// titledSession is the actor JSON of the session id under title: SessionActor's, and that of a
// session WriteOneTreeCases renames.
func titledSession(id, title string) string {
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, id, title)
}

// phaseMark is one phase the sampler recorded of an issue, and how many hours into its tree's
// history it recorded it.
type phaseMark struct {
	hour  float64
	phase string
}

// tree writes one root and its five children: one Legion tree from the architect's first comment
// to the merger's close, with every phase the daemon reports recorded somewhere in it, the issues
// Legion works in it running plan (treePlan). Under Spec.Filings it also writes the three issues
// its sessions file, numbered after every tree's issues, two of them with no parent and in no
// tree.
//
// The five children are the five shapes a reader of the facts must handle. The first is
// implemented, tested and sent back once, so its facts hold two review rounds. The second is
// reviewed and merged, and a person answered an ask of it, so its hours land on waiting for a
// person as well as on its phases. The third never closed, so its hours run to the moment of the
// computation, and it sat parked for six of them. The fourth recorded its one handoff at the
// moment it closed, so its work took no measured time and its facts hold an entry with no phase
// hours. The fifth is a follow-up a person filed and no Legion role worked, so it gets no facts
// entry at all.
func (s *seeding) tree(index int, plan treePlan) {
	start := s.spec.Now.Add(-(treeSpan + time.Duration(index)*s.spec.spacing()))
	at := func(hours float64) time.Time {
		return start.Add(time.Duration(hours * float64(time.Hour)))
	}
	// Fixture.From is where the tree at index Spec.Trees opens, the first after the spec's own, so
	// a tree older still opens the window itself.
	if start.Before(s.fixture.From) {
		s.fixture.From = start
	}
	number, extra := s.numbers(index)
	// The oldest Spec.Unobserved trees are the ones the sampler never saw, and so are the trees of
	// Spec.PlannedTree and Spec.CheckedTree, at the indexes after every other tree's.
	s.observed = index < s.spec.Trees-s.spec.Unobserved
	s.plan = plan

	// The root. Its architect designs it while it holds a slot, its planner plans it, it waits on
	// its children through its accepting phase, a person answers its ask, and its merger closes
	// it once the merge is done. Under Spec.Queued it waits for its slot first, from its creation
	// to its architect's first hour, and the root of an odd tree waits again for the fourth hour
	// of its history.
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
	if s.spec.Verifying {
		rootPhases = append(rootPhases, phaseMark{52, legion.PhaseVerifying})
	}
	s.phases(root, at, append(rootPhases,
		phaseMark{56, legion.PhaseDone},
	))
	s.waiting(root, "gate", at(30), at(34))

	// The child the architect filed first: implemented, tested, sent back once and reviewed
	// again, so its facts hold two review rounds. It holds a slot of its own, which is what
	// keeps a reader from taking every slot holder for a root.
	implemented := s.issue(number+1, "An implemented child", root, 2, at(2), new(at(24)))
	s.event(implemented, "issue.created", SessionActor("architect", root), filing(root), at(2))
	s.handOver(implemented, SessionActor("architect", root), at(3))
	s.roleEvent(implemented, "implementer", "comment.created", `{"status":"in_progress"}`, at(4))
	s.ran(implemented, at(4))
	s.handoff(implemented, "implement", "implementer", at(12))
	// Under Spec.CheckedTree the handoff hands the child to the checker's step, whose run fails an
	// hour later and returns the task to the implementer's step.
	s.checkerRan(implemented, at(12), at(13))
	// Under Spec.InBacklogOrIcebox a person puts an even tree's implemented child in `icebox`
	// between its implementer's handoff and its tester.
	icebox := s.spec.InBacklogOrIcebox && index%2 == 0
	if icebox {
		s.event(implemented, "issue.updated", person, `{"status":"icebox"}`, at(12))
		s.event(implemented, "issue.updated", person, `{"status":"in_progress"}`, at(14))
	}
	s.roleEvent(implemented, "tester", "comment.created", `{}`, at(14))
	s.handoff(implemented, "test", "tester", at(15))
	// Under Spec.DeploymentStep the child stands at a step of `checker`, a role the deployment
	// defines, from hour 22 to its close: the checker's session writes on it as its step starts,
	// before the merger closes it, so its events keep their time order.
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

	// The child a reviewer and a merger took through: a person answered its ask, and it is the
	// one issue of the tree that reaches all three of the merger's phases.
	reviewed := s.issue(number+2, "A reviewed child", root, 2, at(5), new(at(40)))
	s.event(reviewed, "issue.created", SessionActor("architect", root), filing(root), at(5))
	s.handOver(reviewed, SessionActor("architect", root), at(6))
	s.roleEvent(reviewed, "implementer", "comment.created", `{"status":"in_progress"}`, at(10))
	s.ran(reviewed, at(10))
	// Under Spec.InBacklogOrIcebox the root's architect moves an odd tree's reviewed child to
	// `backlog` for three hours of its implementing, then back to `in_progress`.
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

	// The child nobody closed. Its work time runs to the moment of the computation, and the six
	// hours it sat parked are off it. It ends in `held`, the one phase that leaves its root free
	// to accept and to merge while the child is still open.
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

	// The child whose work took no measured time: its one handoff is the moment it closed, so
	// its work time starts and ends together and its facts hold no phase hours. The sampler
	// never saw it, which is why a handoff alone has to carry it into the facts.
	instant := s.issue(number+4, "A child that closed where it opened", root, 3, at(46), new(at(46)))
	s.fixture.NoMeasuredWork = append(s.fixture.NoMeasuredWork, instant)
	s.event(instant, "issue.created", person, `{"status":"triage"}`, at(46))
	s.handOver(instant, person, at(46))
	s.handoff(instant, "implement", "implementer", at(46))
	s.ran(instant, at(46))
	s.event(instant, "issue.closed", person, `{"status":"done"}`, at(46))

	// The follow-up a person filed and closed. No role session wrote on it and it carries no
	// handoff, so it has no Legion phase work and must get no facts entry.
	untouched := s.issue(number+5, "A follow-up nobody worked", root, 3, at(48), new(at(52)))
	s.fixture.NoPhaseWork = append(s.fixture.NoPhaseWork, untouched)
	s.event(untouched, "issue.created", person, `{"status":"triage"}`, at(48))
	s.event(untouched, "issue.closed", person, `{"status":"done"}`, at(52))

	// Under Spec.Filings, one filing of each class but the architect's at design, each numbered
	// after every tree's issues (numbers) and closed by a person an hour after it was filed.
	if s.spec.Filings {
		// Into the tree, under the implemented child, after its implementer's first event.
		later := s.issue(extra, "A follow-up the implementer filed", implemented, 3, at(10), new(at(11)))
		s.event(later, "issue.created", SessionActor("implementer", implemented),
			fmt.Sprintf(`{"status":"triage","parent":%q,"ancestors":[%q,%q]}`, implemented, implemented, root), at(10))
		s.event(later, "issue.closed", person, `{"status":"done"}`, at(11))
		// Under no parent at all, so in no tree of the reviewer's.
		outside := s.issue(extra+1, "An issue the reviewer filed outside the tree", "", 3, at(30), new(at(31)))
		s.event(outside, "issue.created", SessionActor("reviewer", reviewed), `{"status":"triage"}`, at(30))
		s.event(outside, "issue.closed", person, `{"status":"done"}`, at(31))
		// By the project's controller, which works no issue.
		controlled := s.issue(extra+2, "An issue the controller filed", "", 3, at(48), new(at(49)))
		s.event(controlled, "issue.created", controller(s.spec.Project), `{"status":"triage"}`, at(48))
		s.event(controlled, "issue.closed", person, `{"status":"done"}`, at(49))
		s.fixture.NoPhaseWork = append(s.fixture.NoPhaseWork, later, outside, controlled)
	}
}

// filingsPerTree is how many issues Spec.Filings files in each tree.
const filingsPerTree = 3

// numbers is the first issue number of the tree at index and the first number of the issues
// Spec.Filings files in it. The trees take the numbers from Spec.IssueOffset+1 in index order,
// and the filings the numbers after every tree's issues. The trees at the indexes from
// Spec.Trees on, Spec.PlannedTree's and Spec.CheckedTree's, take the numbers after all of those in
// index order, each tree's own filings the numbers after its issues, so no history they are added
// to changes a number and no number is left out.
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

// controller is the actor of the project's Legion controller session, titled as Legion titles it
// (`Legion controller · <PROJECT>`).
func controller(project string) string {
	return fmt.Sprintf(`{"kind":"session","id":"s-controller-%s","origin":{"session_title":%q}}`, project, "Legion controller · "+project)
}

// pullRequest records the merged pull request of issue, numbered as the issue is, in the project's
// own repository: opened at its first worker event and merged at merged.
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

// filing is what this history's readers read of the `issue.created` event a root's architect
// writes when it files a child: the status the child starts at, and the tree it is filed under.
// eventPayload adds the child's key and title.
func filing(root string) string {
	return fmt.Sprintf(`{"status":"triage","parent":%q,"ancestors":[%q]}`, root, root)
}

// issue writes one issue of the project and answers its key. An issue with no close is open, and
// a rank of its padded number puts Dispatch's rank order over the history in key order.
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

// event writes one event of an issue, at that issue's next sequence number, with payload and the
// fields Dispatch's own event of that kind carries (eventPayload).
func (s *seeding) event(issue, kind, actor, payload string, at time.Time) {
	s.seq[issue]++
	s.rows.eventIssues = append(s.rows.eventIssues, issue)
	s.rows.eventSeqs = append(s.rows.eventSeqs, s.seq[issue])
	s.rows.eventTypes = append(s.rows.eventTypes, kind)
	s.rows.eventActors = append(s.rows.eventActors, actor)
	s.rows.eventPayloads = append(s.rows.eventPayloads, s.eventPayload(issue, kind, s.seq[issue], payload))
	s.rows.eventAt = append(s.rows.eventAt, at)
}

// eventPayload is the payload of the event of kind at seq of issue: fields, which hold what this
// history's readers read (an issue event's status, a filing's tree, an ask's id), and the fields
// that Dispatch's own event of that kind carries and that the keyword fill reads (textversions'
// versionRules). For an issue event these are the issue's key and the title issue wrote it with,
// which api's newIssueEventPayload writes too. For a comment they are its id (CommentID), its
// issue_key and its body. For an ask they are its issue_key and its question. The fill stops at
// the first event that lacks a field it needs, an issue event's title, a comment's id or body, or
// an ask's id or question, and tries that event again, at most a minute apart, with an error line
// each time, so a history without them leaves the keyword table unfilled from that event on. It
// needs no key nor issue_key: where the payload lacks one, issueKeyOf, postVersion and askVersion
// read the event's own (events.issue_key). Every other kind keeps fields as they are.
//
// fields is one of this file's object literals, so the added fields go in after its opening brace.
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

// roleEvent writes one event of a session titled for the role working that same issue, which is
// what makes the issue carry that role's phase work (legion.RoleSessionWorks). An event of a
// root's architect on a child it filed goes through event instead, because that title names the
// root and so is no phase work of the child.
func (s *seeding) roleEvent(issue, role, kind, payload string, at time.Time) {
	s.event(issue, kind, SessionActor(role, issue), payload, at)
	s.carriesPhaseWork(issue)
}

// handOver writes the status write that hands an issue of a tree the sampler never saw
// (Spec.Unobserved) to Legion, as an issue reaches Legion in production
// (docs/site/src/content/docs/legion/concepts.md, "Admission and the `legion` label"): its move
// from `triage` to `todo`, by whoever hands it over, a person for an issue a person filed and the
// tree's architect for a child it filed and releases. A person hands an issue over
// at the hour its work starts, just before its first worker event, since that is the hour this
// history admits it: in a tree the sampler saw, the same issue's first phase starts at that hour,
// with its slot where it holds one of its own, and it never waits in the line for one (only an
// observed root waits, under Spec.Queued). The architect releases each child an hour after it
// filed it, and the child waits in `todo` until its first worker event. That wait is in no fact:
// the work time starts at the first worker event, and before observations no hour is queue time
// (metrics' queuedSpans).
//
// The child's hand-over falls strictly between its filing and its first worker event so that a
// move of work onto the child gains it hours, as the verification's k21 drives one
// (dispatch://INFRA-2916). A session whose newest title comes to name the child, such as the
// root's architect retitled, makes its filing and its hand-over the child's own worker events, so
// the child's work then starts at the filing. Its hours in `triage` before the hand-over stay out
// of the workflow, and it gains the hours from the hand-over to its first worker event. A
// hand-over at that event would leave the move nothing to gain.
//
// The write is there because before a project's first observation the metrics read where an
// issue was out of the workflow from its statuses alone, from a `triage` status write to the next
// status write (R6; metrics' outOfWorkflowByStatus, 9f994275a7), and the work time leaves those
// hours out. Every issue here is filed in `triage`, and its workers' `in_progress` rides on
// comments, which write no status, so without it an issue the sampler never saw would be out of
// the workflow from its filing to its close and its work time would read 0.
//
// A tree the sampler saw gets none: each of its issues is observed by its first worker event, or
// works no hour at all (the child that closed where it opened), so its `triage` stretch ends
// before its work time starts, and its rows stay the ones the golden files were recorded over
// (Spec). Nor does an issue no Legion role works (the follow-up a person filed, and
// Spec.Filings' issues): nobody handed it to Legion.
func (s *seeding) handOver(issue, actor string, at time.Time) {
	if s.observed {
		return
	}
	s.event(issue, "issue.updated", actor, `{"status":"todo"}`, at)
}

// ask writes one ask of the issue that the role's session opened and a person answered, which is
// the stretch the facts count as waiting on a person.
//
// The id is a uuid, because every reader of an ask casts it to one: refs/ask_blocks.go's
// askPartRows reads `where s.ask_id = any($1::uuid[])`, and the event stream relay runs that for
// each event it carries, so an id of any other shape stops the relay on every event of this
// history and no event reaches a subscribed page again. It is derived from the issue key rather
// than drawn fresh, so two seedings of one history write one id and a test can name it.
func (s *seeding) ask(issue, role string, opened, answered time.Time) {
	payload := fmt.Sprintf(`{"id":%q}`, askID(issue))
	s.roleEvent(issue, role, "ask.opened", payload, opened)
	s.event(issue, "ask.answered", person, payload, answered)
}

// askID is the id of the one ask this rig writes for an issue: a uuid derived from the issue's
// key under askNamespace, so it is this rig's own and no deployment's ask can carry it.
func askID(issue string) string {
	return uuid.NewSHA1(askNamespace, []byte(issue)).String()
}

// handoff writes one phase handoff of the issue. A handoff is Legion phase work of its own, so
// an issue whose only Legion record is a handoff still has facts.
func (s *seeding) handoff(issue, phase, role string, at time.Time) {
	s.rows.handoffIssues = append(s.rows.handoffIssues, issue)
	s.rows.handoffPhases = append(s.rows.handoffPhases, phase)
	s.rows.handoffAuthors = append(s.rows.handoffAuthors, SessionActor(role, issue))
	s.rows.handoffAt = append(s.rows.handoffAt, at)
	s.carriesPhaseWork(issue)
}

// carriesPhaseWork records the issue as one metrics.ProjectFactsClosed answers an entry for, once
// however many role events and handoffs it carries.
func (s *seeding) carriesPhaseWork(issue string) {
	if s.phaseWork[issue] {
		return
	}
	s.phaseWork[issue] = true
	s.fixture.PhaseWork = append(s.fixture.PhaseWork, issue)
}

// ran records that issue, of Spec.PlannedTree's or Spec.CheckedTree's tree, ran that tree's plan
// from at, the moment its run's work started and the daemon wrote the plan; write stores it as the
// daemon does (planWrite). An issue of any other tree ran no plan this history writes.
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

// planWrite is the plan the daemon writes for the first run of issue whose owner gave a plan of
// steps: the source owner, version 1 of the owner's document, and one task. The plan's id and the
// document's are uuids derived from the issue's key under planNamespace, so two seedings of one
// history write one plan of each issue.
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

// checkerRan records that issue, of Spec.CheckedTree's tree, ran the step of deploymentRole of its
// plan from started to ended, where the run failed and returned the task to the implementer's
// step; write stores it as the daemon does (stepWrite). An issue of any other tree ran no such
// step this history writes.
func (s *seeding) checkerRan(issue string, started, ended time.Time) {
	if s.plan != checkedPlan {
		return
	}
	s.rows.runIssues = append(s.rows.runIssues, issue)
	s.rows.runStarted = append(s.rows.runStarted, started)
	s.rows.runEnded = append(s.rows.runEnded, ended)
}

// stepWrite is the run of the step of deploymentRole of issue's plan as the daemon names it in
// each write of the run: the second step of the task `work` of the plan of its first run
// (checkedSteps, planWrite), with the issue and its project. The run's id is a uuid derived from
// the issue's key under planNamespace, so two seedings of one history write one run of each issue.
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

// observe writes one observation of one field of one issue, as the sampler records a value it
// found had moved.
func (s *seeding) observe(issue, field, value string, at time.Time) {
	s.rows.observeIssues = append(s.rows.observeIssues, issue)
	s.rows.observeFields = append(s.rows.observeFields, field)
	s.rows.observeValues = append(s.rows.observeValues, value)
	s.rows.observeAt = append(s.rows.observeAt, at)
}

// keepObservations counts the observations the sampler recorded (Fixture.Sampled), keeps those a
// publisher of Spec.Coalesce would publish (coalesce), and reads the Fixture's observation fields
// off what it kept (readObservations).
func (s *seeding) keepObservations() {
	s.fixture.Sampled = len(s.rows.observeAt)
	s.coalesce()
	s.readObservations()
}

// coalesce keeps of the observations the ones a daemon publisher that publishes only the last
// value of each field per batch of Spec.Coalesce would publish. It cuts the observations, in time
// order with ties in the order they were recorded, into consecutive batches of Spec.Coalesce, and
// of each batch keeps the last observation of each issue's field, at its own time. The rows it
// keeps stay in the order they were recorded, so the ids the insert gives them, by which a reader
// orders two observations of one moment (metrics' ReadProject reads by observed_at, id), keep
// their order too.
//
// A Spec.Coalesce of zero leaves the rows alone. One runs the same cut, into batches of one, each
// of which keeps its one row, so a cut that kept any other observation than the last of a field
// in its batch would change even that history, and the checks of it that the history of no
// Coalesce passes would fail.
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

// readObservations sets the Fixture's fields that come from the observations off the rows write
// writes, so they answer the history the database holds whether or not coalesce dropped rows:
// how many observations it holds, the oldest of them, the keys each phase observation names and
// the hours each issue held a slot. An issue holds a slot from an observation of a slot number to
// the next `null` of its slot, and a number observed while it holds one keeps the stretch going.
// Every stretch ends: each issue's slot observations are recorded in time order, which coalesce
// keeps, and the last of them is the `null` of its last slot stretch, which coalesce keeps as the
// last value of that field in its batch.
func (s *seeding) readObservations() {
	r := &s.rows
	s.fixture.Observations = len(r.observeAt)
	taken := map[string]time.Time{}
	for row, at := range r.observeAt {
		issue, value := r.observeIssues[row], r.observeValues[row]
		if s.fixture.FirstObserved.IsZero() || at.Before(s.fixture.FirstObserved) {
			s.fixture.FirstObserved = at
		}
		switch r.observeFields[row] {
		case legion.FieldPhase:
			// phases writes each phase with %q, which Unquote reverses.
			phase, _ := strconv.Unquote(value)
			s.fixture.Phases[phase] = append(s.fixture.Phases[phase], issue)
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

// phases writes the phases the sampler recorded of one issue, in the order it recorded them. It,
// slot, claim and waiting write nothing of a tree the sampler never saw (Spec.Unobserved).
func (s *seeding) phases(issue string, at func(float64) time.Time, marks []phaseMark) {
	if !s.observed {
		return
	}
	for _, mark := range marks {
		s.observe(issue, legion.FieldPhase, fmt.Sprintf("%q", mark.phase), at(mark.hour))
	}
}

// slot writes the history of one admission slot: the moment the issue took it, and the moment it
// gave it up. Two rows and not one, because a reader that measures how long the issue held a
// slot needs an end as much as a start. An issue that takes a slot twice holds the two stretches'
// hours together.
func (s *seeding) slot(issue string, index int, taken, released time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.FieldSlot, fmt.Sprintf("%d", index), taken)
	s.observe(issue, legion.FieldSlot, "null", released)
}

// claim writes one role's turn on the issue: the moment the role started to work and the moment
// it stopped, which is the stretch the facts count as time in a turn.
func (s *seeding) claim(issue, role string, started, ended time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.ClaimFieldPrefix+role, `"working"`, started)
	s.observe(issue, legion.ClaimFieldPrefix+role, `"idle"`, ended)
}

// deploymentRole is the role the deployment defines whose step Spec.DeploymentStep writes: a name
// of the role grammar and none of Legion's own, as a deployment's `roles` key is.
const deploymentRole = "checker"

// stepRole writes the role of the step the issue ran at `step` (legion.FieldStepRole): role from
// the moment the step started, and `null` from the moment it left the step, which is what the
// sampler records of an issue that runs no such step. The metrics put the step's hours on that
// role's bar by it.
func (s *seeding) stepRole(issue, role string, started, ended time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.FieldStepRole, fmt.Sprintf("%q", role), started)
	s.observe(issue, legion.FieldStepRole, "null", ended)
}

// waiting writes the wait the daemon recorded of the issue: the wait a read found while the
// person still held it, and the same wait answered.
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

// write stores everything the trees built, one statement per table. Each statement takes its
// table's columns as arrays and unnests them. Without plans or runs, a history of thousands of
// rows costs ten round trips rather than thousands: the read of the database's catalog, the
// project's row, the issues, the pull requests, insertEvents' read of whether the database has a
// keyword fill and its insert of the events, the handoffs, and the observations' transaction of
// three (its begin, one batch of the lock and the insert, and its commit). A history with no pull
// request skips that insert and costs nine. Spec.PlannedTree's and Spec.CheckedTree's plans, and
// Spec.CheckedTree's runs, add one transaction of their own: its begin and commit, five round
// trips per plan and ten per run. Each workflowstore.PutPlan and each of a run's two PutStep calls
// sends a node insert, a locking read, an attributes update, a tuples insert and a notification.
// A plan and a run are each a node with its tuples and only PutPlan and PutStep write one. The
// project's row is kept where it exists already; one it makes names alice, the
// history's person, as its default assignee, the column every project fills (store migration
// 20261111210103). Each issue's last_seq is the seq of
// the last event written of it, 0 for one with none: an event the server writes takes the issue's
// last_seq + 1, and events_issue_key_seq_key holds one event to each, so an issue left at 0 beside
// events 1..n would refuse the next write the API makes to it.
//
// Two reads of the database's schema each change one statement. The catalog read, made before
// anything is written, decides the pull requests' insert: whether delivery_pull_requests holds the
// two trailer-key columns store migration 20261128154633 added, attribution_body_trailer_keys and
// attribution_commit_trailer_keys. This head's schema holds both, and a base of main older than
// that migration, such as the one evalbench's -base loads, neither, so there the pull requests'
// insert leaves them out. A table holding one of the two is neither schema, and where the history
// holds a pull request, write refuses it before it writes a row.
//
// The events go in through insertEvents, the one insert into events this package holds. Its own
// read, made after the project, the issues and the pull requests are written and just before the
// events' insert, decides whether that insert also nulls a keyword fill's stored reach (its doc
// says why).
func (s *seeding) write(ctx context.Context, pool *store.Pool) error {
	exec := func(what, statement string, args ...any) error {
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			return fmt.Errorf("write the %s of %s: %w", what, s.spec.Project, err)
		}
		return nil
	}
	var bodyTrailers, commitTrailers bool
	if err := pool.QueryRow(ctx, `
		select exists (select 1 from pg_attribute where attrelid = to_regclass('public.delivery_pull_requests')
				and attname = 'attribution_body_trailer_keys' and not attisdropped),
			exists (select 1 from pg_attribute where attrelid = to_regclass('public.delivery_pull_requests')
				and attname = 'attribution_commit_trailer_keys' and not attisdropped)`).Scan(&bodyTrailers, &commitTrailers); err != nil {
		return fmt.Errorf("read whether the pull requests hold their trailer keys: %w", err)
	}
	if len(s.rows.prRepos) > 0 && bodyTrailers != commitTrailers {
		held, lacked := "attribution_body_trailer_keys", "attribution_commit_trailer_keys"
		if commitTrailers {
			held, lacked = lacked, held
		}
		return fmt.Errorf("write the pull requests of %s: delivery_pull_requests holds %s and not %s, where this head's schema holds both and a base older than store migration 20261128154633 neither",
			s.spec.Project, held, lacked)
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
	// The pull requests of Spec.Merged, each naming its issue as the attribution read would (its
	// title's key) and naming no trailer, so nothing later reads it again. A history with none
	// writes no row. Where delivery_pull_requests lacks the two trailer-key columns (a base older
	// than store migration 20261128154633, as the catalog read found), the insert names the four
	// inputs that base has; its backfill reads a row again only where the title keys are null.
	if len(s.rows.prRepos) > 0 {
		trailerColumns, trailerValues := "", ""
		if bodyTrailers {
			trailerColumns, trailerValues = `,
				attribution_body_trailer_keys, attribution_commit_trailer_keys`, `, '{}', '{}'`
		}
		if err := exec("pull requests", `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key,
				attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys`+trailerColumns+`)
			select repo, number, title, url, 'legion-bot', opened, merged, issue, array[issue], '{}', '{}', '{}'`+trailerValues+`
			from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::timestamptz[])
				as seeded(repo, number, title, url, issue, opened, merged)`,
			s.rows.prRepos, s.rows.prNumbers, s.rows.prTitles, s.rows.prURLs, s.rows.prIssues,
			s.rows.prCreated, s.rows.prMerged); err != nil {
			return err
		}
	}
	if err := insertEvents(ctx, pool, s.rows.eventRows); err != nil {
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
	// Spec.PlannedTree's and Spec.CheckedTree's plans, each written as the daemon writes it, by
	// the project's daemon session at the moment its run's work started, and then each run of
	// Spec.CheckedTree's checker as the daemon writes it: its start at the moment it started, and
	// its end, failed and returned to the implementer's step, at the moment it ended.
	if len(s.rows.planIssues) > 0 {
		daemon := model.Actor{Kind: "session", ID: ciphertoken.LegionDaemonSessionPrefix + s.spec.Project}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			for index, issue := range s.rows.planIssues {
				if _, err := workflowstore.PutPlan(ctx, tx, s.planWrite(issue, s.rows.planSteps[index]), daemon, s.rows.planAt[index]); err != nil {
					return err
				}
			}
			for index, issue := range s.rows.runIssues {
				started := s.stepWrite(issue)
				started.StartedAt = new(s.rows.runStarted[index])
				if _, err := workflowstore.PutStep(ctx, tx, started, daemon, s.rows.runStarted[index]); err != nil {
					return err
				}
				ended := s.stepWrite(issue)
				ended.Result, ended.ReturnedTo, ended.EndedAt = new(workflowstore.ResultFailed), new(1), new(s.rows.runEnded[index])
				if _, err := workflowstore.PutStep(ctx, tx, ended, daemon, s.rows.runEnded[index]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("write the plans and runs of %s: %w", s.spec.Project, err)
		}
	}
	// The observations go in as every insert into legion_observations does: under the observations'
	// lock (legion.QueueLockObservations), held to its own transaction's commit, since a history
	// loaded into a serving database lands beside the Legion state intake's writes, and the Legion
	// facts consumer pages the table by id.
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

// eventWriter is what insertEvents writes through: the pool Write writes a history through, or the
// transaction WriteOneTreeCases writes its cases in.
type eventWriter interface {
	legion.Execer
	legion.RowQueryer
}

// insertEvents writes events in one statement, which takes their columns as arrays and unnests
// them. It is the one insert into events this package holds, which api's
// TestOnlyTheBrokerInsertsEvents counts (legionTestEventInserts): Write's history and
// WriteOneTreeCases' cases both go in through it. Each event carries the seq its caller gave it,
// and the caller keeps the issue's last_seq at the seq of its last event.
//
// The events are dated in the history's past. A keyword fill serving the database, as a server
// does when a command loads a history into it through Write, may have stored a reach above
// those dates, which says that every event up to it has its keyword rows. Its batches would then
// log each of these events as a breach of that reach. So where the database has the fill's cursor
// table (this head's schema; the base head's lacks it), the events statement also nulls the
// stored reach. The table's migration (20261120021308) names only a reset of the event log as
// lowering the reach; a seed of events dated in the past is a second case. The reach is nulled in
// the same statement as the insert, and so in the same transaction, so no fill batch can store a
// reach between the two. The fill computes the reach again once the events are committed.
func insertEvents(ctx context.Context, writer eventWriter, events eventRows) error {
	statement := `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue, seq, kind, actor::jsonb, payload::jsonb, false, at
		from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[], $6::timestamptz[])
			as seeded(issue, seq, kind, actor, payload, at)`
	var keywordFill bool
	if err := writer.QueryRow(ctx, `select to_regclass('public.search_text_versions_fill') is not null`).Scan(&keywordFill); err != nil {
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
