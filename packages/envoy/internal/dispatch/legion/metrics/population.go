// Package metrics computes the Legion measures — work time to merge, phase time by worker type,
// rework, and splitting and follow-ups (dispatch://INFRA-1077, the spec's "The four Legion
// metrics" and "Rule details"), and slot wait and idle time by role (dispatch://INFRA-2916, D3):
// each issue's facts, and the six folds over the day parts built from those facts (folds.go).
//
// It is split the way api/delivery_pipeline.go is split: ReadProject and ReadIssues make every
// database read a computation needs, and ProjectFactsClosed and ProjectFilings turn that
// population into the facts and touch nothing, so every reader of the facts shares one body
// rather than two implementations of the rules.
//
// Two disciplines run through it:
//
//   - The daemon's state is read loosely. What Dispatch holds of it is legion_observations, whose
//     fields are legion/state.go's; a field a daemon never sent is a field this package has no
//     observation of, never an assumption, and one it stopped sending has a `null` observation
//     from the read that no longer carried it. An issue's tree comes from the daemon's own `tree`
//     where a read carried one (dispatch://INFRA-980 adds it) and from the parent chain
//     otherwise, so nothing here takes a slot holder for a root.
//   - The precedence of the phase-time segments lives in exactly one ordered list, segments.go's
//     `precedence`, and each segment is one function.
package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

var askTurnEventTypes = []string{"ask.opened", "ask.handed_back", "ask.answered", "ask.resolved"}

// askTurnsStatement is readAskTurns' statement, with askTurnEventTypes written as SQL literals
// once: a partial index's predicate cannot be proven from `type = any($2)` under a generic plan,
// so the statement writes the literal `in (...)` list that matches events_issue_ask_turns and
// takes one argument.
var askTurnsStatement = `
	select issue_key, created_at, type, coalesce(payload->>'id', ''), coalesce(actor->>'id', ''),
		coalesce(actor->>'kind', '')
	from events
	where issue_key = any($1::text[]) and type in ` + sqlStringList(askTurnEventTypes) + `
	order by created_at, id`

func sqlStringList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = store.QuoteLiteral(value)
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

// Mark is one value of one field as of a moment: an observation Dispatch recorded, or a status
// an event snapshotted. The value of an observation is the JSON text legion_observations holds; a
// status's is the status itself.
type Mark struct {
	At    time.Time
	Value string
}

// Handoff is one handoffs row: which phase's handoff, which version, and when it was recorded.
type Handoff struct {
	Phase   string
	Version int
	At      time.Time
}

// StepRun is one run of a step of a role the issue's plan defines, as Dispatch holds it
// (workflowstore's step node): its role, its start and its end, nil while it runs, and whether it
// failed and returned its task to an earlier step. The fallback timeline reads it as that role's
// time at `step` (fallbackMarks), since the event log holds no handoff of such a role and the
// `in_progress` the workflow writes as the step starts reads as a send-back.
type StepRun struct {
	Role     string
	Start    time.Time
	End      *time.Time
	Returned bool
}

// RunPlan is one version of the plan a run of the issue ran from, as Dispatch holds it
// (workflowstore's plan node): when that version was written, and the roles of its one
// task's steps, in the task's order (`acceptance` for `acceptance:owner`). Steps is empty for a
// plan whose tasks are not exactly one, which the fallback timeline reads as the default steps.
type RunPlan struct {
	Made  time.Time
	Steps []string
}

// Issue is one issue of the population with every fact the rules read of it.
type Issue struct {
	Key       string
	Parent    string
	CreatedAt time.Time
	ClosedAt  *time.Time

	// Tree is the issue's tree root as the daemon named it, from the `tree` field
	// dispatch://INFRA-980 adds to each issue of `GET /legion/v1/state`, where a read carried
	// one. Every issue of the project carries the newest one Dispatch recorded, whether or
	// not the window's observation read covered the issue (readObservations, fillReportedTrees).
	// Empty is "no read named one", which is every daemon before that change: TreeRoot then
	// walks the parent chain. Nothing reads a slot to decide a root.
	Tree string

	Children []string

	FirstRoleEvent map[string]time.Time

	Handoffs []Handoff

	StatusMarks []Mark

	Runs []StepRun

	RunTuples int64

	Plans []RunPlan

	PlanTuples int64

	Observed map[string][]Mark

	AskTurns []Span

	MergedAt *time.Time
}

// Filed is one issue a Legion session created, as metric 4 classes it: the issue, the moment, and
// the session's own title parsed into the role and issue (or controller) that filed it. The parent
// and ancestors are the ones the issue had at its `issue.created` event, not the ones it has now.
// The class is read off the parent alone, by walking the chain above it: Dispatch writes an empty
// `ancestors` for an issue filed under a child, so the list is recorded as the event carried it
// and no rule turns on it (the spec's "Rule details — The tree of a filed issue").
type Filed struct {
	Key       string
	At        time.Time
	Session   string
	Filer     legion.SessionTitle
	Parent    string
	Ancestors []string
}

// Population is every fact one computation of the facts reads, from the project's beginning to
// To, the moment an open issue's hours run to. From is the zero time for ReadProject and
// ReadIssues, and is set only by test fixtures that narrow windowOf.
type Population struct {
	Project string
	From    time.Time
	To      time.Time

	Issues map[string]*Issue
	Keys   []string

	Filed []Filed

	reported  map[string]string
	phaseWork map[string]struct{}

	// Admission is the daemon's admission block as the newest good read recorded it, read in the
	// one snapshot the reported set and the scope's observations are read in (readReported), so
	// a reader that numbers the waiting line from it reads the block of the moment the issues'
	// phases and slots are of (dispatch://INFRA-1077's b1d6bd0512, "one answer reads one
	// snapshot"). It is nil where no read recorded one, where the newest good read no longer
	// carried it (its newest row is `null`), and where the row holds a value of another shape.
	Admission *legion.Admission

	askTurns []askTurn
}

// ReadProject is the population of every issue of the project, open or closed, up to now: what
// the per-issue facts read (factsOf). Its window runs from the beginning to now, so an open
// issue's hours run to now, and its scope is every issue of the project. Its filings are every
// issue a Legion session of the project ever filed (ProjectFilings), whose filers are issues of
// the project and so inside that scope. Its phase work is the whole log's (legion.PhaseWorkKeys):
// it is the read a build makes once per project, and its walks may ask about any issue.
func ReadProject(ctx context.Context, pool *store.Pool, project string, now time.Time) (*Population, error) {
	return read(ctx, pool, project, now, nil, readers{
		filed: func(ctx context.Context, p *Population) error {
			return p.readFiled(ctx, pool, project, now)
		},
		scope:  func(p *Population) []string { return p.Keys },
		placed: func(*Population, []string) []string { return nil },
		phaseWork: func(ctx context.Context, _ []string) (map[string]struct{}, error) {
			return legion.PhaseWorkKeys(ctx, pool)
		},
	}.readWhole(project))
}

// ReadIssues is the population the facts of the named issues are recomputed from, so a consumer
// can recompute one issue without reading a whole project's event history. Its scope is wider
// than the keys asked for: it is every issue the trees of those keys reach by the one tree rule
// (treeScopeKeys), because an issue's own hours read the issues above it and the issues below it
// (segments.go measures a root's waiting on children from its children's spans).
//
// It holds those trees and nothing else of the project: the issues and the daemon's report of
// them are read for the issues the database's walk of the trees chooses (readScopeIssues,
// legion.ReadCurrentOf), and not for every issue of the project, so a computation of one tree of a
// project of 9,000 issues reads one tree's rows. Every question the computation asks of an issue
// it does not hold has the answer a whole read gives (readScopeIssues says why).
//
// filed names the filed issues whose filings are read with it (readFiledIssues), the ones a
// Legion session of the project filed among them, and the scope holds the issue each filer was
// working as well, because a filing's class and its filer's phase read that issue's timeline
// (classify). The facts of the keys asked for are the same whatever the scope adds around them.
//
// Its phase work is read for the issues its tree walks can ask about alone (placedKeys,
// legion.PhaseWorkOf), by the issues' own rows, and never over the whole log: a pass of the
// facts consumer makes this read for each project it computes, and the whole log's read cost it
// about 730 ms a call at ten times INFRA's rate (dispatch://INFRA-2916, round 15's cost design).
// Each issue it reads carries the answer the whole log gives it (legion.PhaseWorkOf), and every
// question the computation asks of an issue it did not read has the same answer either way
// (placedKeys), so the facts and the filings are the ones ReadProject computes.
//
// kept is the inputs the consumer holds of each issue between its computations (Kept), nil for a
// computation that holds none and keeps none. The issues of the scope kept holds are not read:
// their inputs come from kept, with the observations written since kept's last computation added
// (readObservationsSince), and each read by key reads the issues kept does not hold that part of.
// An issue's inputs come out the same either way, so the population, and the facts and filings
// computed from it, are the ones a computation that keeps nothing reads (Kept, "rows").
func ReadIssues(ctx context.Context, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *Kept) (*Population, error) {
	return read(ctx, pool, project, now, kept, narrowReaders(pool, project, keys, filed))
}

// ReadIssuesWhole is ReadIssues of the same keys, filings and kept inputs, with the project's
// issues and the daemon's report of them read whole (readers.readWhole) in place of the walk of
// the keys' trees: the population holds every issue of the project, and its scope, its phase work
// and the facts and filings computed from it are ReadIssues'. It is the read a computation of so
// many keys takes that the walk of their trees would cost more than the two whole reads
// (legionfacts' readsWhole): each issue the walk reaches costs it several index probes, and a
// whole read of the project's issues one scan.
func ReadIssuesWhole(ctx context.Context, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *Kept) (*Population, error) {
	return read(ctx, pool, project, now, kept, narrowReaders(pool, project, keys, filed).readWhole(project))
}

func narrowReaders(pool *store.Pool, project string, keys, filed []string) readers {
	seeds := func(p *Population) []string { return slices.Concat(keys, p.filerKeys()) }
	return readers{
		filed: func(ctx context.Context, p *Population) error {
			return p.readFiledIssues(ctx, pool, project, filed)
		},
		issues: func(ctx context.Context, tx pgx.Tx, p *Population) error {
			return p.readScopeIssues(ctx, tx, project, seeds(p), p.filedKeys())
		},
		current: func(ctx context.Context, tx pgx.Tx, p *Population) (legion.Current, error) {
			return legion.ReadCurrentOf(ctx, tx, project, p.Keys)
		},
		scope:  func(p *Population) []string { return p.treeScopeKeys(seeds(p)) },
		placed: func(p *Population, scope []string) []string { return p.placedKeys(scope) },
		phaseWork: func(ctx context.Context, placed []string) (map[string]struct{}, error) {
			return legion.PhaseWorkOf(ctx, pool, placed)
		},
	}
}

type readers struct {
	filed     func(ctx context.Context, p *Population) error
	issues    func(ctx context.Context, tx pgx.Tx, p *Population) error
	current   func(ctx context.Context, tx pgx.Tx, p *Population) (legion.Current, error)
	scope     func(*Population) []string
	placed    func(p *Population, scope []string) []string
	phaseWork func(ctx context.Context, placed []string) (map[string]struct{}, error)
}

func (of readers) readWhole(project string) readers {
	of.issues = func(ctx context.Context, tx pgx.Tx, p *Population) error { return p.readIssues(ctx, tx, project) }
	of.current = func(ctx context.Context, tx pgx.Tx, _ *Population) (legion.Current, error) {
		return legion.ReadCurrent(ctx, tx, project)
	}
	return of
}

func read(ctx context.Context, pool *store.Pool, project string, to time.Time, kept *Kept, of readers) (*Population, error) {
	population := &Population{Project: project, To: to, Issues: map[string]*Issue{}}
	if err := of.filed(ctx, population); err != nil {
		return nil, err
	}
	sampled, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := pool.BeginTx(sampled, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the read of %s's Legion observations: %w", project, err)
	}
	defer tx.Rollback(sampled)
	// The issues and readReported run here, before the scope is chosen, and not in the group
	// below: the scope is chosen from their answer. The rule that places an issue in a tree reads
	// the daemon's `tree` first and the parent chain only where no daemon named one
	// (legion.TreeChain), so a scope chosen before readReported would hold a seed's parent chain
	// and not the tree a `tree` observation names. fillReportedTrees follows it at once, because
	// Issue.Tree is where the walk and the scope both read that answer.
	if err := of.issues(sampled, tx, population); err != nil {
		return nil, err
	}
	if err := population.readReported(sampled, tx, of.current); err != nil {
		return nil, err
	}
	population.fillReportedTrees()
	keys := of.scope(population)
	placed := of.placed(population, keys)
	kept.age(project, slices.Concat(keys, placed), to)
	plan := kept.plan(project, keys, placed)
	// Each read by key reads the issues plan holds cold for its part, and none where it holds
	// none: a computation whose consumer holds every input its scope reads sends none of them.
	cold := func(keys []string, read func(ctx context.Context, keys []string) error) func(context.Context) error {
		return func(ctx context.Context) error {
			if kept != nil && len(keys) == 0 {
				return nil
			}
			return read(ctx, keys)
		}
	}
	var since []keptMark
	var through int64
	if err := poolguard.ReadSideBySide(ctx,
		cold(plan.keyed, func(ctx context.Context, keys []string) error { return population.readRoleEvents(ctx, pool, keys) }),
		cold(plan.keyed, func(ctx context.Context, keys []string) error { return population.readStatusMarks(ctx, pool, keys) }),
		cold(plan.keyed, func(ctx context.Context, keys []string) error { return population.readAskTurns(ctx, pool, keys) }),
		cold(plan.keyed, func(ctx context.Context, keys []string) error { return population.readHandoffs(ctx, pool, keys) }),
		cold(plan.keyed, func(ctx context.Context, keys []string) error { return population.readRuns(ctx, pool, keys) }),
		cold(plan.keyed, func(ctx context.Context, keys []string) error { return population.readPlans(ctx, pool, keys) }),
		func(ctx context.Context) (err error) {
			since, through, err = population.readSampled(ctx, tx, project, kept != nil, plan)
			return err
		},
		cold(plan.keyed, func(ctx context.Context, keys []string) error { return population.readMergeTimes(ctx, pool, keys) }),
		cold(plan.phase, func(ctx context.Context, keys []string) (err error) {
			population.phaseWork, err = of.phaseWork(ctx, keys)
			return err
		}),
	); err != nil {
		return nil, err
	}
	if kept != nil {
		kept.keep(project, population, plan, since, through, keys, placed)
	}
	population.linkTrees()
	population.keepTreeAsks()
	return population, nil
}

func (p *Population) readIssues(ctx context.Context, q store.Queryer, project string) error {
	return p.readIssueRows(ctx, q, project, `
		select key, parent_key, created_at, closed_at
		from issues
		where project_key = $1
		order by key
	`, project)
}

// readScopeIssues reads the issues a narrow read holds (ReadIssues), chosen by one walk of the
// project's trees in the database (scopeIssuesStatement), so the read holds a few trees of a large
// project and reads none of its other issues:
//
//   - the scope of seeds (treeScopeKeys): each seed, every issue above it by the one tree step
//     (legion.TreeAbove), each issue whose reported tree names the key a seed's climb ends on by a
//     reported tree where the project holds no issue of that key, and every issue below a reached
//     issue by that step, however deep;
//   - each filed issue of filed and every issue above it by the same step, which placedKeys
//     climbs to place a filing's root (ProjectFilings);
//   - every issue above an issue of the scope by the parent link alone, which the depth of an
//     issue in its tree counts (computation.treeDepth): an issue whose reported tree names its
//     root takes that step and not its parent link, so its parent can stand outside the scope.
//
// The walk takes the step treeScopeKeys and placedKeys take and their stopping rules: a key the
// project does not hold, and a key the walk has already reached. So treeScopeKeys, run over the
// issues this read holds, answers the scope this statement walked, and placedKeys the chains it
// climbed: the scope is closed under the step both ways in the whole project, so no issue the read
// holds outside it has a step into it.
//
// Every other question the computation asks names an issue of the scope, or compares a scope
// issue's root with the root of an issue outside the scope (the issue an ask's session works,
// keepTreeAsks; the parent a filing was filed under, classify). The chain above an issue outside
// the scope never enters it, whatever the read holds of the chain, since an issue whose step leads
// into the scope is in the scope, and it never ends at the key outside the project a scope issue's
// reported tree names, since an issue whose reported tree names that key is in the scope too: the
// two roots differ in a whole read, and they differ here, where an issue the read does not hold is
// its own root (legion.TreeChain). For the same reason linkTrees places every issue the read
// holds outside the scope under a root outside it, so the children of a scope issue are the whole
// read's, and the waiting line numbers an issue by its index in the daemon's block, whatever the
// block names outside the scope (legion.NewWaitingLine).
//
// The walk is sent unnamed (scopeWalkMode), so Postgres plans it for its own seeds on every call.
func (p *Population) readScopeIssues(ctx context.Context, q store.Queryer, project string, seeds, filed []string) error {
	return p.readIssueRows(ctx, q, project, scopeIssuesStatement, scopeWalkMode, project, seeds, filed)
}

func (p *Population) readIssueRows(ctx context.Context, q store.Queryer, project, statement string, args ...any) error {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("read the issues of %s: %w", project, err)
	}
	defer rows.Close()
	for rows.Next() {
		issue := &Issue{FirstRoleEvent: map[string]time.Time{}, Observed: map[string][]Mark{}}
		var parent *string
		if err := rows.Scan(&issue.Key, &parent, &issue.CreatedAt, &issue.ClosedAt); err != nil {
			return fmt.Errorf("scan an issue of %s: %w", project, err)
		}
		if parent != nil {
			issue.Parent = *parent
		}
		p.Issues[issue.Key] = issue
		p.Keys = append(p.Keys, issue.Key)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the issues of %s: %w", project, err)
	}
	return nil
}

func issueProbe(key string) string {
	return `(select issue.key, issue.parent_key, issue.created_at, issue.closed_at from issues issue
		where issue.key = ` + key + ` and issue.project_key = $1 limit 1)`
}

const treeStep = `(
	select case when tree.name is null then issue.parent_key when tree.name = issue.key then null else tree.name end
	from (select (
		select nullif(case when jsonb_typeof(reported.value) = 'string' then reported.value #>> '{}' end, '')
		from legion_current reported
		where reported.project = $1 and reported.issue_key = issue.key and reported.field = 'tree'
	) as name) tree)`

var scopeWalk = `
	with recursive
	climbed (key, parent_key, created_at, closed_at, above, seeded) as (
		select issue.*, step.above, given.seeded
		from (
			select seed.key, true from unnest($2::text[]) as seed (key)
			union all
			select filed.key, false from unnest($3::text[]) as filed (key)
		) as given (key, seeded)
		cross join lateral ` + issueProbe("given.key") + ` as issue
		cross join lateral ` + treeStep + ` as step (above)
		union
		select issue.*, step.above, climbed.seeded
		from climbed
		cross join lateral ` + issueProbe("climbed.above") + ` as issue
		cross join lateral ` + treeStep + ` as step (above)
	),
	roots (key) as (
		select distinct climbed.above
		from climbed
		where climbed.seeded
			and climbed.above = (
				select reported.value #>> '{}'
				from legion_current reported
				where reported.project = $1 and reported.issue_key = climbed.key and reported.field = 'tree'
					and jsonb_typeof(reported.value) = 'string')
			and (select true from issues issue where issue.key = climbed.above and issue.project_key = $1 limit 1) is null
	),
	scope (key, parent_key, created_at, closed_at, above) as (
		select key, parent_key, created_at, closed_at, above from (
			select key, parent_key, created_at, closed_at, above from climbed where seeded
			union all
			select below.key, below.parent_key, below.created_at, below.closed_at, roots.key
			from roots
			cross join lateral (
				select issue.*
				from legion_current named
				cross join lateral ` + issueProbe("named.issue_key") + ` as issue
				where named.project = $1 and named.field = 'tree' and named.value #>> '{}' = roots.key
					and jsonb_typeof(named.value) = 'string'
				offset 0
			) as below
		) as given
		union
		select below.key, below.parent_key, below.created_at, below.closed_at, scope.key
		from scope
		cross join lateral (
			select issue.*
			from legion_current named
			cross join lateral ` + issueProbe("named.issue_key") + ` as issue
			where named.project = $1 and named.field = 'tree' and named.value #>> '{}' = scope.key
				and jsonb_typeof(named.value) = 'string' and named.issue_key <> scope.key
			union all
			select issue.key, issue.parent_key, issue.created_at, issue.closed_at
			from issues issue
			where issue.parent_key = scope.key and issue.project_key = $1
				and not exists (
					select from legion_current named
					where named.project = $1 and named.issue_key = issue.key and named.field = 'tree'
						and jsonb_typeof(named.value) = 'string' and named.value #>> '{}' <> '')
			offset 0
		) as below
	)`

var scopeIssuesStatement = scopeWalk + `,
	parents (key, parent_key, created_at, closed_at) as (
		select issue.*
		from scope
		cross join lateral ` + issueProbe("scope.parent_key") + ` as issue
		union
		select issue.*
		from parents
		cross join lateral ` + issueProbe("parents.parent_key") + ` as issue
	)
	select key, parent_key, created_at, closed_at from climbed
	union
	select key, parent_key, created_at, closed_at from scope
	union
	select key, parent_key, created_at, closed_at from parents
	order by key`

var scopeLinksStatement = scopeWalk + `
	select key, coalesce(above, '') from scope order by key`

const scopeWalkMode = pgx.QueryExecModeExec

func (p *Population) filedKeys() []string {
	keys := make([]string, 0, len(p.Filed))
	for _, filed := range p.Filed {
		keys = append(keys, filed.Key)
	}
	return keys
}

func (p *Population) readFiled(ctx context.Context, pool *store.Pool, project string, to time.Time) error {
	return p.readFilings(ctx, pool, project, `
		select coalesce(events.issue_key, ''), events.created_at,
			coalesce(events.actor->>'id', ''), coalesce(events.payload->>'parent', ''),
			coalesce(events.payload->'ancestors', '[]'::jsonb)
		from events
		where events.type = 'issue.created'
			and events.actor->>'kind' = 'session'
			and events.created_at < $1
		order by events.created_at, events.id
	`, to)
}

func (p *Population) readFiledIssues(ctx context.Context, pool *store.Pool, project string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	return p.readFilings(ctx, pool, project, `
		select coalesce(events.issue_key, ''), events.created_at,
			coalesce(events.actor->>'id', ''), coalesce(events.payload->>'parent', ''),
			coalesce(events.payload->'ancestors', '[]'::jsonb)
		from events
		where events.issue_key = any($1)
			and events.type = 'issue.created'
			and events.actor->>'kind' = 'session'
		order by events.created_at, events.id
	`, keys)
}

func (p *Population) readFilings(ctx context.Context, pool *store.Pool, project, statement string, args ...any) error {
	rows, err := pool.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("read the issues Legion sessions of %s filed: %w", project, err)
	}
	defer rows.Close()
	var filed []Filed
	sessions := map[string]bool{}
	for rows.Next() {
		var one Filed
		var ancestors []byte
		if err := rows.Scan(&one.Key, &one.At, &one.Session, &one.Parent, &ancestors); err != nil {
			return fmt.Errorf("scan a filed issue: %w", err)
		}
		if one.Key == "" || one.Session == "" {
			continue
		}
		if err := json.Unmarshal(ancestors, &one.Ancestors); err != nil {
			one.Ancestors = nil
		}
		filed = append(filed, one)
		sessions[one.Session] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the issues Legion sessions of %s filed: %w", project, err)
	}
	titles, err := resolveTitles(ctx, pool, sessions)
	if err != nil {
		return err
	}
	for _, one := range filed {
		parsed, ok := legion.ParseSessionTitle(titles[one.Session])
		if !ok || !parsed.OfProject(project) {
			continue
		}
		one.Filer = parsed
		p.Filed = append(p.Filed, one)
	}
	return nil
}

func (p *Population) filerKeys() []string {
	keys := make([]string, 0, len(p.Filed))
	for _, filed := range p.Filed {
		if filed.Filer.Issue != "" {
			keys = append(keys, filed.Filer.Issue)
		}
	}
	return keys
}

func (p *Population) treeScopeKeys(seeds []string) []string {
	wanted := map[string]bool{}
	var reach func(key string)
	reach = func(key string) {
		issue := p.Issues[key]
		if issue == nil || wanted[key] {
			return
		}
		wanted[key] = true
		above, fromParent := legion.TreeAbove(issue.Key, legion.TreeNode{Tree: issue.Tree, Parent: issue.Parent})
		if above != "" && !fromParent && p.Issues[above] == nil {
			wanted[above] = true
		}
		if above != "" {
			reach(above)
		}
	}
	for _, key := range seeds {
		reach(key)
	}
	for added := true; added; {
		added = false
		for _, key := range p.Keys {
			issue := p.Issues[key]
			above, fromParent := legion.TreeAbove(issue.Key, legion.TreeNode{Tree: issue.Tree, Parent: issue.Parent})
			if !wanted[key] && above != "" && wanted[above] && (!fromParent || p.Issues[above] != nil) {
				wanted[key], added = true, true
			}
		}
	}
	keys := make([]string, 0, len(wanted))
	for _, key := range p.Keys {
		if wanted[key] {
			keys = append(keys, key)
		}
	}
	return keys
}

// placedKeys is every issue a narrow read's computation can ask the tree rule about
// (legion.TreeChain, through TreeNode), which is every issue whose Legion phase work ReadIssues
// reads: the scope, and each filing's filed issue with every issue above it by the one tree step
// (legion.TreeAbove), up to the first the scope holds or the project does not.
//
// The scope is closed under that step both ways (treeScopeKeys), so a chain from a scope key
// stays inside it, and the chain from an issue outside it never reaches it: an issue whose step
// leads into the scope is in the scope. Every rule asks the walk of a scope key, the facts and the
// waiting line of the keys asked for, and the ask turns and the class of a filing of the scope's
// own issues, or compares a scope key's root with the root of an issue outside the scope (the
// issue an ask's session works, keepTreeAsks; the parent a filing was filed under, classify),
// which differ whatever that issue's chain reads. linkTrees places every issue the read holds, and
// one outside the scope lands under a root outside it whatever its chain reads, so the children of
// a scope key are the whole read's. The one root asked of an issue outside the scope is a filed
// issue's own (ProjectFilings' Root), since a filer of the scope may file into another tree, and
// its chain is read here, and held whole by a narrow read (readScopeIssues), so the root it
// answers is the whole read's.
//
// The climb takes no placement stop, as the scope's does not: it holds every issue the placement
// walk can climb through above a filed issue, and some it stops below, which costs a key of the
// read and not an answer.
func (p *Population) placedKeys(scope []string) []string {
	keys := slices.Clone(scope)
	held := make(map[string]bool, len(scope))
	for _, key := range scope {
		held[key] = true
	}
	for _, filed := range p.Filed {
		for key := filed.Key; !held[key]; {
			issue := p.Issues[key]
			if issue == nil {
				break
			}
			held[key] = true
			keys = append(keys, key)
			key, _ = legion.TreeAbove(key, legion.TreeNode{Tree: issue.Tree, Parent: issue.Parent})
		}
	}
	return keys
}

// TreeLinksOf is every issue of the whole tree of each of keys by the issue above it, and "" for
// an issue nothing stands above: the links the Legion facts consumer climbs and descends to state
// which stored rows a change to keys can move (legionfacts' rowsTouchedBy and leftTrees). The
// issues are the scope of keys (treeScopeKeys), each seed, every issue above it by the one tree
// step (legion.TreeAbove), each issue reported in the tree a seed's climb names where the project
// holds no issue of that key, and every issue below a reached issue by that step, so a climb from a
// key and a descent from any issue of its tree read no link this map lacks. A key the project does
// not hold, and an issue the project does not hold above a key, have no entry, so a walk that
// reaches one stops.
//
// It is one statement, the walk of the scope in the database (scopeWalk), so it reads the rows of
// the trees of keys and none of the rest of the project, and it sends none where keys is empty.
func TreeLinksOf(ctx context.Context, q store.Queryer, project string, keys []string) (map[string]string, error) {
	above := map[string]string{}
	if len(keys) == 0 {
		return above, nil
	}
	rows, err := q.Query(ctx, scopeLinksStatement, scopeWalkMode, project, keys, []string{})
	if err != nil {
		return nil, fmt.Errorf("read the tree links of %d issues of %s: %w", len(keys), project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, up string
		if err := rows.Scan(&key, &up); err != nil {
			return nil, fmt.Errorf("read a tree link of %s: %w", project, err)
		}
		above[key] = up
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the tree links of %d issues of %s: %w", len(keys), project, err)
	}
	return above, nil
}

// ProjectTreeLinks is every issue of the project by the issue above it by the one tree step
// (legion.TreeAbove), and "" for an issue nothing stands above: the links TreeLinksOf answers for
// the trees of its keys, of every tree of the project. It is what the Legion facts consumer reads
// where its keys are so many that the walk of their trees would cost more than two whole reads
// (legionfacts' readsWhole). An issue the project does not hold has no entry, so a walk that
// reaches one stops.
//
// It makes two reads, one for each fact the step reads: what the daemon reports of every issue
// of the project (legion.ReadCurrent's Reported), and the project's issues with the parent link
// Dispatch records.
func ProjectTreeLinks(ctx context.Context, q store.Queryer, project string) (map[string]string, error) {
	current, err := legion.ReadCurrent(ctx, q, project)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select key, coalesce(parent_key, '')
		from issues
		where project_key = $1
	`, project)
	if err != nil {
		return nil, fmt.Errorf("read the tree links of %s: %w", project, err)
	}
	defer rows.Close()
	above := map[string]string{}
	for rows.Next() {
		var key, parent string
		if err := rows.Scan(&key, &parent); err != nil {
			return nil, fmt.Errorf("read a tree link of %s: %w", project, err)
		}
		above[key], _ = legion.TreeAbove(key, legion.TreeNode{Tree: current.Reported[key], Parent: parent})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the tree links of %s: %w", project, err)
	}
	return above, nil
}

func (p *Population) readRoleEvents(ctx context.Context, pool *store.Pool, keys []string) error {
	events, err := legion.FirstSessionEvents(ctx, pool, keys)
	if err != nil {
		return err
	}
	found := events[:0]
	sessions := map[string]bool{}
	for _, one := range events {
		if legion.DaemonSession(one.Session) {
			continue
		}
		found = append(found, one)
		sessions[one.Session] = true
	}
	titles, err := resolveTitles(ctx, pool, sessions)
	if err != nil {
		return err
	}
	for _, one := range found {
		parsed, ok := legion.WorkerTitle(titles[one.Session])
		if !ok || !parsed.Works(one.Issue) {
			continue
		}
		issue := p.Issues[one.Issue]
		if issue == nil {
			continue
		}
		if held, seen := issue.FirstRoleEvent[parsed.Role]; !seen || one.FirstAt.Before(held) {
			issue.FirstRoleEvent[parsed.Role] = one.FirstAt
		}
	}
	return nil
}

func (p *Population) readStatusMarks(ctx context.Context, pool *store.Pool, keys []string) error {
	rows, err := pool.Query(ctx, `
		select issue_key, created_at, payload->>'status'
		from events
		where issue_key = any($1::text[]) and type like 'issue.%' and payload->>'status' is not null
		order by created_at, id
	`, keys)
	if err != nil {
		return fmt.Errorf("read the status snapshots: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, status string
		var at time.Time
		if err := rows.Scan(&key, &at, &status); err != nil {
			return fmt.Errorf("scan a status snapshot: %w", err)
		}
		if issue := p.Issues[key]; issue != nil {
			issue.StatusMarks = append(issue.StatusMarks, Mark{At: at, Value: status})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the status snapshots: %w", err)
	}
	return nil
}

type askTurn struct {
	issue string
	by    string
	span  Span
}

func (p *Population) readAskTurns(ctx context.Context, pool *store.Pool, keys []string) error {
	rows, err := pool.Query(ctx, askTurnsStatement, keys)
	if err != nil {
		return fmt.Errorf("read the ask events: %w", err)
	}
	defer rows.Close()
	type askEvent struct {
		issue, kind, ask, session, actorKind string
		at                                   time.Time
	}
	var events []askEvent
	sessions := map[string]bool{}
	for rows.Next() {
		var one askEvent
		if err := rows.Scan(&one.issue, &one.at, &one.kind, &one.ask, &one.session, &one.actorKind); err != nil {
			return fmt.Errorf("scan an ask event: %w", err)
		}
		if one.ask == "" {
			continue
		}
		events = append(events, one)
		if one.actorKind == "session" {
			sessions[one.session] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the ask events: %w", err)
	}
	titles, err := resolveTitles(ctx, pool, sessions)
	if err != nil {
		return err
	}
	open := map[string]askTurn{}
	for _, event := range events {
		switch event.kind {
		case "ask.opened", "ask.handed_back":
			if _, already := open[event.ask]; already {
				continue
			}
			if event.actorKind != "session" {
				continue
			}
			title, isLegion := legion.ParseSessionTitle(titles[event.session])
			if !isLegion {
				continue
			}
			open[event.ask] = askTurn{issue: event.issue, by: title.Issue, span: Span{From: event.at}}
		case "ask.answered", "ask.resolved":
			turn, waiting := open[event.ask]
			if !waiting {
				continue
			}
			delete(open, event.ask)
			turn.span.To = event.at
			p.askTurns = append(p.askTurns, turn)
		}
	}
	for _, turn := range open {
		if p.Issues[turn.issue] == nil {
			continue
		}
		p.askTurns = append(p.askTurns, turn)
	}
	return nil
}

func (p *Population) keepTreeAsks() {
	roots := map[string]string{}
	rootOf := func(key string) string {
		if root, held := roots[key]; held {
			return root
		}
		root := p.TreeRoot(key)
		roots[key] = root
		return root
	}
	for _, turn := range p.askTurns {
		issue := p.Issues[turn.issue]
		if issue == nil || turn.by == "" || rootOf(turn.issue) != rootOf(turn.by) {
			continue
		}
		issue.AskTurns = append(issue.AskTurns, turn.span)
	}
	p.askTurns = nil
	for _, key := range p.Keys {
		if issue := p.Issues[key]; issue != nil {
			slices.SortFunc(issue.AskTurns, func(a, b Span) int { return a.From.Compare(b.From) })
		}
	}
}

func (p *Population) readHandoffs(ctx context.Context, pool *store.Pool, keys []string) error {
	rows, err := pool.Query(ctx, `
		select issue_key, phase, version, created_at
		from handoffs
		where issue_key = any($1)
		order by created_at, version
	`, keys)
	if err != nil {
		return fmt.Errorf("read the handoffs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var handoff Handoff
		if err := rows.Scan(&key, &handoff.Phase, &handoff.Version, &handoff.At); err != nil {
			return fmt.Errorf("scan a handoff: %w", err)
		}
		if issue := p.Issues[key]; issue != nil {
			issue.Handoffs = append(issue.Handoffs, handoff)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the handoffs: %w", err)
	}
	return nil
}

func (p *Population) readRuns(ctx context.Context, pool *store.Pool, keys []string) error {
	runs, err := workflowstore.IssuesSteps(ctx, pool, keys)
	if err != nil {
		return err
	}
	for key, held := range runs {
		issue := p.Issues[key]
		if issue == nil {
			continue
		}
		issue.RunTuples = held.Tuples
		for _, run := range held.Steps {
			if run.Kind != workflowstore.StepKindStep || run.StartedAt == nil || ownRole(run.Role) {
				continue
			}
			issue.Runs = append(issue.Runs, StepRun{Role: run.Role, Start: run.StartedAt.UTC(), End: run.EndedAt,
				Returned: run.Result == workflowstore.ResultFailed && run.ReturnedTo != nil})
		}
	}
	return nil
}

func (p *Population) readPlans(ctx context.Context, pool *store.Pool, keys []string) error {
	plans, err := workflowstore.IssuesPlans(ctx, pool, keys)
	if err != nil {
		return err
	}
	for key, held := range plans {
		issue := p.Issues[key]
		if issue == nil {
			continue
		}
		issue.PlanTuples = held.Tuples
		for _, made := range held.Versions {
			var steps []string
			if len(made.Plan.Tasks) == 1 {
				for _, word := range made.Plan.Tasks[0].Steps {
					for _, step := range workflowstore.JoinedSteps(word) {
						role, _, _ := strings.Cut(step, ":")
						steps = append(steps, role)
					}
				}
			}
			issue.Plans = append(issue.Plans, RunPlan{Made: made.Made, Steps: steps})
		}
	}
	return nil
}

// readSampled reads the observations of the scope's issues plan holds cold (readObservations) in
// the repeatable-read, read-only transaction read opened for the project's reported set
// (readReported), and commits it, so the timelines and the trees answer one moment. The reported
// set is read first and alone, because the scope is chosen from it, and it is the short read — on
// the test Postgres at 3,000 issues of 6 fields, 26 ms beside the history's 531 ms over 180,000
// rows (dispatch://INFRA-1077's b1d6bd0512) — while the history runs beside read's other reads.
//
// Where the computation keeps what it read (keeping), it reads in the same transaction the rows
// written since the consumer's last computation, or the newest id where the consumer holds no
// mark (readObservationsSince), and answers them, and a computation whose consumer holds the marks
// of every issue of its scope reads no issue's observations whole.
func (p *Population) readSampled(ctx context.Context, tx pgx.Tx, project string, keeping bool, plan keptPlan) ([]keptMark, int64, error) {
	var since []keptMark
	var through int64
	if keeping {
		var err error
		if since, through, err = readObservationsSince(ctx, tx, plan); err != nil {
			return nil, 0, err
		}
	}
	if !keeping || len(plan.observed) > 0 {
		if err := p.readObservations(ctx, tx, project, plan.observed); err != nil {
			return nil, 0, err
		}
	}
	return since, through, tx.Commit(ctx)
}

// readObservations reads every change Dispatch recorded of the issues, whenever it recorded it:
// an observation older than the window is what says what the issue's phase was when the window
// opened. The field is kept as Dispatch wrote it, so a field a later daemon adds (the `tree` of
// dispatch://INFRA-980) is read the day Dispatch records it and is absent, not wrong, until
// then.
//
// Its bound: it reads the rows of its answer, every observation of the scope's issues, each once,
// through legion_observations_point, with at most one index search per key, and no row of an
// issue outside the scope. It answers them in that index's order, issue, field, then moment, so a
// plain index scan of a large scope gives them with no sort; an order by moment alone made the
// planner read a large scope from the project's whole range in time order
// (legion_observations_project_observed_at), rows of issues outside the scope included. A bitmap
// scan of a small scope sorts the rows it answered. Each field's marks still come in the order
// they were observed, which is all the loop keeps of the order, since it appends each mark to its
// own field's: legion_observations_point is unique on (project, issue_key, field, observed_at), so
// no two marks of one field of one issue share a moment.
func (p *Population) readObservations(ctx context.Context, tx pgx.Tx, project string, keys []string) error {
	rows, err := tx.Query(ctx, `
		select issue_key, field, value::text, observed_at
		from legion_observations
		where project = $1 and issue_key = any($2)
		order by issue_key, field, observed_at
	`, project, keys)
	if err != nil {
		return fmt.Errorf("read the Legion observations of %s: %w", project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, field, value string
		var at time.Time
		if err := rows.Scan(&key, &field, &value, &at); err != nil {
			return fmt.Errorf("scan a Legion observation: %w", err)
		}
		issue := p.Issues[key]
		if issue == nil {
			continue
		}
		issue.Observed[field] = append(issue.Observed[field], Mark{At: at, Value: value})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the Legion observations of %s: %w", project, err)
	}
	return nil
}

func (p *Population) readReported(ctx context.Context, tx pgx.Tx, current func(context.Context, pgx.Tx, *Population) (legion.Current, error)) error {
	read, err := current(ctx, tx, p)
	if err != nil {
		return err
	}
	p.reported = read.Reported
	for _, one := range read.Newest {
		if one.IssueKey != legion.AdmissionKey || one.Field != legion.FieldAdmission {
			continue
		}
		if admission := legion.AdmissionOf(one.Value); admission != nil {
			p.Admission = admission
		}
	}
	return nil
}

func (p *Population) fillReportedTrees() {
	for _, key := range p.Keys {
		p.Issues[key].Tree = p.reported[key]
	}
}

func (p *Population) readMergeTimes(ctx context.Context, pool *store.Pool, keys []string) error {
	rows, err := pool.Query(ctx, `
		select issue_key, merged_at
		from delivery_pull_requests
		where issue_key = any($1) and unfetchable_at is null
		order by issue_key, number
	`, keys)
	if err != nil {
		return fmt.Errorf("read the pull requests of the finished issues: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var mergedAt *time.Time
		if err := rows.Scan(&key, &mergedAt); err != nil {
			return fmt.Errorf("scan a pull request: %w", err)
		}
		issue := p.Issues[key]
		if issue == nil || mergedAt == nil {
			continue
		}
		if issue.MergedAt == nil || mergedAt.Before(*issue.MergedAt) {
			issue.MergedAt = mergedAt
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the pull requests of the finished issues: %w", err)
	}
	return nil
}

func (p *Population) linkTrees() {
	for _, key := range p.Keys {
		root := p.TreeRoot(key)
		if root == key || p.Issues[root] == nil {
			continue
		}
		p.Issues[root].Children = append(p.Issues[root].Children, key)
	}
}

// TreeRoot is the issue's tree root, by the one walk that places an issue in a tree
// (legion.TreeRoot), over what this population reads of each issue (TreeNode). Where that walk
// stops, and why, is stated once in legion.TreeChain's doc.
//
// Both facts the walk reads are the project's and not the window's — Issue.Tree is the daemon's
// newest `tree` for every issue the read holds (fillReportedTrees), and legion.IsLegionIssue reads
// the daemon's report of those issues (readReported) and the whole log's phase work of each issue
// the read asked about (phaseWork: every issue in a whole read, placedKeys in a narrow one) — so
// this population answers what the Legion board answers for every issue its computation places. A
// whole read holds every issue of the project, Legion's and the rest, and a narrow read the issues
// around its scope its rules ask about (readScopeIssues). A fixture states the rule by filling the
// two sets, as a read does.
func (p *Population) TreeRoot(key string) string {
	return legion.TreeRoot(key, p.TreeNode)
}

// TreeNode is what the tree walk reads of one issue of this population (legion.TreeNode): the
// `tree` the daemon named for it, the parent Dispatch records, and whether the issue is Legion's
// (legion.IsLegionIssue, over the population's reported set and its phase work). It is false for
// a key this population does not hold. A reader that must place something on the nearest issue
// above another walks the chain itself (legion.TreeChain), as the waiting line does for an
// unstarted child, and it climbs this read.
func (p *Population) TreeNode(key string) (legion.TreeNode, bool) {
	issue := p.Issues[key]
	if issue == nil {
		return legion.TreeNode{}, false
	}
	return legion.TreeNode{Tree: issue.Tree, Parent: issue.Parent, Legion: legion.IsLegionIssue(key, p.reported, p.phaseWork)}, true
}

func (p *Population) hasPhaseWork(issue *Issue) bool {
	return len(issue.FirstRoleEvent) > 0 || len(issue.Handoffs) > 0
}

func (p *Population) issueEnd(issue *Issue) time.Time {
	if issue.ClosedAt != nil {
		return *issue.ClosedAt
	}
	return p.To
}

func (p *Population) at(to time.Time) *Population {
	moved := *p
	moved.To = to
	return &moved
}

func resolveTitles(ctx context.Context, pool *store.Pool, sessions map[string]bool) (map[string]string, error) {
	ids := make([]string, 0, len(sessions))
	for id := range sessions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	titles, err := delivery.ResolveSessionTitles(ctx, pool, ids)
	if err != nil {
		return nil, fmt.Errorf("resolve the session titles: %w", err)
	}
	return titles, nil
}
