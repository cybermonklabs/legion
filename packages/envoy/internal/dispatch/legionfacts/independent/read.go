package independent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// read.go is everything this reading takes out of the database, and the shape it keeps it in.
// Three tables hold what R1's words are written over: `events` is what Dispatch recorded of an
// issue, `handoffs` is each phase handed on, and `legion_observations` is what the daemon's
// sampler saw. Two more hold the plan each run of an issue ran, which orders the issue's phases
// before the sampler saw it, and the runs of the steps of the roles a deployment defines, which
// move them: `workflow_nodes` and `workflow_tuples`. The reading reads them itself, with
// statements of its own, so a fault in another reader's statements cannot reach it.

// mark is one value as of one moment: a status an event carried, or a field the sampler recorded.
type mark struct {
	at    time.Time
	value string
}

// handoff is one phase handed on: the word the handoff names and when it was recorded.
type handoff struct {
	phase string
	at    time.Time
}

// plan is one version of the plan of one run of an issue: the run's generation, the moment the
// version was written, the plan's id, and the order it puts the phases the event log names in
// (planLine), nil where it reads the default steps' order.
type plan struct {
	generation int64
	made       time.Time
	id         string
	line       []string
}

// stepRun is one run of a step of a role the deployment defines: the run's id, its role, the
// moment it started, the moment it ended (nil while it runs at the window's end), and whether it
// failed and returned its task to an earlier step.
type stepRun struct {
	id       string
	role     string
	start    time.Time
	end      *time.Time
	returned bool
}

// issue is one issue of the project with everything the rules below read of it.
type issue struct {
	key    string
	parent string
	closed *time.Time

	// firstRoleEvent is the first event each Legion role wrote on this issue, by role, a role the
	// deployment defines among them: an event of a session titled `Legion <role> · <this issue's
	// key>` (parseSessionTitle). It and handoffs are the Legion phase work of R1's "every issue
	// for which the project has Legion phase work".
	firstRoleEvent map[string]time.Time
	handoffs       []handoff

	// statusMarks is every status the issue's own events carried, oldest first.
	statusMarks []mark
	// observed is what the sampler recorded of each field, oldest first within a field.
	observed map[string][]mark
	// askTurns is the stretches an ask opened on this issue by a Legion session of its tree
	// stood on a person's turn.
	askTurns []span
	// plans is every version of the plan of every run of the issue made by the window's end, in
	// the order the rule walks them (lineAt).
	plans []plan
	// runs is every run of a step of a role the deployment defines of the issue that started by
	// the window's end, in the order the runs started (readRuns).
	runs []stepRun

	// tree is the tree root the daemon named for the issue, empty where it named none, and
	// reported is whether the daemon reports the issue at all.
	tree     string
	reported bool
}

// worked is whether the project has Legion phase work for this issue: a Legion role wrote on it,
// or a phase of it was handed on.
func (i *issue) worked() bool {
	return len(i.firstRoleEvent) > 0 || len(i.handoffs) > 0
}

// end is where the issue's time stops: its close, or the moment of the computation for one still
// open, which is R1's "for an open issue, work time runs to the moment of the computation".
func (i *issue) end(window Window) time.Time {
	if i.closed != nil {
		return *i.closed
	}
	return window.To
}

// population is every issue of the scope with the facts the rules read of it.
type population struct {
	scope  Scope
	window Window
	issues map[string]*issue
	// keys is every issue of the project in key order, so a pass over the population is the same
	// pass every time.
	keys []string
	// asks is every ask turn the read found, before the tree test picked the ones that count
	// for the issue the ask was opened on (keepTreeAsks).
	asks []askTurn
}

// txBeginner lets a pool or connection open a read-only repeatable-read transaction
// so every read in readPopulation sees one snapshot. A caller that already passes a
// pgx.Tx does not implement BeginTx and runs every read inside its own transaction.
type txBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// readPopulation reads the scope's issues and everything the rules below measure them with, as of
// window.To, in one repeatable-read snapshot when db can begin a transaction.
func readPopulation(ctx context.Context, db store.Queryer, scope Scope, window Window) (*population, error) {
	q := db
	var tx pgx.Tx
	if beginner, ok := db.(txBeginner); ok {
		var err error
		tx, err = beginner.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, fmt.Errorf("begin repeatable-read snapshot of %s: %w", scope.Project, err)
		}
		defer tx.Rollback(ctx)
		q = tx
	}
	held := &population{scope: scope, window: window, issues: map[string]*issue{}}
	if err := held.readIssues(ctx, q); err != nil {
		return nil, err
	}
	if err := held.readEvents(ctx, q); err != nil {
		return nil, err
	}
	if err := held.readHandoffs(ctx, q); err != nil {
		return nil, err
	}
	if err := held.readPlans(ctx, q); err != nil {
		return nil, err
	}
	if err := held.readRuns(ctx, q); err != nil {
		return nil, err
	}
	if err := held.readObservations(ctx, q); err != nil {
		return nil, err
	}
	if tx != nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit repeatable-read snapshot of %s: %w", scope.Project, err)
		}
	}
	return held, nil
}

// readIssues reads every issue of the project created by window.To, with its parent link and its
// close as its current row holds them (Window): the row's parent_key, whenever it was set, and
// the row's closed_at where that is by window.To. An issue closed after window.To stands open, and
// so does one closed by window.To and opened again after it, whose row no longer holds that close.
func (p *population) readIssues(ctx context.Context, db store.Queryer) error {
	rows, err := db.Query(ctx, `
		select key, coalesce(parent_key, ''),
			case when closed_at is not null and closed_at <= $2 then closed_at else null end
		from issues
		where project_key = $1 and created_at <= $2
		order by key
	`, p.scope.Project, p.window.To)
	if err != nil {
		return fmt.Errorf("read the issues of %s: %w", p.scope.Project, err)
	}
	defer rows.Close()
	for rows.Next() {
		one := &issue{firstRoleEvent: map[string]time.Time{}, observed: map[string][]mark{}}
		if err := rows.Scan(&one.key, &one.parent, &one.closed); err != nil {
			return fmt.Errorf("scan an issue of %s: %w", p.scope.Project, err)
		}
		p.issues[one.key] = one
		p.keys = append(p.keys, one.key)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the issues of %s: %w", p.scope.Project, err)
	}
	slices.Sort(p.keys)
	return nil
}

// eventRow is one row of the event read: what it was, who wrote it, and the two payload fields
// the rules read.
type eventRow struct {
	key, kind, actorKind, session, status, ask string
	at                                         time.Time
}

// readEvents reads every event of the project's issues and takes from it the three things the
// rules read of the event log: the first event of each Legion role on each issue, the statuses
// the issues passed through, and the asks that stood on a person's turn.
//
// One read rather than three, because one pass over an issue's events answers all three, and the
// three are read in one order: by the moment of the event, and by the row's own id where two
// events share a moment.
func (p *population) readEvents(ctx context.Context, db store.Queryer) error {
	rows, err := db.Query(ctx, `
		select e.issue_key, e.created_at, e.type, coalesce(e.actor->>'kind', ''),
			coalesce(e.actor->>'id', ''), coalesce(e.payload->>'status', ''),
			coalesce(e.payload->>'id', '')
		from events e
		join issues i on i.key = e.issue_key
		where i.project_key = $1 and e.created_at <= $2
		order by e.created_at, e.id
	`, p.scope.Project, p.window.To)
	if err != nil {
		return fmt.Errorf("read the events of %s: %w", p.scope.Project, err)
	}
	defer rows.Close()
	var read []eventRow
	sessions := map[string]bool{}
	for rows.Next() {
		var one eventRow
		if err := rows.Scan(&one.key, &one.at, &one.kind, &one.actorKind, &one.session,
			&one.status, &one.ask); err != nil {
			return fmt.Errorf("scan an event of %s: %w", p.scope.Project, err)
		}
		if p.issues[one.key] == nil {
			continue
		}
		read = append(read, one)
		if one.actorKind == "session" && one.session != "" {
			sessions[one.session] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the events of %s: %w", p.scope.Project, err)
	}
	titles, err := p.readTitles(ctx, db, sessions)
	if err != nil {
		return err
	}
	p.takeRoleEvents(read, titles)
	p.takeStatusMarks(read)
	p.takeAskTurns(read, titles)
	return nil
}

// readTitles is the title each of the sessions went by as of window.To: the newest title that
// session stamped on anything it wrote by window.To, whatever issue it wrote it on. When two
// titled events share a created_at, the lower id (first inserted) wins, matching session_titles'
// trigger and backfill (store/session_titles_fill.go). A session that stamped none has none.
func (p *population) readTitles(ctx context.Context, db store.Queryer, sessions map[string]bool) (map[string]string, error) {
	named := make([]string, 0, len(sessions))
	for session := range sessions {
		named = append(named, session)
	}
	slices.Sort(named)
	titles := make(map[string]string, len(named))
	if len(named) == 0 {
		return titles, nil
	}
	rows, err := db.Query(ctx, `
		select distinct on (actor->>'id') actor->>'id', actor->'origin'->>'session_title'
		from events
		where actor->>'kind' = 'session' and actor->>'id' = any($1)
			and created_at <= $2
			and nullif(actor->'origin'->>'session_title', '') is not null
		order by actor->>'id', created_at desc, id
	`, named, p.window.To)
	if err != nil {
		return nil, fmt.Errorf("read the session titles of %s: %w", p.scope.Project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var session, title string
		if err := rows.Scan(&session, &title); err != nil {
			return nil, fmt.Errorf("scan a session title: %w", err)
		}
		titles[session] = title
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the session titles of %s: %w", p.scope.Project, err)
	}
	return titles, nil
}

// takeRoleEvents keeps, for each issue, the first event each Legion role wrote on that same
// issue. A session titled for another issue — a root's architect filing a child — wrote on this
// issue without working it, so it is no phase work of this one.
func (p *population) takeRoleEvents(read []eventRow, titles map[string]string) {
	for _, one := range read {
		if one.actorKind != "session" {
			continue
		}
		title, isLegion := parseSessionTitle(titles[one.session])
		if !isLegion || title.controller || title.issue != one.key {
			continue
		}
		held, seen := p.issues[one.key].firstRoleEvent[title.role]
		if !seen || one.at.Before(held) {
			p.issues[one.key].firstRoleEvent[title.role] = one.at
		}
	}
}

// takeStatusMarks keeps every status the issues' own events carried, oldest first. They are what
// says when an issue sat parked and, for an issue the sampler never saw, what phase it was in.
func (p *population) takeStatusMarks(read []eventRow) {
	for _, one := range read {
		if !strings.HasPrefix(one.kind, "issue.") || one.status == "" {
			continue
		}
		held := p.issues[one.key]
		held.statusMarks = append(held.statusMarks, mark{at: one.at, value: one.status})
	}
}

// askOpenings and askClosings are the events that hand an ask to a person and the events that
// take it back.
var (
	askOpenings = []string{"ask.opened", "ask.handed_back"}
	askClosings = []string{"ask.answered", "ask.resolved"}
)

// askTurn is one stretch an ask stood on a person's turn: the issue it was opened on, the issue
// the opening session's title named, and the stretch itself.
type askTurn struct {
	on, by  string
	stretch span
}

// takeAskTurns turns the ask events into the stretches each ask stood on a person's turn: from
// the moment a Legion session opened it or handed it back, to the answer or the resolution that
// took it back, and to the issue's own end where neither came.
//
// A turn counts for the issue the ask was opened on, and only where the session that opened it
// is of that issue's tree. The tree is not known until the trees are walked, so every turn is
// kept here with the issue its opener named and the tree test runs later (keepTreeAsks).
func (p *population) takeAskTurns(read []eventRow, titles map[string]string) {
	open := map[string]askTurn{}
	for _, one := range read {
		if one.ask == "" {
			continue
		}
		switch {
		case slices.Contains(askOpenings, one.kind):
			if _, already := open[one.ask]; already || one.actorKind != "session" {
				continue
			}
			title, isLegion := parseSessionTitle(titles[one.session])
			if !isLegion {
				continue
			}
			open[one.ask] = askTurn{on: one.key, by: title.issue, stretch: span{from: one.at}}
		case slices.Contains(askClosings, one.kind):
			turn, waiting := open[one.ask]
			if !waiting {
				continue
			}
			delete(open, one.ask)
			turn.stretch.to = one.at
			p.asks = append(p.asks, turn)
		}
	}
	for _, turn := range open {
		turn.stretch.to = p.issues[turn.on].end(p.window)
		p.asks = append(p.asks, turn)
	}
}

// readHandoffs reads every phase handed on, oldest first. A handoff is Legion phase work of its
// own: an issue whose only Legion record is a handoff is still an issue the project worked.
func (p *population) readHandoffs(ctx context.Context, db store.Queryer) error {
	rows, err := db.Query(ctx, `
		select h.issue_key, h.phase, h.created_at
		from handoffs h
		join issues i on i.key = h.issue_key
		where i.project_key = $1 and h.created_at <= $2
		order by h.created_at, h.id
	`, p.scope.Project, p.window.To)
	if err != nil {
		return fmt.Errorf("read the handoffs of %s: %w", p.scope.Project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var one handoff
		if err := rows.Scan(&key, &one.phase, &one.at); err != nil {
			return fmt.Errorf("scan a handoff of %s: %w", p.scope.Project, err)
		}
		if held := p.issues[key]; held != nil {
			held.handoffs = append(held.handoffs, one)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the handoffs of %s: %w", p.scope.Project, err)
	}
	return nil
}

// readPlans reads every version of the plan of every run of the project's issues made by
// window.To, each issue's in the order the rule walks them (lineAt): by the run's generation,
// then by the moment the version was written, then by the plan's id. The daemon writes a run's
// plan as one node of kind `plan` in workflow_nodes, part of its issue by a `part_of` tuple in
// workflow_tuples, and each version of its tasks as a `tasks` value tuple of that node, stamped
// with the moment of the write. A node whose tasks no tuple holds is read from its own row, made
// when the node was.
func (p *population) readPlans(ctx context.Context, db store.Queryer) error {
	rows, err := db.Query(ctx, `
		select t.to_id, n.id, coalesce((n.attributes->>'generation')::bigint, 0),
			coalesce(v.to_id, n.attributes->>'tasks', '[]'), coalesce(v.at, n.made_at)
		from issues i
		join workflow_tuples t on t.to_kind = 'issue' and t.to_id = i.key and t.kind = 'part_of'
			and t.from_kind = 'plan' and t.asserted
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id
			and v.kind = 'tasks' and v.to_kind = 'value' and v.asserted
		where i.project_key = $1 and coalesce(v.at, n.made_at) <= $2
	`, p.scope.Project, p.window.To)
	if err != nil {
		return fmt.Errorf("read the plans of %s: %w", p.scope.Project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, tasks string
		var one plan
		if err := rows.Scan(&key, &one.id, &one.generation, &tasks, &one.made); err != nil {
			return fmt.Errorf("scan a plan of %s: %w", p.scope.Project, err)
		}
		held := p.issues[key]
		if held == nil {
			continue
		}
		var read []struct {
			Steps []string `json:"steps"`
		}
		if err := json.Unmarshal([]byte(tasks), &read); err != nil {
			return fmt.Errorf("read the tasks of plan %s of %s: %w", one.id, key, err)
		}
		if len(read) == 1 {
			one.line = planLine(read[0].Steps)
		}
		held.plans = append(held.plans, one)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the plans of %s: %w", p.scope.Project, err)
	}
	for _, held := range p.issues {
		slices.SortFunc(held.plans, func(a, b plan) int {
			return cmp.Or(cmp.Compare(a.generation, b.generation), a.made.Compare(b.made), cmp.Compare(a.id, b.id))
		})
	}
	return nil
}

// The kind of a run of a step of a plan's task, as against a retro or a merge, and the result of
// a run that failed, as the daemon writes them.
const (
	runKindStep = "step"
	runFailed   = "failed"
)

// readRuns reads every run of a step of a role the deployment defines of the project's issues, as
// of window.To, each issue's in the order the runs started, the run's id breaking a tie. The
// daemon writes a run as one node of kind `step` in workflow_nodes, part of its issue by a
// `part_of` tuple in workflow_tuples, and each fact of it as a `value` tuple of that node, stamped
// with the moment of the write that set it: its kind and its role with the write that makes the
// node, its start with the write that starts it, and its end, its result and the step it returned
// its task to with the write that ends it. So a run is read from the tuples written by window.To:
// a run they give no start had not started then, and one they give no end still ran. A retro, a
// merge and a run of a step of one of Legion's own roles are no run of a step of a role the
// deployment defines (legionRole): their phases come from their roles' own events.
func (p *population) readRuns(ctx context.Context, db store.Queryer) error {
	rows, err := db.Query(ctx, `
		select t.to_id, n.id,
			coalesce(max(v.to_id) filter (where v.kind = 'kind'), ''),
			coalesce(max(v.to_id) filter (where v.kind = 'role'), ''),
			max(v.to_id) filter (where v.kind = 'started_at'),
			max(v.to_id) filter (where v.kind = 'ended_at'),
			coalesce(max(v.to_id) filter (where v.kind = 'result'), ''),
			coalesce(bool_or(v.kind = 'returned_to'), false)
		from issues i
		join workflow_tuples t on t.to_kind = 'issue' and t.to_id = i.key and t.kind = 'part_of'
			and t.from_kind = 'step' and t.asserted
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id and v.to_kind = 'value'
			and v.asserted and v.at <= $2
		where i.project_key = $1
		group by t.to_id, n.id
	`, p.scope.Project, p.window.To)
	if err != nil {
		return fmt.Errorf("read the runs of %s: %w", p.scope.Project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, kind, role, result string
		var started, ended *string
		var one stepRun
		var returnedTo bool
		if err := rows.Scan(&key, &one.id, &kind, &role, &started, &ended, &result, &returnedTo); err != nil {
			return fmt.Errorf("scan a run of %s: %w", p.scope.Project, err)
		}
		held := p.issues[key]
		if held == nil || kind != runKindStep || started == nil || legionRole(role) {
			continue
		}
		one.role, one.returned = role, result == runFailed && returnedTo
		if one.start, err = time.Parse(time.RFC3339Nano, *started); err != nil {
			return fmt.Errorf("read the start of run %s of %s: %w", one.id, key, err)
		}
		if ended != nil {
			end, err := time.Parse(time.RFC3339Nano, *ended)
			if err != nil {
				return fmt.Errorf("read the end of run %s of %s: %w", one.id, key, err)
			}
			one.end = &end
		}
		held.runs = append(held.runs, one)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the runs of %s: %w", p.scope.Project, err)
	}
	for _, held := range p.issues {
		slices.SortFunc(held.runs, func(a, b stepRun) int {
			return cmp.Or(a.start.Compare(b.start), cmp.Compare(a.id, b.id))
		})
	}
	return nil
}

// readObservations reads what the daemon's sampler recorded of the project, oldest first within
// each field: the phase of each issue, the slot it held, each role's claim and the wait the
// daemon reported. The rows under the empty issue key belong to the project and to no issue, so
// they say nothing about any issue.
//
// It takes two more facts from the same rows, each a fact of the project rather than of a
// window: which issues the daemon reports at all, and the tree root it named for each, which is
// the newest `tree` row of that issue. The daemon reports an issue that is in its state or that
// Dispatch observed a phase of (dispatch://INFRA-1077's spec, "The top issue of a tree", as the
// base reads it since 2eed8f979e): an issue one of whose fields still holds a value at its newest
// row, or that has a `phase` row at all. An issue that left the daemon's state has every field
// written `null`, so it keeps being reported only through a phase Dispatch once observed.
func (p *population) readObservations(ctx context.Context, db store.Queryer) error {
	rows, err := db.Query(ctx, `
		select issue_key, field, value::text, observed_at
		from legion_observations
		where project = $1 and issue_key <> '' and observed_at <= $2
		order by observed_at, id
	`, p.scope.Project, p.window.To)
	if err != nil {
		return fmt.Errorf("read the observations of %s: %w", p.scope.Project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, field, value string
		var at time.Time
		if err := rows.Scan(&key, &field, &value, &at); err != nil {
			return fmt.Errorf("scan an observation of %s: %w", p.scope.Project, err)
		}
		held := p.issues[key]
		if held == nil {
			continue
		}
		held.observed[field] = append(held.observed[field], mark{at: at, value: value})
		if field == fieldTree {
			held.tree = jsonString(value)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the observations of %s: %w", p.scope.Project, err)
	}
	for _, held := range p.issues {
		held.reported = reportedByObservations(held.observed)
	}
	return nil
}

// reportedByObservations is whether the daemon reports an issue whose observations, oldest first
// within each field, are observed: it has a `phase` row, or a field whose newest row holds a
// value.
func reportedByObservations(observed map[string][]mark) bool {
	if len(observed[fieldPhase]) > 0 {
		return true
	}
	for _, marks := range observed {
		if newest := marks[len(marks)-1].value; newest != "null" {
			return true
		}
	}
	return false
}

// jsonString is the string a recorded value holds, and "" for a null, a number or a value of any
// other shape: the sampler writes each field as JSON, and a reader of one names the shape it
// expects rather than trusting it.
func jsonString(value string) string {
	var held string
	if err := json.Unmarshal([]byte(value), &held); err != nil {
		return ""
	}
	return held
}

// sessionTitle is what a session's title says it is: the role it works, the issue it works, and
// whether it is the project's controller, which works no issue.
type sessionTitle struct {
	role       string
	issue      string
	controller bool
}

// notIssueRoles are the words of a role's shape that name no role of an issue, each as the
// deployment guide's "Roles the deployment defines" lists it: two of Legion's own names that are
// neither an issue role nor a role a step names, `controller` (a controller's title names a project
// and no issue) and `sub-owner`, and the names an issue pod uses for itself in its log and its roles
// directory, which no role of `roles` may take.
var notIssueRoles = []string{
	"controller", "sub-owner",
	"launcher", "legion-testpg", "panic", "runtime", "testpg", "workload-identity", "session-writer",
}

// isIssueRole is whether role is a role a session can work an issue as: one of Legion's own, or
// a role the deployment defines, whose name is "a word of `a-z`, `0-9` and `-` that starts with a
// letter, at most 32 characters" (the deployment guide's "Roles the deployment defines"). Legion's
// own names are words of that shape too, the owner's `acceptance` among them, so the shape alone
// is the rule, but for the words notIssueRoles lists. It is written out here, byte by byte, rather
// than taken from the package that states the grammar for the other readers, so this reading
// stands on the words.
func isIssueRole(role string) bool {
	if len(role) == 0 || len(role) > 32 || role[0] < 'a' || role[0] > 'z' || slices.Contains(notIssueRoles, role) {
		return false
	}
	for _, c := range []byte(role[1:]) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// parseSessionTitle reads a session's title as Legion writes it: `Legion <role> · <KEY>` for a
// role working an issue, a role the deployment defines among them, and `Legion controller ·
// <PROJECT>` for a project's controller. A title of another shape, or one naming no role of an
// issue (isIssueRole), is no Legion session. So the first event of a deployment's checker on an
// issue is a first worker event of it, as an implementer's is: "the issue's first worker event"
// names no role, and a step of such a role works the issue at its place in the task.
func parseSessionTitle(title string) (sessionTitle, bool) {
	rest, isLegion := strings.CutPrefix(strings.TrimSpace(title), "Legion ")
	if !isLegion {
		return sessionTitle{}, false
	}
	role, subject, split := strings.Cut(rest, " · ")
	if !split {
		return sessionTitle{}, false
	}
	role, subject = strings.TrimSpace(role), strings.TrimSpace(subject)
	if subject == "" {
		return sessionTitle{}, false
	}
	if role == "controller" {
		return sessionTitle{role: role, controller: true}, true
	}
	if !isIssueRole(role) {
		return sessionTitle{}, false
	}
	return sessionTitle{role: role, issue: subject}, true
}
