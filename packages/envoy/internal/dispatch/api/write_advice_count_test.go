// write_advice_count_test.go holds session_writes_since_human's read
// (sessionWritesSinceHumanQuery) to what it answers and to what it reads. It answers the calling
// session's messages, comments and asks on the issue since the issue's last event by a person,
// counted up to contracts.SessionWritesSinceHumanMax. Its lookup, dispatch_session_writes_since_person
// (sessionWritesSinceHumanLookup, store/migrations/20261210105051_owner_lookup_session_writes_since_person.up.sql),
// reads as its owner the person's last event through events_issue_person_events and the session's
// writes after it, newest first, through events_issue_session_writes
// (store/migrations/20261210003351_events_issue_person_events.up.sql and
// 20261210003352_events_issue_session_writes.up.sql), and stops after the cap's live writes, so
// the rows it answers do not grow with the events the issue holds; the statement counts the ids
// it answers under row security through events_pkey.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The two partial indexes of events the count reads through.
const (
	adviceCountPersonIndex = "events_issue_person_events"
	adviceCountWritesIndex = "events_issue_session_writes"
)

// adviceCountWholeIssue is the count as a read of every event of the issue answers it, with no
// cap: the statement the count ran before its two indexes, which tests the actor and the type of
// each event of the issue. The answer test holds the read to it below the cap, and the plan test
// holds it to failing the plan check.
const adviceCountWholeIssue = `
	with last_human as materialized (
		select coalesce(max(id), 0) as last_id from events
		where issue_key = $1 and actor->>'kind' = 'user'
	)
	select count(*) from events, last_human
	where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2
	  and type = any($3::text[])
	  and id > last_human.last_id
`

// adviceCountCaller is the session whose writes the count is read for; the other actors of the
// corpora write beside it.
const adviceCountCaller = "session-caller"

// adviceCountActors are the actors of the corpora by the name an event names them by: the
// calling session, another session, a person and the system.
var adviceCountActors = map[string]string{
	"caller": `{"kind":"session","id":"` + adviceCountCaller + `"}`,
	"other":  `{"kind":"session","id":"session-other"}`,
	"person": `{"kind":"user","id":"alice"}`,
	"system": `{"kind":"system","id":"dispatch"}`,
}

// adviceCountEvent is one event of a corpus: who wrote it and its type.
type adviceCountEvent struct{ actor, kind string }

// adviceCountRun is n events of one actor and one type.
func adviceCountRun(n int, actor, kind string) []adviceCountEvent {
	return slices.Repeat([]adviceCountEvent{{actor, kind}}, n)
}

// adviceCountWant is what the count answers over events, an issue's events in the order they
// were appended: the calling session's events of a type sessionWriteTypes names after the last
// event by a person, all of them where cap is false and no more than
// contracts.SessionWritesSinceHumanMax where it is true.
func adviceCountWant(events []adviceCountEvent, capped bool) int {
	count := 0
	for _, event := range events {
		switch {
		case event.actor == "person":
			count = 0
		case event.actor == "caller" && slices.Contains(sessionWriteTypes, event.kind):
			count++
		}
	}
	if capped {
		return min(count, contracts.SessionWritesSinceHumanMax)
	}
	return count
}

// adviceCountRows are the rows of events for issue key, in the columns seededEventColumns
// names, one minute apart from start.
func adviceCountRows(key string, events []adviceCountEvent, start time.Time) [][]any {
	rows := make([][]any, 0, len(events))
	actorColumn := slices.Index(seededEventColumns, "actor")
	for index, event := range events {
		at := start.Add(time.Duration(index) * time.Minute)
		row := seededEvent(key, index+1, event.kind, `{"seeded":true}`, at)
		row[actorColumn] = adviceCountActors[event.actor]
		rows = append(rows, row)
	}
	return rows
}

// adviceCountShape is one issue of the answer test's corpus.
type adviceCountShape struct {
	name   string
	events []adviceCountEvent
}

// adviceCountShapes are the issues the answer test reads the count of: a person's event first,
// last, between the session's writes and on no event at all; the writes of another session, the
// session's events of types the count does not name and the system's events beside the
// session's writes; and runs of writes below, at and above the cap, before and after a person's
// event.
func adviceCountShapes() []adviceCountShape {
	cap := contracts.SessionWritesSinceHumanMax
	uncounted := slices.Concat(
		adviceCountRun(2, "caller", "artifact.version"),
		adviceCountRun(1, "caller", "issue.updated"),
		adviceCountRun(1, "caller", "comment.resolved"),
		adviceCountRun(3, "other", "comment.created"),
		adviceCountRun(1, "other", "ask.opened"),
		adviceCountRun(2, "system", "message.created"),
	)
	return []adviceCountShape{
		{"a person's event first", slices.Concat(
			adviceCountRun(1, "person", "comment.created"),
			adviceCountRun(2, "caller", "comment.created"), uncounted,
			adviceCountRun(2, "caller", "message.created"), adviceCountRun(1, "caller", "ask.opened"),
		)},
		{"a person's event last", slices.Concat(
			adviceCountRun(3, "caller", "comment.created"), uncounted, adviceCountRun(1, "person", "issue.updated"),
		)},
		{"a person's event between the session's writes", slices.Concat(
			adviceCountRun(3, "caller", "message.created"), adviceCountRun(1, "person", "artifact.version"),
			uncounted, adviceCountRun(4, "caller", "comment.created"),
		)},
		{"no person's event", slices.Concat(
			adviceCountRun(4, "caller", "comment.created"), uncounted, adviceCountRun(3, "caller", "ask.opened"),
		)},
		{"another session's writes and uncounted types alone", uncounted},
		{"a person's events alone", adviceCountRun(3, "person", "comment.created")},
		{"one write below the cap", adviceCountRun(cap-1, "caller", "comment.created")},
		{"the cap", slices.Concat(uncounted, adviceCountRun(cap, "caller", "message.created"))},
		{"past the cap", slices.Concat(adviceCountRun(cap+25, "caller", "comment.created"), uncounted)},
		{"past the cap before a person's event", slices.Concat(
			adviceCountRun(cap+10, "caller", "comment.created"), adviceCountRun(1, "person", "comment.created"),
			adviceCountRun(3, "caller", "ask.opened"),
		)},
		{"past the cap after a person's event", slices.Concat(
			adviceCountRun(2, "caller", "comment.created"), adviceCountRun(1, "person", "message.created"),
			adviceCountRun(cap+5, "caller", "ask.opened"),
		)},
	}
}

// adviceCountStatement is a statement of the count and the arguments it takes for an issue.
type adviceCountStatement struct {
	name      string
	sql       string
	arguments func(key string) []any
}

// adviceCountArguments are the arguments sessionWritesSinceHumanQuery takes, and the walk of its
// lookup and the controls spliced from that walk.
func adviceCountArguments(key string) []any { return []any{key, adviceCountCaller} }

// adviceCountWalk is the walk of the count's lookup as its body holds it, read from pg_proc
// (lookupBody), counted: the read main's count made of events itself before its lookup, which
// the controls splice and the request role's control runs without the lookup.
func adviceCountWalk(t *testing.T, database *store.Store) string {
	t.Helper()
	return "select count(*) from (" + lookupBody(t, database, sessionWritesSinceHumanLookup) + ") writes"
}

// adviceCountReader is a store a count is read on, with the context its statements run under: the
// system store, which runs them as the owner, or the request store under a viewer, which runs them
// as dispatch_app under row security.
type adviceCountReader struct {
	name string
	ctx  context.Context
	pool *store.Pool
}

// TestSessionWritesSinceHumanAnswersEveryShapeUpToItsCap holds sessionWritesSinceHumanQuery to
// the count of each issue of adviceCountShapes, capped, which adviceCountWant computes from the
// events as they were appended, and holds the whole-issue read the statement replaced to the
// same count with no cap, so below the cap the answer is the one that read gave. A person's
// comment on an issue of its own is the newest event of the corpus, so a read whose person half
// does not keep to the issue answers 0 where the count is not. The count and the whole-issue read
// are read on the request store, under a viewer of the project in a deployment that holds a
// private project, so no policy takes its fast path, as well as on the system store; the walk of
// the count's lookup (adviceCountWalk) is read on the system store, as the owner the lookup runs
// as, and must answer the count too.
//
// Three controls, each the walk with one part taken out (explaintest.Spliced), must fail the
// check: without the bound of the person's last event, without the cap, and with the person's
// last event read from every issue. The whole-issue read held to the capped count must fail it
// too.
func TestSessionWritesSinceHumanAnswersEveryShapeUpToItsCap(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	shapes := adviceCountShapes()
	const project = "ACOUNT"
	var issues, rows [][]any
	keys := make([]string, 0, len(shapes))
	for index, shape := range shapes {
		key := seededIssueKey(project, index+1)
		keys = append(keys, key)
		issueRows := adviceCountRows(key, shape.events, base.Add(time.Duration(index)*24*time.Hour))
		issues = append(issues, seededIssueRow{
			key: key, project: project, number: index + 1, title: shape.name, status: "in_progress",
			rank: seededRank(index + 1), at: base, lastSeq: len(issueRows),
		}.values())
		rows = append(rows, issueRows...)
	}
	elsewhere := seededIssueKey(project, len(shapes)+1)
	issues = append(issues, seededIssueRow{
		key: elsewhere, project: project, number: len(shapes) + 1, title: "A person's comment elsewhere", status: "todo",
		rank: seededRank(len(shapes) + 1), at: base, lastSeq: 1,
	}.values())
	rows = append(rows, adviceCountRows(elsewhere, adviceCountRun(1, "person", "comment.created"), base.Add(365*24*time.Hour))...)
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{seededProject(project, len(issues), base)})
	copySeededRows(t, database, "issues", seededIssueColumns, issues)
	copySeededRows(t, database, "events", seededEventColumns, rows)

	system := adviceCountReader{"the system store", ctx, database.Pool}
	request := adviceCountReader{"the request store", store.WithViewer(ctx, model.Viewer{Open: true, Sees: []string{project}, AnyPrivate: true}),
		storetest.Request(t, database).Pool}
	check := func(t testing.TB, reader adviceCountReader, statement adviceCountStatement, capped bool) {
		for index, shape := range shapes {
			var got int
			if err := reader.pool.QueryRow(reader.ctx, statement.sql, statement.arguments(keys[index])...).Scan(&got); err != nil {
				t.Fatalf("%s on %s (%s) on %s: %v", statement.name, keys[index], shape.name, reader.name, err)
			}
			if want := adviceCountWant(shape.events, capped); got != want {
				t.Errorf("%s answers %d on %s (%s) on %s, want %d", statement.name, got, keys[index], shape.name, reader.name, want)
			}
		}
	}
	statement := adviceCountStatement{"the count", sessionWritesSinceHumanQuery, adviceCountArguments}
	walk := adviceCountStatement{"the walk of the count's lookup", adviceCountWalk(t, database), adviceCountArguments}
	wholeIssue := adviceCountStatement{"the whole-issue read", adviceCountWholeIssue, func(key string) []any {
		return []any{key, adviceCountCaller, sessionWriteTypes}
	}}
	for _, reader := range []adviceCountReader{request, system} {
		check(t, reader, statement, true)
		check(t, reader, wholeIssue, false)
	}
	check(t, system, walk, true)

	controls := []adviceCountStatement{
		{"the walk without the person's bound", explaintest.Spliced(t, walk.sql, explaintest.Part{
			Name: "the bound of the person's last event", Opens: "and id > (", Closes: "order by id desc",
		}), adviceCountArguments},
		{"the walk without its cap", explaintest.Spliced(t, walk.sql, explaintest.Part{
			Name: "the cap", Opens: "limit ", Closes: ") writes",
		}), adviceCountArguments},
		{"the walk with the person's last event read from every issue", explaintest.Spliced(t, walk.sql, explaintest.Part{
			Name: "the person's issue", Opens: "issue_key = $1 and actor->>'kind' = 'user'", Closes: "actor->>'kind' = 'user'",
		}), adviceCountArguments},
		wholeIssue,
	}
	for _, control := range controls {
		explaintest.RequireControlFails(t, control.name, "a control", "a count that keeps to the session's writes since the issue's last person's event, capped, from one that does not",
			json.RawMessage(fmt.Sprintf("%q", control.sql)), func(t testing.TB) { check(t, system, control, true) })
	}
}

// TestSessionWritesSinceHumanCountsAPublicIssueAsWithEveryProjectPublic holds the count, read on
// the request store, to its answer under row security while another project is private: the
// count of the calling session's writes on each issue of a public project is the count it answers
// with every project public, and the count adviceCountWant computes, while the count on an issue
// of the private project is 0 to a viewer that does not see that project, where every project
// public it answers the session's writes there. The private project holds the same session's
// writes and a person's events, so a count that left the issue it is given, or read the lookup's
// ids as the owner rather than under row security, answers another number.
func TestSessionWritesSinceHumanCountsAPublicIssueAsWithEveryProjectPublic(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	cap := contracts.SessionWritesSinceHumanMax
	const public, private = "ACPUB", "ACPRV"
	type sightIssue struct {
		key    string
		events []adviceCountEvent
	}
	var issues, rows [][]any
	addIssue := func(project string, number int, title string, events []adviceCountEvent) sightIssue {
		key := seededIssueKey(project, number)
		issueRows := adviceCountRows(key, events, base.Add(time.Duration(len(issues))*24*time.Hour))
		issues = append(issues, seededIssueRow{
			key: key, project: project, number: number, title: title, status: "in_progress",
			rank: seededRank(len(issues) + 1), at: base, lastSeq: len(issueRows),
		}.values())
		rows = append(rows, issueRows...)
		return sightIssue{key, events}
	}
	seen := []sightIssue{
		addIssue(public, 1, "A person's event between the session's writes", slices.Concat(
			adviceCountRun(3, "caller", "message.created"), adviceCountRun(1, "person", "comment.created"),
			adviceCountRun(4, "caller", "comment.created"), adviceCountRun(2, "other", "ask.opened"))),
		addIssue(public, 2, "Past the cap after a person's event", slices.Concat(
			adviceCountRun(1, "person", "message.created"), adviceCountRun(cap+5, "caller", "ask.opened"))),
	}
	hidden := addIssue(private, 1, "The session's writes in a private project", slices.Concat(
		adviceCountRun(2, "caller", "comment.created"), adviceCountRun(1, "person", "comment.created"),
		adviceCountRun(6, "caller", "message.created")))
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{seededProject(public, 2, base), seededProject(private, 1, base)})
	copySeededRows(t, database, "issues", seededIssueColumns, issues)
	copySeededRows(t, database, "events", seededEventColumns, rows)

	requests := storetest.Request(t, database)
	count := func(t *testing.T, viewer model.Viewer, issue sightIssue) int {
		t.Helper()
		var got int
		if err := requests.Pool.QueryRow(store.WithViewer(ctx, viewer), sessionWritesSinceHumanQuery, adviceCountArguments(issue.key)...).Scan(&got); err != nil {
			t.Fatalf("count the session's writes on %s on the request store: %v", issue.key, err)
		}
		return got
	}
	everyProjectPublic := model.Viewer{Open: true}
	allPublic := map[string]int{}
	for _, issue := range append(slices.Clone(seen), hidden) {
		allPublic[issue.key] = count(t, everyProjectPublic, issue)
		if want := adviceCountWant(issue.events, true); allPublic[issue.key] != want {
			t.Errorf("with every project public the count on %s answers %d, want %d", issue.key, allPublic[issue.key], want)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, private); err != nil {
		t.Fatalf("make %s private: %v", private, err)
	}
	publicOnly := model.Viewer{Open: true, Sees: []string{public}, AnyPrivate: true}
	for _, issue := range seen {
		if got := count(t, publicOnly, issue); got != allPublic[issue.key] {
			t.Errorf("while %s is private the count on %s, of public %s, answers %d to a viewer of %s, want %d, its answer with every project public",
				private, issue.key, public, got, public, allPublic[issue.key])
		}
	}
	if got := count(t, publicOnly, hidden); got != 0 || allPublic[hidden.key] == 0 {
		t.Errorf("the count on %s, of private %s, answers %d to a viewer of %s alone and %d with every project public, want 0 and the session's writes there",
			hidden.key, private, got, public, allPublic[hidden.key])
	}
}

// TestWriteAdviceCountsSessionWritesUpToTheCap holds a write's advice to the cap where the write
// itself is one more of the session's writes: a session that has written the cap's number of
// messages since a person last wrote hears the cap after its next message, not one more, and
// one write below the cap hears the cap.
func TestWriteAdviceCountsSessionWritesUpToTheCap(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held(), settle: pastTheRun})
	createAdviceProject(t, handler, "ACAP")
	spec := "# Cap\n"
	issue := createAdviceIssue(t, handler, "ACAP", "Writes up to the cap", &spec)
	post := func(body string) int {
		t.Helper()
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": body, "actor": adviceSessionActor(adviceCountCaller),
		})
		return adviceFromResponse(t, response.Code, response.Body.String()).SessionWritesSinceHuman
	}

	cap := contracts.SessionWritesSinceHumanMax
	seedAdviceHistory(t, database, issue.Key, adviceCountCaller, cap-2)
	if got := post("one below the cap"); got != cap-1 {
		t.Fatalf("the write after %d of the session's writes hears %d, want %d", cap-2, got, cap-1)
	}
	if got := post("at the cap"); got != cap {
		t.Fatalf("the write after %d of the session's writes hears %d, want the cap, %d", cap-1, got, cap)
	}
	if got := post("past the cap"); got != cap {
		t.Fatalf("the write after %d of the session's writes hears %d, want the cap, %d", cap, got, cap)
	}
}

// requireAdviceCountThroughItsIndexes holds plan, an analyzed plan of a count of the session's
// writes since the issue's last person's event, to reading events only through its two indexes,
// each by an index condition that names issue_key, the first key column of each
// (IndexKeys.RequireIndexKeyed), and to reading no more than the cap's number of rows and the
// one row of the person's last event, every row its scans answered and every row a Filter or a
// recheck removed counted (explaintest.ScanReads). Each failure names subject and the nodes of
// the plan it judged - the scan it refuses, every scan of events where they read too many rows,
// every node where none reads events - and prints the plan through t.Errorf, which is what a
// control reads (explaintest.RequireControlFails).
func requireAdviceCountThroughItsIndexes(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string) {
	t.Helper()
	for _, index := range []string{adviceCountPersonIndex, adviceCountWritesIndex} {
		keys.RequireIndexKeyed(t, plan, index, subject, explaintest.CondRequired)
	}
	var read float64
	var reads []string
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation != "events" {
			continue
		}
		read += scan.RowsRead
		reads = append(reads, scan.String())
		if !slices.Contains([]string{"Index Scan", "Index Only Scan"}, scan.Node.Type) ||
			!slices.Contains([]string{adviceCountPersonIndex, adviceCountWritesIndex}, scan.Node.Index) {
			t.Errorf("%s reads events by %s, want only an index scan of %s or %s:\n%s",
				subject, scan.Node, adviceCountPersonIndex, adviceCountWritesIndex, plan)
		}
	}
	t.Logf("%s reads:\n  %s", subject, strings.Join(reads, "\n  "))
	if len(reads) == 0 {
		t.Errorf("%s reads no event, so its plan shows nothing of how it reads them; its nodes are %s:\n%s",
			subject, adviceCountNodes(explaintest.Nodes(t, plan), func(explaintest.Node) bool { return true }), plan)
	} else if limit := float64(contracts.SessionWritesSinceHumanMax + 1); read > limit {
		t.Errorf("%s reads %.0f rows of events, want at most %.0f, the cap and the person's last event; its reads of events:\n  %s\n%s",
			subject, read, limit, strings.Join(reads, "\n  "), plan)
	}
}

// adviceCountNodes names each node of nodes, explaintest.Nodes' answer, that keep accepts, as a
// failure message cites it (explaintest.Node.String), in the order the plan's walk meets them.
func adviceCountNodes(nodes []explaintest.Node, keep func(explaintest.Node) bool) string {
	var names []string
	for _, node := range nodes {
		if keep(node) {
			names = append(names, node.String())
		}
	}
	return strings.Join(names, ", ")
}

// requireAdviceCountThroughItsLookup holds plan, an analyzed plan of sessionWritesSinceHumanQuery
// as the request role runs it, to the count's form under row security: it calls the count's
// lookup (sessionWritesSinceHumanLookup), whose walk requireAdviceCountThroughItsIndexes holds,
// and reads events itself only through events_pkey, by an index condition that names id, and no
// more of its rows than the cap's number, the ids the lookup answers. Each failure names subject
// and the nodes of the plan it judged - where it calls no lookup, the nodes of the plan's top
// level, every node that runs once with the plan rather than once per row in a SubPlan
// (explaintest.Node.Subplan empty); the scan it refuses; every scan of events where they read too
// many rows - and prints the plan.
func requireAdviceCountThroughItsLookup(t *testing.T, keys *explaintest.IndexKeys, plan json.RawMessage, subject string) {
	t.Helper()
	if !planCallsFunction(t, plan, sessionWritesSinceHumanLookup) {
		top := adviceCountNodes(explaintest.Nodes(t, plan), func(node explaintest.Node) bool { return node.Subplan == "" })
		t.Errorf("%s calls no %s, the walk of the session's writes it counts; its plan's top level runs %s:\n%s",
			subject, sessionWritesSinceHumanLookup, top, plan)
	}
	keys.RequireIndexKeyed(t, plan, "events_pkey", subject, explaintest.CondRequired)
	var read float64
	var reads []string
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation != "events" {
			continue
		}
		read += scan.RowsRead
		reads = append(reads, scan.String())
		if !slices.Contains([]string{"Index Scan", "Index Only Scan"}, scan.Node.Type) || scan.Node.Index != "events_pkey" {
			t.Errorf("%s reads events by %s, want only an index scan of events_pkey by the ids %s answers:\n%s",
				subject, scan.Node, sessionWritesSinceHumanLookup, plan)
		}
	}
	t.Logf("%s reads:\n  %s", subject, strings.Join(reads, "\n  "))
	if limit := float64(contracts.SessionWritesSinceHumanMax); read > limit {
		t.Errorf("%s reads %.0f rows of events, want at most %.0f, the ids its lookup answers; its reads of events:\n  %s\n%s",
			subject, read, limit, strings.Join(reads, "\n  "), plan)
	}
}

// TestSessionWritesSinceHumanReadsThroughItsIndexes holds sessionWritesSinceHumanQuery, over an
// issue that holds a thousand of the calling session's writes and no person's event, and one
// whose one person's event is its third, to its two indexes under three plans, each run and
// measured: the generic plan a prepared statement settles on, which proves the two partial
// predicates from the statement's text alone, and the plan made for its values with sequential
// scans off and with the planner's default settings. Thirty issues of a person's and sessions'
// events stand beside them. Under row security the walk is the count's lookup's
// (sessionWritesSinceHumanLookup), so the test holds two plans of each issue: the count's, as the
// request role runs it under an open viewer of a deployment that holds a private project
// (searchRequestRole), to calling the lookup and reading each event it answers by events_pkey
// (requireAdviceCountThroughItsLookup), under the first two plans alone, with sequential scans
// off, since on a corpus this small a scan of every event can cost less than a hundred probes of
// events_pkey, where on a log of millions it cannot; and the plan of the lookup's body, read from
// pg_proc and run as its owner, to requireAdviceCountThroughItsIndexes under all three. The body
// names sessionWriteTypes, in its order, and the cap.
//
// Two controls must fail requireAdviceCountThroughItsIndexes under each plan of the body: the
// whole-issue read the walk replaced (adviceCountWholeIssue), and the body with both indexes
// dropped in the reading's transaction, which is rolled back, as on the schema before them. A
// third must fail it under each plan of the count: the lookup's walk run by the request role
// itself, without the lookup. Under row security the session's key of
// events_issue_session_writes, actor->>'id', is not leakproof, so that walk keys the index by the
// issue alone and reads every session's writes on the issue after the person's event.
func TestSessionWritesSinceHumanReadsThroughItsIndexes(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	const project = "ACOST"
	var issues, rows [][]any
	addIssue := func(title string, events []adviceCountEvent) string {
		number := len(issues) + 1
		key := seededIssueKey(project, number)
		issueRows := adviceCountRows(key, events, base.Add(time.Duration(number)*24*time.Hour))
		issues = append(issues, seededIssueRow{
			key: key, project: project, number: number, title: title, status: "in_progress",
			rank: seededRank(number), at: base, lastSeq: len(issueRows),
		}.values())
		rows = append(rows, issueRows...)
		return key
	}
	busy := func(writes int) []adviceCountEvent {
		var events []adviceCountEvent
		for index := range writes {
			events = append(events, adviceCountEvent{"caller", sessionWriteTypes[index%len(sessionWriteTypes)]},
				adviceCountEvent{"other", "comment.created"}, adviceCountEvent{"caller", "artifact.version"})
		}
		return events
	}
	agentOnly := addIssue("Agent-only", busy(1000))
	personFirst := addIssue("A person's event first", slices.Concat(busy(1), adviceCountRun(1, "person", "comment.created"), busy(1000)))
	for index := range 30 {
		addIssue(fmt.Sprintf("Bystander %d", index), slices.Concat(
			adviceCountRun(40, "person", "comment.created"), busy(40), adviceCountRun(20, "person", "issue.updated")))
	}
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{seededProject(project, len(issues), base)})
	copySeededRows(t, database, "issues", seededIssueColumns, issues)
	copySeededRows(t, database, "events", seededEventColumns, rows)
	settleSpeedCorpus(t, database)

	keys := explaintest.NewIndexKeys(database.Pool)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	body := lookupBody(t, database, sessionWritesSinceHumanLookup)
	for _, part := range []string{"type in (" + store.QuoteLiterals(sessionWriteTypes) + ")", "limit " + strconv.Itoa(contracts.SessionWritesSinceHumanMax)} {
		if !strings.Contains(body, part) {
			t.Errorf("the body of %s holds no %q, sessionWriteTypes in its order and the cap the count answers up to:\n%s",
				sessionWritesSinceHumanLookup, part, body)
		}
	}
	// plansOf is the plans of statement bound to arguments, each after setup: the generic plan and
	// the plan for its values, both with sequential scans off, and, where withDefaults, the plan for
	// its values with the planner's default settings.
	plansOf := func(name, statement string, setup []string, arguments []any, withDefaults bool) []namedPlan {
		parameters, literals := benchtime.PreparedArguments(t, name, arguments...)
		withSeqScansOff := append([]string{"set local enable_seqscan = off"}, setup...)
		plans := []namedPlan{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, name, statement, parameters, literals, withSeqScansOff...)},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, withSeqScansOff, arguments...)},
		}
		if withDefaults {
			plans = append(plans, namedPlan{"the plan for its values with the default settings", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, setup, arguments...)})
		}
		return plans
	}
	dropIndexes := []string{"drop index " + adviceCountPersonIndex, "drop index " + adviceCountWritesIndex}
	walks := []struct {
		name      string
		sql       string
		arguments func(key string) []any
		setup     []string
		control   bool
	}{
		{"the walk of " + sessionWritesSinceHumanLookup, body, adviceCountArguments, nil, false},
		{"the whole-issue read", adviceCountWholeIssue, func(key string) []any {
			return []any{key, adviceCountCaller, sessionWriteTypes}
		}, nil, true},
		{"the walk with both indexes dropped", body, adviceCountArguments, dropIndexes, true},
	}
	counts := []struct {
		name    string
		sql     string
		control bool
	}{
		{"the count", sessionWritesSinceHumanQuery, false},
		{"the walk of " + sessionWritesSinceHumanLookup + " counted without the lookup", adviceCountWalk(t, database), true},
	}
	for issueNumber, issue := range []string{agentOnly, personFirst} {
		for walkNumber, walk := range walks {
			for _, plan := range plansOf(fmt.Sprintf("advice_count_walk_%d_%d", issueNumber, walkNumber), walk.sql, walk.setup, walk.arguments(issue), true) {
				subject := fmt.Sprintf("%s on %s under %s, as the owner", walk.name, issue, plan.name)
				if !walk.control {
					requireAdviceCountThroughItsIndexes(t, keys, plan.plan, subject)
					continue
				}
				explaintest.RequireControlFails(t, subject, "a control", "a count read through its two indexes up to its cap from a read of the issue's other events",
					plan.plan, func(t testing.TB) { requireAdviceCountThroughItsIndexes(t, keys, plan.plan, subject) })
			}
		}
		for countNumber, count := range counts {
			for _, plan := range plansOf(fmt.Sprintf("advice_count_%d_%d", issueNumber, countNumber), count.sql, []string{searchRequestRole}, adviceCountArguments(issue), false) {
				subject := fmt.Sprintf("%s on %s under %s, as the request role", count.name, issue, plan.name)
				if !count.control {
					requireAdviceCountThroughItsLookup(t, keys, plan.plan, subject)
					continue
				}
				explaintest.RequireControlFails(t, subject, "a control", "a walk that keys the session's writes by the session from one that reads every session's writes on the issue under row security",
					plan.plan, func(t testing.TB) { requireAdviceCountThroughItsIndexes(t, keys, plan.plan, subject) })
			}
		}
	}
}
