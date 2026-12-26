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

type Mark struct {
	At    time.Time
	Value string
}

type Handoff struct {
	Phase   string
	Version int
	At      time.Time
}

type StepRun struct {
	Role     string
	Start    time.Time
	End      *time.Time
	Returned bool
}

type RunPlan struct {
	Made  time.Time
	Steps []string
}

type Issue struct {
	Key       string
	Parent    string
	CreatedAt time.Time
	ClosedAt  *time.Time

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

type Filed struct {
	Key       string
	At        time.Time
	Session   string
	Filer     legion.SessionTitle
	Parent    string
	Ancestors []string
}

type Population struct {
	Project string
	From    time.Time
	To      time.Time

	Issues map[string]*Issue
	Keys   []string

	Filed []Filed

	reported  map[string]string
	phaseWork map[string]struct{}

	Admission *legion.Admission

	askTurns []askTurn
}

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

func ReadIssues(ctx context.Context, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *Kept) (*Population, error) {
	return read(ctx, pool, project, now, kept, narrowReaders(pool, project, keys, filed))
}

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

func (p *Population) TreeRoot(key string) string {
	return legion.TreeRoot(key, p.TreeNode)
}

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
