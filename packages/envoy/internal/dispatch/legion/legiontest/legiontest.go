// Package legiontest seeds one project's Legion history into a Dispatch database and answers
// what it wrote.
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
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legionseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

// askNamespace is the uuid namespace every ask id this rig writes is derived under (askID), so
// the ids are deterministic, are this rig's own, and read as the uuid every reader of an ask
// casts them to.
var askNamespace = uuid.MustParse("6f1b4b0e-2f1a-4a5f-9a3d-8c7c1f0b2d41")

// commentNamespace is the uuid namespace every comment id this rig writes is derived under
// (CommentID), as askNamespace is the asks'.
var commentNamespace = uuid.MustParse("cd835789-4cf8-41e1-9b33-90c563970371")

const (
	// defaultProject is the project a Spec that names none is written under. The key is what
	// projects.key admits, an upper-case letter and up to nine letters or digits. A caller reads
	// the project it got back off the Fixture, so the name itself is this package's own.
	defaultProject = "LEGION"

	// issuesPerTree is the root and the five children one tree writes. Every one of them but
	// the follow-up a person filed carries Legion phase work.
	issuesPerTree = 6

	// treeSpan is how long before the history's end the first tree opens. Each later tree opens
	// treeSpacing before the tree before it, so the trees overlap as a project's trees do, and the
	// whole window is treeSpan plus one treeSpacing per tree.
	treeSpan    = 60 * time.Hour
	treeSpacing = time.Hour

	// slotCap is how many slot numbers the roots share out. A root takes index%slotCap and the
	// child it files first takes slotCap plus that, so one tree holds two numbers and the
	// history uses eight. Two roots slotCap trees apart take one number between them, and the
	// stretches they hold it over overlap, so the number alone never says which issue held it.
	slotCap = 4
)

// person is the actor of every write a person made in the history.
const person = `{"kind":"user","id":"alice"}`

// Spec is the history Write writes: the project the issues belong to, how many trees of a root
// and its children it holds, and the moment the history ends. An empty Project takes the package's
// own, and a zero Now takes this moment. The other fields are off where zero.
type Spec struct {
	Project string
	Trees   int
	Now     time.Time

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
	// children) a merged pull request naming it, merged an hour before its close.
	Merged bool
	// Filings has each tree's Legion sessions file three issues besides the architect's own: the
	// implemented child's implementer one into the tree after its first implementer event, the
	// reviewed child's reviewer one with no parent, and the project's controller one. A person
	// closes each an hour after it is filed, and no Legion role works it. They are numbered after
	// every tree's issues, so the trees keep their numbers.
	Filings bool
	// AwaitingChildren has each observed root spend hours 40 to 48 of its history in
	// `awaiting_children` before returning to `accepting` at hour 48. Its open child is still in
	// `testing` from hour 40 to 44 and sits `held` from hour 44 on with every other child closed.
	AwaitingChildren bool
}

// Fixture is what Write wrote, in the terms a caller asserts against.
type Fixture struct {
	// Project is the project every issue below belongs to.
	Project string
	// Keys is every issue of the history, in the order Write wrote them, tree by tree: each
	// tree's root, then its five children, then, under Spec.Filings, the three issues Filings
	// writes for that tree (its implementer's, its reviewer's and the controller's). Those three
	// are numbered after every tree's issues, so under Filings the keys need not be in number order.
	Keys []string
	// Roots is each tree's root, in the same order.
	Roots []string
	// Open is the keys of the issues that never closed.
	Open []string
	// From and To are the two ends of the window the history falls in. To is the Spec's own Now.
	From, To time.Time
}

// Summary is one line naming the history and its counts, which Seed logs.
func (f Fixture) Summary() string {
	return fmt.Sprintf("seeded %s: %d issues, %d open, from %s to %s",
		f.Project, len(f.Keys), len(f.Open),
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

// build makes the rows of the history spec names, and the Fixture that answers them, and writes
// nothing, so a check of the rows alone needs no database.
func build(spec Spec) *seeding {
	if spec.Project == "" {
		spec.Project = defaultProject
	}
	if spec.Now.IsZero() {
		spec.Now = time.Now().UTC()
	}
	run := &seeding{
		spec:   spec,
		seq:    map[string]int32{},
		titles: map[string]string{},
		fixture: Fixture{
			Project: spec.Project,
			From:    spec.Now.Add(-(treeSpan + time.Duration(spec.Trees)*treeSpacing)),
			To:      spec.Now,
		},
	}
	for index := range spec.Trees {
		run.tree(index)
	}
	return run
}

// seeding is one run of Write: the spec it was given, what it has written so far, the next event
// sequence number of each issue, which events.seq is unique on, the title it wrote each issue
// with, and whether the sampler saw the tree it is writing.
type seeding struct {
	spec     Spec
	fixture  Fixture
	rows     rows
	seq      map[string]int32
	titles   map[string]string
	observed bool
}

// rows is the five tables one seed writes beside its project's row (issues, the pull requests,
// events, handoffs and observations), each held as the columns of one batched insert (the events'
// as eventRows).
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
}

// eventRows is the events one insert writes (insertEvents), each held as a column of it.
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
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, "s-"+role+"-"+issue, "Legion "+role+" · "+issue)
}

// phaseMark is one phase the sampler recorded of an issue, and how many hours into its tree's
// history it recorded it.
type phaseMark struct {
	hour  float64
	phase string
}

// tree writes one root and its five children: one Legion tree from the architect's first comment
// to the merger's close. Under Spec.Filings it also writes the three issues its sessions file,
// numbered after every tree's issues, two of them with no parent and in no tree.
//
// Of the five children the first is implemented, tested and sent back once. The second is
// reviewed and merged, and a person answered an ask of it. The third never closed, and it sat
// parked for six hours. The fourth recorded its one handoff at the moment it closed. The fifth is
// a follow-up a person filed and no Legion role worked.
func (s *seeding) tree(index int) {
	start := s.spec.Now.Add(-(treeSpan + time.Duration(index)*treeSpacing))
	at := func(hours float64) time.Time {
		return start.Add(time.Duration(hours * float64(time.Hour)))
	}
	number, extra := s.numbers(index)
	// The oldest Spec.Unobserved trees are the ones the sampler never saw.
	s.observed = index < s.spec.Trees-s.spec.Unobserved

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

	// The child the architect filed first: implemented, tested, sent back once and reviewed
	// again. It holds a slot of its own, which is what keeps a reader from taking every slot
	// holder for a root.
	implemented := s.issue(number+1, "An implemented child", root, 2, at(2), new(at(24)))
	s.event(implemented, "issue.created", SessionActor("architect", root), filing(root), at(2))
	s.handOver(implemented, SessionActor("architect", root), at(3))
	s.roleEvent(implemented, "implementer", "comment.created", `{"status":"in_progress"}`, at(4))
	s.handoff(implemented, "implement", "implementer", at(12))
	// Under Spec.InBacklogOrIcebox a person puts an even tree's implemented child in `icebox`
	// between its implementer's handoff and its tester.
	icebox := s.spec.InBacklogOrIcebox && index%2 == 0
	if icebox {
		s.event(implemented, "issue.updated", person, `{"status":"icebox"}`, at(12))
		s.event(implemented, "issue.updated", person, `{"status":"in_progress"}`, at(14))
	}
	s.roleEvent(implemented, "tester", "comment.created", `{}`, at(14))
	s.handoff(implemented, "test", "tester", at(15))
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
		phaseMark{24, legion.PhaseDone},
	)
	s.phases(implemented, at, implementedPhases)

	// The child a reviewer and a merger took through: a person answered its ask, and it is the
	// one issue of the tree that reaches all three of the merger's phases.
	reviewed := s.issue(number+2, "A reviewed child", root, 2, at(5), new(at(40)))
	s.event(reviewed, "issue.created", SessionActor("architect", root), filing(root), at(5))
	s.handOver(reviewed, SessionActor("architect", root), at(6))
	s.roleEvent(reviewed, "implementer", "comment.created", `{"status":"in_progress"}`, at(10))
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

	// The child nobody closed. It ends in `held`, the one phase that leaves its root free
	// to accept and to merge while the child is still open.
	open := s.issue(number+3, "An open child", root, 2, at(8), nil)
	s.fixture.Open = append(s.fixture.Open, open)
	s.event(open, "issue.created", SessionActor("architect", root), filing(root), at(8))
	s.handOver(open, SessionActor("architect", root), at(9))
	s.roleEvent(open, "implementer", "comment.created", `{"status":"in_progress"}`, at(12))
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

	// The child whose one handoff is the moment it closed. The sampler never saw it, so the
	// handoff alone is its Legion phase work.
	instant := s.issue(number+4, "A child that closed where it opened", root, 3, at(46), new(at(46)))
	s.event(instant, "issue.created", person, `{"status":"triage"}`, at(46))
	s.handOver(instant, person, at(46))
	s.handoff(instant, "implement", "implementer", at(46))
	s.event(instant, "issue.closed", person, `{"status":"done"}`, at(46))

	// The follow-up a person filed and closed. No role session wrote on it and it carries no
	// handoff, so it has no Legion phase work.
	untouched := s.issue(number+5, "A follow-up nobody worked", root, 3, at(48), new(at(52)))
	s.event(untouched, "issue.created", person, `{"status":"triage"}`, at(48))
	s.event(untouched, "issue.closed", person, `{"status":"done"}`, at(52))

	// Under Spec.Filings, three filings of the tree's sessions, each numbered after every tree's
	// issues (numbers) and closed by a person an hour after it was filed.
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
	}
}

// filingsPerTree is how many issues Spec.Filings files in each tree.
const filingsPerTree = 3

// numbers is the first issue number of the tree at index and the first number of the issues
// Spec.Filings files in it. The trees take the numbers from Spec.IssueOffset+1 in index order,
// and the filings the numbers after every tree's issues.
func (s *seeding) numbers(index int) (tree, filed int) {
	after := s.spec.IssueOffset + s.spec.Trees*issuesPerTree
	return s.spec.IssueOffset + index*issuesPerTree + 1, after + index*filingsPerTree + 1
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
// which api's NewIssueEventPayload writes too. For a comment they are its id (CommentID), its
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
}

// handOver writes the status write that hands an issue of a tree the sampler never saw
// (Spec.Unobserved) to Legion, as an issue reaches Legion in production
// (docs/site/src/content/docs/legion/concepts.md, "Admission and the `legion` label"): its move
// from `triage` to `todo`, by whoever hands it over, a person for an issue a person filed and the
// tree's architect for a child it filed and releases.
func (s *seeding) handOver(issue, actor string, at time.Time) {
	if s.observed {
		return
	}
	s.event(issue, "issue.updated", actor, `{"status":"todo"}`, at)
}

// ask writes one ask of the issue that the role's session opened and a person answered.
//
// The id is a uuid, because every reader of an ask casts it to one: refs/ask_blocks.go's
// askPartRowsStatement reads `where s.ask_id = any($1::uuid[])`, and the event stream relay runs
// that for each event it carries, so an id of any other shape stops the relay on every event of
// this history and no event reaches a subscribed page again. It is derived from the issue key rather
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

// handoff writes one phase handoff of the issue, which is Legion phase work of its own.
func (s *seeding) handoff(issue, phase, role string, at time.Time) {
	s.rows.handoffIssues = append(s.rows.handoffIssues, issue)
	s.rows.handoffPhases = append(s.rows.handoffPhases, phase)
	s.rows.handoffAuthors = append(s.rows.handoffAuthors, SessionActor(role, issue))
	s.rows.handoffAt = append(s.rows.handoffAt, at)
}

// observe writes one observation of one field of one issue, as the sampler records a value it
// found had moved.
func (s *seeding) observe(issue, field, value string, at time.Time) {
	s.rows.observeIssues = append(s.rows.observeIssues, issue)
	s.rows.observeFields = append(s.rows.observeFields, field)
	s.rows.observeValues = append(s.rows.observeValues, value)
	s.rows.observeAt = append(s.rows.observeAt, at)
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
// gave it up.
func (s *seeding) slot(issue string, index int, taken, released time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.FieldSlot, fmt.Sprintf("%d", index), taken)
	s.observe(issue, legion.FieldSlot, "null", released)
}

// claim writes one role's turn on the issue: the moment the role started to work and the moment
// it stopped.
func (s *seeding) claim(issue, role string, started, ended time.Time) {
	if !s.observed {
		return
	}
	s.observe(issue, legion.ClaimFieldPrefix+role, `"running"`, started)
	s.observe(issue, legion.InTurnFieldPrefix+role, `true`, started)
	s.observe(issue, legion.InTurnFieldPrefix+role, `false`, ended)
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
// table's columns as arrays and unnests them rather than sending a statement per row. The
// project's row is kept where it exists already; one it makes names alice, the history's person,
// as its default assignee, the column every project fills (store migration 20261111210103). Each
// issue's last_seq is the seq of the last event written of it, 0 for one with none: an event the
// server writes takes the issue's last_seq + 1, and events_issue_key_seq_key holds one event to
// each, so an issue left at 0 beside events 1..n would refuse the next write the API makes to it.
//
// The events go in through insertEvents, in a transaction of their own. It takes the writer's
// xid before drawing an event id and also nulls a keyword fill's stored reach (its doc says why).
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
	// The pull requests of Spec.Merged, each naming its issue as the attribution read would (its
	// title's key) and naming no trailer, so nothing later reads it again. A history with none
	// writes no row.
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
	// The observations go in as every insert into legion_observations does: under the observations'
	// lock (legion.QueueLockObservations), held to its own transaction's commit, since a history
	// loaded into a serving database lands beside the Legion state intake's writes.
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		var locks advisorystore.Batch
		legion.QueueLockObservations(batch, &locks)
		store.QueueExec(batch, "write the observations of "+s.spec.Project, legionseed.Many,
			s.spec.Project, s.rows.observeIssues, s.rows.observeFields, s.rows.observeValues,
			s.rows.observeAt)
		return locks.Send(ctx, tx, batch).Close()
	})
}

// insertEvents writes events in one statement, which takes their columns as arrays and unnests
// them. Each event carries the seq its caller gave it, and the caller keeps the issue's last_seq at
// the seq of its last event.
//
// Its keyword-fill read takes writer's transaction id before the insert draws any event id,
// as events.Broker.Append does, so the horizon can date the writer.
//
// The events are dated in the history's past. A keyword fill serving the database, as a server
// does when a command loads a history into it through Write, may have stored a reach above
// those dates, which says that every event up to it has its keyword rows. Its batches would then
// log each of these events as a breach of that reach. So where the database has the fill's cursor
// table, the events statement also nulls the stored reach. The table's migration (20261120021308) names only a reset of the event log as
// lowering the reach; a seed of events dated in the past is a second case. The reach is nulled in
// the same statement as the insert, and so in the same transaction, so no fill batch can store a
// reach between the two. The fill computes the reach again once the events are committed.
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
