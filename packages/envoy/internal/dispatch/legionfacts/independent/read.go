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

type mark struct {
	at    time.Time
	value string
}

type handoff struct {
	phase string
	at    time.Time
}

type plan struct {
	generation int64
	made       time.Time
	id         string
	line       []string
}

type stepRun struct {
	id       string
	role     string
	start    time.Time
	end      *time.Time
	returned bool
}

type issue struct {
	key    string
	parent string
	closed *time.Time

	firstRoleEvent map[string]time.Time
	handoffs       []handoff

	statusMarks []mark
	observed    map[string][]mark
	askTurns    []span
	plans       []plan
	runs        []stepRun

	tree     string
	reported bool
}

func (i *issue) worked() bool {
	return len(i.firstRoleEvent) > 0 || len(i.handoffs) > 0
}

func (i *issue) end(window Window) time.Time {
	if i.closed != nil {
		return *i.closed
	}
	return window.To
}

type population struct {
	scope  Scope
	window Window
	issues map[string]*issue
	keys   []string
	asks   []askTurn
}

type txBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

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

type eventRow struct {
	key, kind, actorKind, session, status, ask string
	at                                         time.Time
}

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

func (p *population) takeStatusMarks(read []eventRow) {
	for _, one := range read {
		if !strings.HasPrefix(one.kind, "issue.") || one.status == "" {
			continue
		}
		held := p.issues[one.key]
		held.statusMarks = append(held.statusMarks, mark{at: one.at, value: one.status})
	}
}

var (
	askOpenings = []string{"ask.opened", "ask.handed_back"}
	askClosings = []string{"ask.answered", "ask.resolved"}
)

type askTurn struct {
	on, by  string
	stretch span
}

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

const (
	runKindStep = "step"
	runFailed   = "failed"
)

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

func jsonString(value string) string {
	var held string
	if err := json.Unmarshal([]byte(value), &held); err != nil {
		return ""
	}
	return held
}

type sessionTitle struct {
	role       string
	issue      string
	controller bool
}

func isIssueRole(role string) bool {
	if role == "controller" || len(role) == 0 || len(role) > 32 || role[0] < 'a' || role[0] > 'z' {
		return false
	}
	for _, c := range []byte(role[1:]) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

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
