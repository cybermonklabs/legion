//go:build farm

package legionfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheBoundedReadsOnTheSeededDatabase checks the consumer's actual tree and admission
// scopes, plus the sessions/titles/retitles of the newest 1,000 events. Both custom and
// generic plans use the production-shaped planner's own settings, including seqscans.
//
//nolint:paralleltest // logtest.Swap captures the real consumer and both farm tests mutate one disposable seed.
func TestTheBoundedReadsOnTheSeededDatabase(t *testing.T) {
	m := openFarmMeasurement(t)
	pool := m.run.database.Pool
	for _, table := range growingTables {
		count := counted(t, pool, table, "select count(*) from "+table)
		t.Logf("seed table %s rows=%.0f", table, count)
		if count == 0 {
			t.Errorf("seed table %s is empty, so its bounded read has no control", table)
		}
	}
	m.measuredPass(t, "untimed seed settling pass", 0)
	m.catchUp(t)

	// Choose a small existing tree with a filing, not a fabricated issue list. Its
	// phase observation names one issue; the consumer itself widens that to its tree.
	var issue string
	var phase []byte
	if err := pool.QueryRow(t.Context(), `
		with trees as (select root_key, count(*) as size from issue_facts where project_key = $1 group by root_key)
		select fact.issue_key, current.value
		from issue_facts fact join trees using (root_key)
		join legion_current current on current.project = fact.project_key and current.issue_key = fact.issue_key and current.field = $2
		where fact.project_key = $1 and exists (select 1 from issue_filings filing where filing.filer_issue = fact.issue_key)
		order by trees.size, fact.issue_key limit 1`, m.run.fixture.Project, legion.FieldPhase).Scan(&issue, &phase); err != nil {
		t.Fatalf("choose a narrow seeded tree with plans, runs and filings: %v", err)
	}
	m.run.at = m.run.at.Add(time.Second)
	m.observe(t, issue, legion.FieldPhase, phase)
	narrow, _ := m.measuredPass(t, narrowPage, 0)

	m.run.at = m.run.at.Add(time.Second)
	m.catchUp(t)
	m.moveAdmission(t)
	admission, _ := m.measuredPass(t, admissionPage, 0)

	// The seed assigns its asks/deliveries the highest IDs, so its newest page can
	// contain only people. Append two events of an existing Legion session on the issue
	// it works, under its own worker title and then under another worker role's title of
	// that issue, before selecting the newest 1,000 events: the page then retitles the
	// session and carries two valid titles naming one issue. Cleanup removes that input
	// and restores its title; the measurement's snapshot restores facts, filings and
	// cursors. The session's pre-existing issue_sessions pair is checked after the
	// event-delete trigger recomputes it.
	m.catchUp(t)
	appendFarmRetitle(t, m)
	var before int64
	if err := pool.QueryRow(t.Context(), `
		select coalesce((select id from events order by id desc offset $1 limit 1), 0)`, feedPage).Scan(&before); err != nil {
		t.Fatal(err)
	}
	m.run.exec(t, "rewind the newest events page", `update issue_facts_cursor set position = $1 where name = $2`, before, eventsCursor)
	if _, err := m.run.deps.Horizon.Await(t.Context()); err != nil {
		t.Fatal(err)
	}
	events, _ := m.measuredPass(t, "the newest 1000 events page", feedPage)
	events.sessions, events.retitled, events.titles = farmEventScope(t, m, before)
	t.Logf("newest events page: after=%d sessions=%d retitled=%d titles=%d", before, len(events.sessions), len(events.retitled), len(events.titles))
	if len(events.sessions) == 0 || len(events.retitled) == 0 {
		t.Error("the newest 1000 events did not exercise a retitled session")
	}
	if titled, named := events.titledIssues(), events.namedIssues(); len(titled) <= len(named) {
		t.Errorf("the newest 1000 events' titles name the issues %v, none of them twice, so sessionIssues' titled issues hold no title's multiplicity", titled)
	}
	reads := boundedReads(pool)
	sessionStatements := sentRead(events, readNamed(t, reads, "sessionIssues"))
	if len(sessionStatements) == 0 {
		t.Error("the traced newest events page sent no sessionIssues")
	}
	for _, statement := range sessionStatements {
		lists := argumentsOf[[]string](statement.Args)
		if len(lists) != 3 || !slices.Equal(lists[0], events.sessions) ||
			!slices.Equal(lists[1], events.titledIssues()) || !slices.Equal(lists[2], events.retitled) {
			t.Errorf("sessionIssues arguments %v differ from readEventPage/retitledSessions' actual page scope", statement.Args)
		}
	}
	worked, _, err := sessionIssues(t.Context(), pool, events.sessions, events.retitled, events.titles)
	if err != nil || len(worked) == 0 {
		t.Errorf("the actual sessionIssues arguments exercised no worked arm: worked=%v error=%v", worked, err)
	}

	observations := readNamed(t, reads, "observations")
	if small, large := sentRead(narrow, observations), sentRead(admission, observations); len(small) > 0 && len(large) > 0 {
		if a, b := len(scopeKeys(t, "narrow observations", small[0])), len(scopeKeys(t, "admission observations", large[0])); a >= b {
			t.Errorf("the narrow tree scope has %d issues, not fewer than the admission scope's %d", a, b)
		}
	}
	controls := map[string]bool{}
	for _, page := range []tracedPage{narrow, admission, events} {
		for _, read := range reads {
			if read.name == "sessionIssues" && len(page.sessions) == 0 {
				t.Logf("%s has no events and sends no sessionIssues", page.name)
				continue
			}
			sent := sentRead(page, read)
			if len(sent) == 0 {
				t.Errorf("%s: %s sent no statement (%s)", read.name, page.name, read.finds)
				continue
			}
			bound := read.bound(t, page, sent)
			for _, mode := range planModes {
				t.Run(fmt.Sprintf("%s/%s/%s", page.name, read.name, mode.name), func(t *testing.T) {
					explain := &explainer{t: t, ownSettings: true}
					var head []json.RawMessage
					for _, statement := range sent {
						t.Logf("%s traced SQL=%s args=%v took=%s", read.name, statement.SQL, statement.Args, statement.Took())
						plan := explain.explain(mode, pool, m.plans.Conn(), statement.SQL, statement.Args)
						logFarmPlan(t, read.name+" head "+page.name+" "+mode.name, plan, bound)
						head = append(head, plan)
					}
					requireWithinBound(t, read.name, page.name+" "+mode.name, head, bound)
					var base []baseRun
					switch read.name {
					case "observations", "runs":
						for _, statement := range sent {
							sql := baseObservationsStatement
							if read.name == "runs" {
								// IssuesSteps is unchanged from fa1a7917; its actual SQL is both sides.
								sql = statement.SQL
							}
							base = append(base, baseRun{statement: sql, args: statement.Args})
						}
					default:
						base = read.controls(t, page, sent)
					}
					var plans []json.RawMessage
					for _, control := range base {
						plan := explainControl(t, explain, pool, m.plans.Conn(), mode, control)
						logFarmPlan(t, read.name+" frozen base "+page.name+" "+mode.name, plan, bound)
						plans = append(plans, plan)
					}
					overreads := farmOverreads(t, plans, bound)
					controls[read.name] = controls[read.name] || overreads
					t.Logf("%s base negative control on %s %s: rows exceed bound=%t", read.name, page.name, mode.name, overreads)
				})
			}
		}
	}
	for _, read := range []string{"plans", "sessionIssues", "readFiledIssues"} {
		if !controls[read] {
			t.Errorf("base %s did not demonstrate overread under its original index setup", read)
		}
	}
	t.Logf("observations seed negative control demonstrated=%t; the observations control is required on production, not on the seed; a seed control miss does not relax any head bound", controls["observations"])
}

// appendFarmRetitle adds two events of a seeded Legion worker's session on the issue it
// already works: the first under its own worker title, the second under the title of
// another worker role on the same issue. The newest page then carries two valid titles
// that name one issue, and retitles the session. It does not manufacture a session or
// move its filings to another tree.
func appendFarmRetitle(t *testing.T, m *farmMeasurement) {
	t.Helper()
	var session, title, issue string
	var titledAt, firstAt time.Time
	if err := m.run.database.Pool.QueryRow(t.Context(), `
		select title.session_id, title.title, title.titled_at, pair.issue_key, pair.first_at
		from issue_sessions pair
		join issue_facts fact on fact.issue_key = pair.issue_key and fact.project_key = $1
		join session_titles title on title.session_id = pair.session_id
		where title.title like 'Legion % · ' || fact.issue_key
		order by fact.issue_key, title.session_id limit 1`, m.run.fixture.Project).
		Scan(&session, &title, &titledAt, &issue, &firstAt); err != nil {
		t.Fatalf("select an existing Legion worker with a stored issue/session pair: %v", err)
	}
	worker, ok := legion.WorkerTitle(title)
	if !ok || worker.Issue != issue {
		t.Fatalf("the seed's selected session %s has no worker title for %s: %q", session, issue, title)
	}
	role := "implementer"
	if worker.Role == role {
		role = "reviewer"
	}
	retitled := "Legion " + role + " · " + issue
	if other, ok := legion.WorkerTitle(retitled); !ok || other.Issue != issue || other.Role == worker.Role {
		t.Fatalf("the retitle %q is no worker title of another role on %s", retitled, issue)
	}
	var ids []int64
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := storetest.DeleteEvents(ctx, m.run.database.Pool, `delete from events where id = any($1) returning id`, ids); err != nil {
			t.Errorf("remove the measurement's retitle events: %v", err)
		}
		if _, err := m.run.database.Pool.Exec(ctx, `
			update session_titles set title = $2, titled_at = $3 where session_id = $1`, session, title, titledAt); err != nil {
			t.Errorf("restore the session's original title: %v", err)
		}
		var restored time.Time
		if err := m.run.database.Pool.QueryRow(ctx, `
			select first_at from issue_sessions where issue_key = $1 and session_id = $2`, issue, session).Scan(&restored); err != nil || !restored.Equal(firstAt) {
			t.Errorf("the event-delete trigger changed the original issue_sessions pair: first_at=%s want=%s error=%v", restored, firstAt, err)
		}
	})
	for _, carried := range []string{title, retitled} {
		m.run.at = m.run.at.Add(time.Second)
		var id int64
		if err := m.run.database.Pool.QueryRow(t.Context(), `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1),
				'comment.created', $2::jsonb, '{}'::jsonb, false, $3) returning id`,
			issue, sessionActorJSON(session, carried), m.run.at).Scan(&id); err != nil {
			t.Fatalf("append the measurement's event under %q: %v", carried, err)
		}
		ids = append(ids, id)
	}
	t.Logf("appended retitle input: events=%v session=%s issue=%s titles %q then %q; newest seeded IDs otherwise hold no session actors; cleanup removes these events and restores the original title/pair", ids, session, issue, title, retitled)
}

// titledIssues is the issue each of the page's worker titles names, once for each title and in
// the titles' order: the list sessionIssues binds as $2, which holds an issue twice where two
// titles of the page, of two worker roles, name it. namedIssues holds each issue once, as the
// bounds of the reads count them.
func (page tracedPage) titledIssues() []string {
	titled := []string{}
	for _, title := range page.titles {
		if worked, worker := legion.WorkerTitle(title); worker {
			titled = append(titled, worked.Issue)
		}
	}
	return titled
}

// farmEventScope takes titles from exactly the page readEventPage consumes and calls
// its own retitledSessions rule. The test compares these sets with the traced SQL's
// actual arguments rather than substituting a selected session list.
func farmEventScope(t *testing.T, m *farmMeasurement, before int64) (sessions, retitled, titles []string) {
	t.Helper()
	rows, err := m.run.database.Pool.Query(t.Context(), `
		select actor ->> 'kind', coalesce(actor ->> 'id', ''),
			coalesce(actor -> 'origin' ->> 'session_title', '')
		from events where id > $1 order by id limit $2`, before, feedPage)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	carried := map[string]map[string]bool{}
	named := map[string]bool{}
	for rows.Next() {
		var kind, session, title string
		if err := rows.Scan(&kind, &session, &title); err != nil {
			t.Fatal(err)
		}
		if kind != "session" || session == "" {
			continue
		}
		if carried[session] == nil {
			carried[session] = map[string]bool{}
		}
		if title != "" {
			carried[session][title], named[title] = true, true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	retitled, err = retitledSessions(t.Context(), m.run.database.Pool, before, carried)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(carried)), retitled, slices.Sorted(maps.Keys(named))
}
