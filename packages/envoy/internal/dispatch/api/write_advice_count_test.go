// write_advice_count_test.go holds session_writes_since_human's read
// (sessionWritesSinceHumanQuery) to what it answers and to what it reads. It answers the calling
// session's messages, comments and asks on the issue since the issue's last event by a person,
// counted up to sessionWritesSinceHumanCap. It reads the person's last event through
// events_issue_person_events and the session's writes after it, newest first and no more than
// the cap, through events_issue_session_writes
// (store/migrations/20261210003351_events_issue_person_events.up.sql and
// 20261210003352_events_issue_session_writes.up.sql), so what it reads does not grow with the
// events the issue holds.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The two partial indexes of events the count reads through, and the migration that builds the
// second, whose predicate names the types the count reads.
const (
	adviceCountPersonIndex        = "events_issue_person_events"
	adviceCountWritesIndex        = "events_issue_session_writes"
	adviceCountWritesIndexVersion = 20261210003352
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
// event by a person, all of them where cap is false and no more than sessionWritesSinceHumanCap
// where it is true.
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
		return min(count, sessionWritesSinceHumanCap)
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
	cap := sessionWritesSinceHumanCap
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

// adviceCountArguments are the arguments sessionWritesSinceHumanQuery takes, and the controls
// spliced from it.
func adviceCountArguments(key string) []any { return []any{key, adviceCountCaller} }

// TestSessionWritesSinceHumanAnswersEveryShapeUpToItsCap holds sessionWritesSinceHumanQuery to
// the count of each issue of adviceCountShapes, capped, which adviceCountWant computes from the
// events as they were appended, and holds the whole-issue read the statement replaced to the
// same count with no cap, so below the cap the answer is the one that read gave. A person's
// comment on an issue of its own is the newest event of the corpus, so a read whose person half
// does not keep to the issue answers 0 where the count is not.
//
// Three controls, each the statement with one part taken out (explaintest.Spliced), must fail
// the check: without the bound of the person's last event, without the cap, and with the
// person's last event read from every issue. The whole-issue read held to the capped count must
// fail it too.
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

	check := func(t testing.TB, statement adviceCountStatement, capped bool) {
		for index, shape := range shapes {
			var got int
			if err := database.Pool.QueryRow(ctx, statement.sql, statement.arguments(keys[index])...).Scan(&got); err != nil {
				t.Fatalf("%s on %s (%s): %v", statement.name, keys[index], shape.name, err)
			}
			if want := adviceCountWant(shape.events, capped); got != want {
				t.Errorf("%s answers %d on %s (%s), want %d", statement.name, got, keys[index], shape.name, want)
			}
		}
	}
	statement := adviceCountStatement{"the count", sessionWritesSinceHumanQuery, adviceCountArguments}
	wholeIssue := adviceCountStatement{"the whole-issue read", adviceCountWholeIssue, func(key string) []any {
		return []any{key, adviceCountCaller, sessionWriteTypes}
	}}
	check(t, statement, true)
	check(t, wholeIssue, false)

	controls := []adviceCountStatement{
		{"the count without the person's bound", explaintest.Spliced(t, sessionWritesSinceHumanQuery, explaintest.Part{
			Name: "the bound of the person's last event", Opens: "and id > (", Closes: "order by id desc",
		}), adviceCountArguments},
		{"the count without its cap", explaintest.Spliced(t, sessionWritesSinceHumanQuery, explaintest.Part{
			Name: "the cap", Opens: "limit ", Closes: ") writes",
		}), adviceCountArguments},
		{"the count with the person's last event read from every issue", explaintest.Spliced(t, sessionWritesSinceHumanQuery, explaintest.Part{
			Name: "the person's issue", Opens: "issue_key = $1 and actor->>'kind' = 'user'", Closes: "actor->>'kind' = 'user'",
		}), adviceCountArguments},
		wholeIssue,
	}
	for _, control := range controls {
		explaintest.RequireControlFails(t, control.name, "a control", "a count that keeps to the session's writes since the issue's last person's event, capped, from one that does not",
			json.RawMessage(fmt.Sprintf("%q", control.sql)), func(t testing.TB) { check(t, control, true) })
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
	var seq int
	if err := database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue.Key).Scan(&seq); err != nil {
		t.Fatalf("read the issue's last seq: %v", err)
	}
	post := func(body string) int {
		t.Helper()
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": body, "actor": adviceSessionActor(adviceCountCaller),
		})
		return adviceFromResponse(t, response.Code, response.Body.String()).SessionWritesSinceHuman
	}
	seed := func(n int) {
		t.Helper()
		rows := adviceCountRows(issue.Key, adviceCountRun(n, "caller", "message.created"), time.Now())
		seqColumn := slices.Index(seededEventColumns, "seq")
		for index := range rows {
			seq++
			rows[index][seqColumn] = seq
		}
		copySeededRows(t, database, "events", seededEventColumns, rows)
		if _, err := database.Pool.Exec(context.Background(), `update issues set last_seq = $2 where key = $1`, issue.Key, seq); err != nil {
			t.Fatalf("move the issue's last seq: %v", err)
		}
	}

	seed(sessionWritesSinceHumanCap - 2)
	if got := post("one below the cap"); got != sessionWritesSinceHumanCap-1 {
		t.Fatalf("the write after %d of the session's writes hears %d, want %d", sessionWritesSinceHumanCap-2, got, sessionWritesSinceHumanCap-1)
	}
	if got := post("at the cap"); got != sessionWritesSinceHumanCap {
		t.Fatalf("the write after %d of the session's writes hears %d, want the cap, %d", sessionWritesSinceHumanCap-1, got, sessionWritesSinceHumanCap)
	}
	if got := post("past the cap"); got != sessionWritesSinceHumanCap {
		t.Fatalf("the write after %d of the session's writes hears %d, want the cap, %d", sessionWritesSinceHumanCap, got, sessionWritesSinceHumanCap)
	}
}

// The answer's own description says where the count stops, which is what lets a reader print "or
// more" at it: the struct tag the OpenAPI document takes the field's description from names
// sessionWritesSinceHumanCap.
func TestSessionWritesSinceHumanDescriptionNamesTheCap(t *testing.T) {
	t.Parallel()
	field, ok := reflect.TypeFor[writeAdvice]().FieldByName("SessionWritesSinceHuman")
	if !ok {
		t.Fatal("writeAdvice has no field SessionWritesSinceHuman")
	}
	cap := sessionWritesSinceHumanCap
	if description, want := field.Tag.Get("description"), fmt.Sprintf("counted up to %d: %d means %d or more", cap, cap, cap); !strings.Contains(description, want) {
		t.Fatalf("session_writes_since_human is described as %q, want it to say %q", description, want)
	}
}

// The predicate of events_issue_session_writes names sessionWriteTypes, in its order. The count
// writes that list into its text, so a type the count names that the predicate does not would
// leave the index unused under every plan, and a type the count no longer names would keep its
// events in the index for nothing. The migration writes the list by hand, since a migration never
// changes once applied. The words match with each comment read as a space
// (pgmigrate.WithoutComments).
func TestTheSessionWritesIndexNamesTheTypesTheCountReads(t *testing.T) {
	t.Parallel()
	migration, err := store.MigrationText(adviceCountWritesIndexVersion)
	if err != nil {
		t.Fatal(err)
	}
	predicate := regexp.MustCompile(`(?s)\btype\s+in\s+\(([^)]*)\)`).FindStringSubmatch(pgmigrate.WithoutComments(migration))
	if predicate == nil {
		t.Fatalf("migration %d holds no `type in (...)`:\n%s", adviceCountWritesIndexVersion, migration)
	}
	var types []string
	for _, literal := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(predicate[1], -1) {
		types = append(types, literal[1])
	}
	if !slices.Equal(types, sessionWriteTypes) {
		t.Fatalf("%s indexes the types %v, want the count's %v", adviceCountWritesIndex, types, sessionWriteTypes)
	}
}

// requireAdviceCountThroughItsIndexes holds plan, an analyzed plan of a count of the session's
// writes since the issue's last person's event, to reading events only through its two indexes,
// each by an index condition that names issue_key, the first key column of each
// (IndexKeys.RequireIndexKeyed), and to reading no more than the cap's number of rows and the
// one row of the person's last event, every row its scans answered and every row a Filter or a
// recheck removed counted (explaintest.ScanReads). Each failure names subject and prints the plan
// through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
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
		t.Errorf("%s reads no event, so its plan shows nothing of how it reads them:\n%s", subject, plan)
	} else if limit := float64(sessionWritesSinceHumanCap + 1); read > limit {
		t.Errorf("%s reads %.0f rows of events, want at most %.0f, the cap and the person's last event:\n%s", subject, read, limit, plan)
	}
}

// TestSessionWritesSinceHumanReadsThroughItsIndexes holds sessionWritesSinceHumanQuery, over an
// issue that holds a thousand of the calling session's writes and no person's event, and one
// whose one person's event is its third, to requireAdviceCountThroughItsIndexes under three plans,
// each run and measured: the generic plan a prepared statement settles on, which proves the two
// partial predicates from the statement's text alone, and the plan made for its values with
// sequential scans off and with the planner's default settings. Thirty issues of a person's and
// sessions' events stand beside them.
//
// Two controls must fail the check under each plan: the whole-issue read the statement replaced
// (adviceCountWholeIssue), and the statement with both indexes dropped in the reading's
// transaction, which is rolled back, as on the schema before them.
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
	dropIndexes := []string{"drop index " + adviceCountPersonIndex, "drop index " + adviceCountWritesIndex}
	schemas := []struct {
		name      string
		sql       string
		arguments func(key string) []any
		setup     []string
		control   bool
	}{
		{"the count", sessionWritesSinceHumanQuery, adviceCountArguments, nil, false},
		{"the whole-issue read", adviceCountWholeIssue, func(key string) []any {
			return []any{key, adviceCountCaller, sessionWriteTypes}
		}, nil, true},
		{"the count with both indexes dropped", sessionWritesSinceHumanQuery, adviceCountArguments, dropIndexes, true},
	}
	for issueNumber, issue := range []string{agentOnly, personFirst} {
		for schemaNumber, schema := range schemas {
			arguments := schema.arguments(issue)
			parameters, literals := benchtime.PreparedArguments(t, schema.name, arguments...)
			withSeqScansOff := append([]string{"set local enable_seqscan = off"}, schema.setup...)
			plans := []struct {
				name string
				plan json.RawMessage
			}{
				{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection,
					fmt.Sprintf("advice_count_%d_%d", issueNumber, schemaNumber), schema.sql, parameters, literals, withSeqScansOff...)},
				{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, schema.sql, withSeqScansOff, arguments...)},
				{"the plan for its values with the default settings", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, schema.sql, schema.setup, arguments...)},
			}
			for _, plan := range plans {
				subject := fmt.Sprintf("%s on %s under %s", schema.name, issue, plan.name)
				if !schema.control {
					requireAdviceCountThroughItsIndexes(t, keys, plan.plan, subject)
					continue
				}
				explaintest.RequireControlFails(t, subject, "a control", "a count read through its two indexes up to its cap from a read of the issue's other events",
					plan.plan, func(t testing.TB) { requireAdviceCountThroughItsIndexes(t, keys, plan.plan, subject) })
			}
		}
	}
}
