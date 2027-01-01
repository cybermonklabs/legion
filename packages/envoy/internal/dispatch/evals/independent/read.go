package independent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

type mark struct {
	at    time.Time
	value string
}

type handoff struct {
	phase string
	at    time.Time
}

type issue struct {
	key     string
	parent  string
	status  string
	created time.Time
	closed  *time.Time

	firstRoleEvent map[string]time.Time
	handoffs       []handoff

	statusMarks []mark
	observed    map[string][]mark
	askTurns    []span

	tree     string
	reported bool
}

func (i *issue) worked() bool {
	return len(i.firstRoleEvent) > 0 || len(i.handoffs) > 0
}

type filing struct {
	key, parent string
	at          time.Time
	filer       sessionTitle
}

type population struct {
	project               string
	window                Window
	issues                map[string]*issue
	keys                  []string
	asks                  []askTurn
	filings               []filing
	firstClaim, firstSlot *time.Time
}

func readPopulation(ctx context.Context, db Querier, project string, window Window) (*population, error) {
	held := &population{project: project, window: window, issues: map[string]*issue{}}
	for _, read := range []func(context.Context, Querier) error{
		held.readIssues, held.readEvents, held.readHandoffs, held.readObservations, held.readFilings,
	} {
		if err := read(ctx, db); err != nil {
			return nil, err
		}
	}
	return held, nil
}

func (p *population) readIssues(ctx context.Context, db Querier) error {
	rows, err := db.Query(ctx, `
		select key, coalesce(parent_key, ''), status, created_at, closed_at
		from issues
		where project_key = $1
		order by key
	`, p.project)
	if err != nil {
		return fmt.Errorf("read the issues of %s: %w", p.project, err)
	}
	defer rows.Close()
	for rows.Next() {
		one := &issue{firstRoleEvent: map[string]time.Time{}, observed: map[string][]mark{}}
		if err := rows.Scan(&one.key, &one.parent, &one.status, &one.created, &one.closed); err != nil {
			return fmt.Errorf("scan an issue of %s: %w", p.project, err)
		}
		p.issues[one.key] = one
		p.keys = append(p.keys, one.key)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the issues of %s: %w", p.project, err)
	}
	slices.Sort(p.keys)
	return nil
}

type eventRow struct {
	key, kind, actorKind, session, status, ask string
	at                                         time.Time
	withdrawn                                  bool
}

func (p *population) readEvents(ctx context.Context, db Querier) error {
	rows, err := db.Query(ctx, `
		select e.issue_key, e.created_at, e.type, coalesce(e.actor->>'kind', ''),
			coalesce(e.actor->>'id', ''), coalesce(e.payload->>'status', ''),
			coalesce(e.payload->>'id', ''), coalesce(e.payload ? 'withdrawn_answer', false)
		from events e
		join issues i on i.key = e.issue_key
		where i.project_key = $1
		order by e.created_at, e.id
	`, p.project)
	if err != nil {
		return fmt.Errorf("read the events of %s: %w", p.project, err)
	}
	defer rows.Close()
	var read []eventRow
	sessions := map[string]bool{}
	for rows.Next() {
		var one eventRow
		if err := rows.Scan(&one.key, &one.at, &one.kind, &one.actorKind, &one.session,
			&one.status, &one.ask, &one.withdrawn); err != nil {
			return fmt.Errorf("scan an event of %s: %w", p.project, err)
		}
		read = append(read, one)
		if one.actorKind == "session" && one.session != "" {
			sessions[one.session] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the events of %s: %w", p.project, err)
	}
	titles, err := readTitles(ctx, db, sessions)
	if err != nil {
		return err
	}
	p.takeRoleEvents(read, titles)
	p.takeStatusMarks(read)
	p.takeAskTurns(read, titles)
	return nil
}

func readTitles(ctx context.Context, db Querier, sessions map[string]bool) (map[string]string, error) {
	named := slices.Sorted(maps.Keys(sessions))
	titles := make(map[string]string, len(named))
	if len(named) == 0 {
		return titles, nil
	}
	rows, err := db.Query(ctx, `
		select distinct on (actor->>'id') actor->>'id', actor->'origin'->>'session_title'
		from events
		where actor->>'kind' = 'session' and actor->>'id' = any($1)
			and nullif(actor->'origin'->>'session_title', '') is not null
		order by actor->>'id', created_at desc, id desc
	`, named)
	if err != nil {
		return nil, fmt.Errorf("read the session titles: %w", err)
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
		return nil, fmt.Errorf("read the session titles: %w", err)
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
	askers := map[string]string{}
	for _, one := range read {
		if one.ask == "" {
			continue
		}
		switch {
		case slices.Contains(askOpenings, one.kind):
			if _, already := open[one.ask]; already {
				continue
			}
			var by string
			switch {
			case one.kind == "ask.opened" && one.withdrawn:
				by = askers[one.ask]
			case one.actorKind == "session":
				if title, isLegion := parseSessionTitle(titles[one.session]); isLegion {
					by = title.issue
					if one.kind == "ask.opened" && askers[one.ask] == "" {
						askers[one.ask] = by
					}
				}
			}
			if by != "" {
				open[one.ask] = askTurn{on: one.key, by: by, stretch: span{from: one.at}}
			}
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
		turn.stretch.to = p.end(turn.on)
		p.asks = append(p.asks, turn)
	}
}

func (p *population) readHandoffs(ctx context.Context, db Querier) error {
	rows, err := db.Query(ctx, `
		select h.issue_key, h.phase, h.created_at
		from handoffs h
		join issues i on i.key = h.issue_key
		where i.project_key = $1
		order by h.created_at, h.id
	`, p.project)
	if err != nil {
		return fmt.Errorf("read the handoffs of %s: %w", p.project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var one handoff
		if err := rows.Scan(&key, &one.phase, &one.at); err != nil {
			return fmt.Errorf("scan a handoff of %s: %w", p.project, err)
		}
		if held := p.issues[key]; held != nil {
			held.handoffs = append(held.handoffs, one)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the handoffs of %s: %w", p.project, err)
	}
	return nil
}

func (p *population) readObservations(ctx context.Context, db Querier) error {
	if err := db.QueryRow(ctx, `
		select min(observed_at) filter (where field like 'claim.%'),
		       min(observed_at) filter (where field = 'slot')
		from legion_observations
		where project = $1
	`, p.project).Scan(&p.firstClaim, &p.firstSlot); err != nil {
		return fmt.Errorf("read the first observations of %s: %w", p.project, err)
	}
	rows, err := db.Query(ctx, `
		select issue_key, field, value::text, observed_at
		from legion_observations
		where project = $1 and issue_key <> ''
		order by observed_at, id
	`, p.project)
	if err != nil {
		return fmt.Errorf("read the observations of %s: %w", p.project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, field, value string
		var at time.Time
		if err := rows.Scan(&key, &field, &value, &at); err != nil {
			return fmt.Errorf("scan an observation of %s: %w", p.project, err)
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
		return fmt.Errorf("read the observations of %s: %w", p.project, err)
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

func (p *population) readFilings(ctx context.Context, db Querier) error {
	rows, err := db.Query(ctx, `
		select issue_key, created_at, actor->>'id', coalesce(payload->>'parent', '')
		from events
		where type = 'issue.created' and actor->>'kind' = 'session'
		order by created_at, id
	`)
	if err != nil {
		return fmt.Errorf("read the issues Legion sessions created: %w", err)
	}
	defer rows.Close()
	type created struct {
		key, session, parent string
		at                   time.Time
	}
	var read []created
	sessions := map[string]bool{}
	for rows.Next() {
		var one created
		if err := rows.Scan(&one.key, &one.at, &one.session, &one.parent); err != nil {
			return fmt.Errorf("scan an issue a Legion session created: %w", err)
		}
		read = append(read, one)
		sessions[one.session] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the issues Legion sessions created: %w", err)
	}
	titles, err := readTitles(ctx, db, sessions)
	if err != nil {
		return err
	}
	filed := map[string]bool{}
	for _, one := range read {
		title, isLegion := parseSessionTitle(titles[one.session])
		if !isLegion || filed[one.key] {
			continue
		}
		ours := title.controller && title.subject == p.project
		if !title.controller {
			_, ours = p.issues[title.issue]
		}
		if !ours {
			continue
		}
		filed[one.key] = true
		p.filings = append(p.filings, filing{key: one.key, parent: one.parent, at: one.at, filer: title})
	}
	return nil
}

func (p *population) end(key string) time.Time {
	if held := p.issues[key]; held != nil && held.closed != nil {
		return *held.closed
	}
	return p.window.To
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
	subject    string
	controller bool
}

var legionRoles = []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"}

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
		return sessionTitle{role: role, subject: subject, controller: true}, true
	}
	if !slices.Contains(legionRoles, role) {
		return sessionTitle{}, false
	}
	return sessionTitle{role: role, issue: subject, subject: subject}, true
}
