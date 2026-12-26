package sessionanswers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// destinationKeys, askKeys and failedDeliveryKeys are the functions the answers read finds its
// events by: a person's events that the session's topic received in the window, the events of the
// listed asks, and the session's failed receipts in the window.
// store.TestEachEventKeyFunctionSearchesItsIndexUnderAGenericPlan holds each to its index of events.
const (
	destinationKeys    = "dispatch_person_words_event_keys"
	askKeys            = "dispatch_ask_event_keys"
	failedDeliveryKeys = "dispatch_session_failed_delivery_event_keys"
)

// asRequest are the settings that plan a statement as the request of a viewer that sees every
// project, with sequential scans off.
var asRequest = []string{
	`select set_config('dispatch.viewer_sees', coalesce((select string_agg(key, ',') from public.projects), ''), true),
		set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_person', '', true),
		set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`,
	"set local role " + store.RequestRole,
	"set local enable_seqscan = off",
}

// TestTheAnswersReadAnswersMainsRows holds the answers read (query) to the rows main's read
// (mainQuery) answers, over the answers fixture.
//
// It first takes the inventory of the fixture: the list the reader reads over it must hold an
// item of each kind and of each relation the list holds, so the rows compared below hold every
// kind of item. Then, over the fixture as written and after each edit of an item, the two
// statements must answer the same rows, column for column and in the same order, for the reader
// and for two other sessions, with the window's start 72 hours and 7 days back. A window of 7
// days holds the reader's deliveries 4 to 6 days old too.
func TestTheAnswersReadAnswersMainsRows(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ctx := context.Background()
	since := f.now.Add(-72 * time.Hour)

	inventory, err := List(ctx, f.database.Pool, *model.ServerViewer, answersReader, since, false)
	if err != nil {
		t.Fatalf("list the reader's answers: %v", err)
	}
	kinds, relations := map[string]bool{}, map[string]bool{}
	for _, item := range inventory {
		kinds[item.Kind] = true
		relations[item.Relation] = true
	}
	for _, kind := range []string{
		model.SessionAnswerKindAnswer, model.SessionAnswerKindComment, model.SessionAnswerKindMessage, model.SessionAnswerKindDeclined,
	} {
		if !kinds[kind] {
			t.Errorf("no item of the reader's list over the fixture is of kind %s", kind)
		}
	}
	for _, relation := range []string{
		model.SessionAnswerRelationAnsweredYourAsk, model.SessionAnswerRelationAnsweredAnAsk,
		model.SessionAnswerRelationDeclinedYourAsk, model.SessionAnswerRelationDeclinedAnAsk,
		model.SessionAnswerRelationRepliedOnYourAsk, model.SessionAnswerRelationRepliedInCommentThread,
		model.SessionAnswerRelationCommentedOnDocument, model.SessionAnswerRelationCommentedOnIssue,
		model.SessionAnswerRelationMentionedYou, model.SessionAnswerRelationSentYouMessage,
		model.SessionAnswerRelationRepliedToYourMessage,
	} {
		if !relations[relation] {
			t.Errorf("no item of the reader's list over the fixture has the relation %s", relation)
		}
	}

	requireMainsRows(t, f, "the fixture as written")

	// The edits of the items, each a step held to main's rows once it is written: an edit of each
	// kind that has one, and a delete of a comment and of a message, whose rows main's read
	// answers with the mark of the delete (deleted_at, deleted_by). A decline is never resolved
	// again (api's transitionAskTx refuses an ask that is resolved), so it has no step of its own.
	minutes := func(n int) time.Time { return f.now.Add(-time.Duration(n) * time.Minute) }
	toReader := agentTopic(answersReader)
	items := f.items
	for _, step := range []struct {
		name  string
		edit  func()
		shows func(listed func(kind, id string) model.SessionAnswer)
	}{
		{"an answer replaced by a second answer", func() {
			f.answer(items.answered, alice, "Postgres, with a pool of 8.", minutes(10), toReader)
		}, func(listed func(kind, id string) model.SessionAnswer) {
			if item := listed(model.SessionAnswerKindAnswer, items.answered.ID); !item.Replaced || item.Text != "Postgres, with a pool of 8." {
				t.Errorf("the reader's list holds the answer as %+v, want the second answer, replaced", item)
			}
		}},
		{"a comment on an issue edited", func() {
			f.editComment(items.onIssue, "The queue needs two indexes.", minutes(9), toReader)
		}, func(listed func(kind, id string) model.SessionAnswer) {
			if item := listed(model.SessionAnswerKindComment, items.onIssue.ID); item.EditedAt == nil || item.Text != "The queue needs two indexes." {
				t.Errorf("the reader's list holds the comment as %+v, want its edit", item)
			}
		}},
		{"a mention edited", func() {
			f.editComment(items.mention, "@session-reader, look at the pool and the queue.", minutes(8), roleTopic)
		}, func(listed func(kind, id string) model.SessionAnswer) {
			item := listed(model.SessionAnswerKindComment, items.mention.ID)
			if item.Relation != model.SessionAnswerRelationMentionedYou || item.EditedAt == nil || item.Text != "@session-reader, look at the pool and the queue." {
				t.Errorf("the reader's list holds the mention as %+v, want its edit", item)
			}
		}},
		// The edit route rewords only an open ask (ASK_NOT_OPEN), and a settlement writes a
		// decided ask's wording back into its block (docs/ask_blocks.go). The answer and the
		// decline carry their ask's question too, so their asks are reworded here as a write of
		// the row, which holds the two arms to the question the row holds, whoever wrote it.
		{"asks reworded", func() {
			f.rewordAsk(items.open, "Which jobs of the retry queue may wait?", minutes(7))
			f.rewordAsk(items.answered, "Which database, and which version, backs the queue?", minutes(6))
			f.rewordAsk(items.declined, "May the queue drop jobs older than a week?", minutes(5), toReader)
		}, func(listed func(kind, id string) model.SessionAnswer) {
			for _, carried := range []struct {
				kind, id string
				ask      *fixtureAsk
			}{
				{model.SessionAnswerKindComment, items.inOpenThread.ID, items.open},
				{model.SessionAnswerKindComment, items.inAnswersThread.ID, items.answered},
				{model.SessionAnswerKindAnswer, items.answered.ID, items.answered},
				{model.SessionAnswerKindDeclined, items.declined.ID, items.declined},
			} {
				if item := listed(carried.kind, carried.id); item.Ask == nil || item.Ask.Question != carried.ask.Question {
					t.Errorf("the reader's list holds the %s %s with the ask %+v, want the question %q", carried.kind, carried.id, item.Ask, carried.ask.Question)
				}
			}
		}},
		{"a message on an issue edited", func() {
			f.editMessage(items.onIssueMessage, "Ship it tomorrow.", minutes(4), toReader)
		}, func(listed func(kind, id string) model.SessionAnswer) {
			if item := listed(model.SessionAnswerKindMessage, items.onIssueMessage.ID); item.EditedAt == nil || item.Text != "Ship it tomorrow." {
				t.Errorf("the reader's list holds the message as %+v, want its edit", item)
			}
		}},
		{"a comment and a message deleted", func() {
			f.deleteComment(items.inOpenThread, minutes(3), toReader)
			f.deleteMessage(items.aimed, minutes(2))
		}, func(listed func(kind, id string) model.SessionAnswer) {
			for _, deleted := range []struct{ kind, id string }{
				{model.SessionAnswerKindComment, items.inOpenThread.ID},
				{model.SessionAnswerKindMessage, items.aimed.ID},
			} {
				if item := listed(deleted.kind, deleted.id); item.DeletedAt == nil || item.DeletedBy == nil || *item.DeletedBy != alice || item.Text != "" {
					t.Errorf("the reader's list holds the %s %s as %+v, want it marked deleted by %+v with no text", deleted.kind, deleted.id, item, alice)
				}
			}
		}},
	} {
		step.edit()
		f.send()
		listed, err := List(ctx, f.database.Pool, *model.ServerViewer, answersReader, since, false)
		if err != nil {
			t.Fatalf("list the reader's answers after %s: %v", step.name, err)
		}
		step.shows(func(kind, id string) model.SessionAnswer {
			t.Helper()
			index := slices.IndexFunc(listed, func(item model.SessionAnswer) bool { return item.Kind == kind && item.ID == id })
			if index < 0 {
				t.Fatalf("after %s, the reader's list holds no %s %s: %+v", step.name, kind, id, listed)
			}
			return listed[index]
		})
		requireMainsRows(t, f, step.name)
	}
}

// requireMainsRows holds query to mainQuery's rows over the fixture as step left it, for the
// reader and two other sessions (the asker, and one of the 20 sessions of the other topics), each
// with the window's start 72 hours and 7 days back. Each statement is bound as List binds it: the
// session, the window's start and the session's topic. The rows must be the same in number and
// order, and each column the same bytes the server sent, so a value that differs only in its type
// or its time zone differs too. main's read must answer some row for each, so the comparison
// holds something.
//
// The twelve reads run at once, each on a connection of its own from the fixture's pool, which
// store.Open sizes far above twelve (store.sharedPoolSize), so none waits for another. Each pair is
// then compared on the test's goroutine, the one that may fail t, in the order the sessions and
// windows are listed.
func requireMainsRows(t *testing.T, f *answersFixture, step string) {
	t.Helper()
	type comparison struct {
		subject, session string
		since            time.Time
		want, got        answerRows
		wantErr, gotErr  error
	}
	var comparisons []comparison
	for _, session := range []string{answersReader, answersAsker, noiseSession(3)} {
		for _, window := range []time.Duration{72 * time.Hour, 7 * 24 * time.Hour} {
			comparisons = append(comparisons, comparison{
				subject: fmt.Sprintf("after %s, %s's read since %v back", step, session, window),
				session: session,
				since:   f.now.Add(-window),
			})
		}
	}
	var reads sync.WaitGroup
	for i := range comparisons {
		each := &comparisons[i]
		reads.Go(func() { each.want, each.wantErr = queryAnswerRows(f.database, mainQuery, each.session, each.since) })
		reads.Go(func() {
			each.got, each.gotErr = queryAnswerRows(f.database, query, each.session, each.since, serverVisibility)
		})
	}
	reads.Wait()
	for _, each := range comparisons {
		if each.wantErr != nil {
			t.Fatal(each.wantErr)
		}
		if each.gotErr != nil {
			t.Fatal(each.gotErr)
		}
		if len(each.want.raw) == 0 {
			t.Errorf("%s: main's read answers no row, so the comparison holds nothing", each.subject)
		}
		sameAnswerRows(t, each.subject, each.got, each.want)
	}
}

// sameAnswerRows holds got, what query answered as subject, to want, what mainQuery answered: the
// same columns, and the same rows in the same order, each column the same bytes the server sent
// and null only where main's is. The command outcome and targeted columns have no counterpart in
// main's query. row_answer, the ask row's own answer beside answer, is held to main's answer before
// it is removed: query reads answer off the ask's node (R3) where main's read the row's. It fails t
// through Errorf for each difference, and answers false where no row can be compared.
func sameAnswerRows(t testing.TB, subject string, got, want answerRows) bool {
	t.Helper()
	for _, added := range []string{"command_outcome", "targeted"} {
		index := got.column(added)
		if index < 0 {
			t.Errorf("%s answers no %s column", subject, added)
			return false
		}
		got = got.without(index)
	}
	rowAnswer, answer := got.column("row_answer"), want.column("answer")
	if rowAnswer < 0 || answer < 0 || got.columns[rowAnswer] != "row_"+want.columns[answer] {
		t.Errorf("%s answers the columns %v, want main's %v with a row_answer of the type of main's answer", subject, got.columns, want.columns)
		return false
	}
	rows := got.without(rowAnswer)
	if !slices.Equal(rows.columns, want.columns) {
		t.Errorf("%s answers the columns %v without row_answer, want main's %v", subject, rows.columns, want.columns)
		return false
	}
	if len(rows.raw) != len(want.raw) {
		t.Errorf("%s answers %d rows, want main's %d:\n%s\nmain's:\n%s", subject, len(rows.raw), len(want.raw), got, want)
		return false
	}
	same := func(a, b []byte) bool { return bytes.Equal(a, b) && (a == nil) == (b == nil) }
	for row := range want.raw {
		if !same(got.raw[row][rowAnswer], want.raw[row][answer]) {
			t.Errorf("%s answers row %d's row_answer as %v, want main's answer %v", subject, row,
				got.values[row][rowAnswer], want.values[row][answer])
		}
		for column := range want.raw[row] {
			if !same(rows.raw[row][column], want.raw[row][column]) {
				t.Errorf("%s answers row %d's %s as %v, want main's %v", subject, row, want.columns[column],
					rows.values[row][column], want.values[row][column])
			}
		}
	}
	return true
}

// answerRows is what an answers statement answered: its columns, by name and type, and each row
// both as the bytes the server sent and as pgx decodes them, which a failure prints.
type answerRows struct {
	columns []string
	raw     [][][]byte
	values  [][]any
}

func (r answerRows) String() string {
	var text strings.Builder
	for _, row := range r.values {
		fmt.Fprintf(&text, "  %v\n", row)
	}
	return text.String()
}

// column answers the index of r's column named name, or -1 where r has none.
func (r answerRows) column(name string) int {
	return slices.IndexFunc(r.columns, func(column string) bool { return strings.HasPrefix(column, name+" (type ") })
}

// without answers r with its column at index taken out of its columns and of each row. It leaves
// r's own slices as they are.
func (r answerRows) without(index int) answerRows {
	out := answerRows{columns: slices.Concat(r.columns[:index], r.columns[index+1:])}
	for row := range r.raw {
		out.raw = append(out.raw, slices.Concat(r.raw[row][:index], r.raw[row][index+1:]))
		out.values = append(out.values, slices.Concat(r.values[row][:index], r.values[row][index+1:]))
	}
	return out
}

// readAnswerRows runs statement for session since since, bound as List binds the read, and fails
// t where the read fails.
func readAnswerRows(t *testing.T, database *store.Store, statement, session string, since time.Time, viewer ...string) answerRows {
	t.Helper()
	answered, err := queryAnswerRows(database, statement, session, since, viewer...)
	if err != nil {
		t.Fatal(err)
	}
	return answered
}

// queryAnswerRows runs statement for session since since, bound as List binds the read, and
// answers why where the read fails, for a caller that reads off the test's goroutine, which alone
// may fail the test (requireMainsRows).
func queryAnswerRows(database *store.Store, statement, session string, since time.Time, viewer ...string) (answerRows, error) {
	args := []any{session, since, agentTopic(session)}
	for _, seen := range viewer {
		args = append(args, seen)
	}
	rows, err := database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		return answerRows{}, fmt.Errorf("read %s's answers: %w", session, err)
	}
	defer rows.Close()
	var answered answerRows
	for _, field := range rows.FieldDescriptions() {
		answered.columns = append(answered.columns, fmt.Sprintf("%s (type %d)", field.Name, field.DataTypeOID))
	}
	for rows.Next() {
		raw := make([][]byte, 0, len(answered.columns))
		for _, value := range rows.RawValues() {
			raw = append(raw, bytes.Clone(value))
		}
		values, err := rows.Values()
		if err != nil {
			return answerRows{}, fmt.Errorf("decode %s's answers: %w", session, err)
		}
		answered.raw = append(answered.raw, raw)
		answered.values = append(answered.values, values)
	}
	if err := rows.Err(); err != nil {
		return answerRows{}, fmt.Errorf("read %s's answers: %w", session, err)
	}
	return answered, nil
}

// TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex holds both answers reads (query
// and commandQuery) to reading only the reader's deliveries in the window through destinationKeys.
// The plans are the generic plan that a prepared statement settles on
// (explaintest.AnalyzedGenericPlan) and a plan made for the values of the read
// (explaintest.AnalyzedPlanUnder), each as the tables' owner and as a request (asRequest), all run
// and measured, with sequential scans off.
//
// Under each plan, the read must read events only by the ids that its functions give
// (readsTheSessionsWindow), and one call of destinationKeys must give exactly the events the fixture
// delivered to the reader in the window that are a person's and of the five types: so the read
// reads none of the agents' events and none of the issue.updated events delivered to the reader
// in the window, none of the 4,000 events delivered to other sessions in the window, and none of
// the reader's 300 deliveries before it. No scan of the owner's plan may read a relation without an
// index condition (explaintest.ScansWithoutIndexCond); a request's plan is held to its reads of
// events alone, which are what the functions serve.
// Only commandQuery reads failed receipts: each plan must find that window once; query must not.
//
// The control is main's text, which reads events_person_words_with_declines and filters the
// array on its rows: the check of the read of events, run on it, must fail under each plan, and
// the test fails when it passes, since the check would then be one that cannot fail. That check
// reads each node's type, relation, index and index condition, never what a run measured, so the
// control's two plans are the same plans explained and not run (explaintest.GenericPlan,
// explainedUnder): a run of main's read filters every person's event in the window.
func TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ctx := context.Background()
	since := f.now.Add(-72 * time.Hour)
	topic := agentTopic(answersReader)
	const memberVisibility = `{"person":"alice","open":true,"private":true,"sees":["AN"]}`
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Private work', 'bob', 'private')`)
	f.send()
	delivered := f.delivered(answersReader, since)
	t.Logf("the fixture delivered %d events of a person of the five types to %s in the window", delivered, answersReader)
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	arguments := []any{answersReader, since, topic}

	texts := []struct {
		name, statement    string
		control            bool
		failedReceiptScans int
		viewer             string
	}{
		{"the legacy answers read", query, false, 0, serverVisibility},
		{"the command-capable answers read", commandQuery, false, 1, serverVisibility},
		{"the member's answers read", query, false, 0, memberVisibility},
		{"main's answers read", mainQuery, true, 0, ""},
	}
	for number, text := range texts {
		args := arguments
		if !text.control {
			args = append(args, text.viewer)
		}
		parameters, literals := benchtime.PreparedArguments(t, "the answers read", args...)
		genericPlan, planUnder := explaintest.AnalyzedGenericPlan, explaintest.AnalyzedPlanUnder
		if text.control {
			genericPlan, planUnder = explaintest.GenericPlan, explainedUnder
		}
		seqScansOff := []string{"set local enable_seqscan = off"}
		plans := []struct {
			name    string
			request bool
			plan    json.RawMessage
		}{
			{"the owner's generic plan", false, genericPlan(t, ctx, connection, fmt.Sprintf("answers_read_%d", number),
				text.statement, parameters, literals, seqScansOff...)},
			{"the owner's plan for its values", false, planUnder(t, ctx, f.database.Pool, text.statement, seqScansOff, args...)},
			{"a request's generic plan", true, genericPlan(t, ctx, connection, fmt.Sprintf("answers_request_%d", number),
				text.statement, parameters, literals, asRequest...)},
			{"a request's plan for its values", true, planUnder(t, ctx, f.database.Pool, text.statement, asRequest, args...)},
		}
		for _, plan := range plans {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the window's every event from a read of the session's",
					plan.plan, func(t testing.TB) { readsTheSessionsWindow(t, plan.plan, subject) })
				continue
			}
			if failedReceiptScans := len(eventKeyCalls(t, plan.plan, failedDeliveryKeys)); failedReceiptScans != text.failedReceiptScans {
				t.Errorf("%s reads the session's failed receipt window %d times, want %d:\n%s",
					subject, failedReceiptScans, text.failedReceiptScans, plan.plan)
			}
			if window := readsTheSessionsWindow(t, plan.plan, subject); window != nil && (window.Loops != 1 || window.Rows != float64(delivered)) {
				t.Errorf("%s finds %v events by %s in each of %v loops, want once the %d events the fixture delivered to %s in the window:\n%s",
					subject, window.Rows, destinationKeys, window.Loops, delivered, answersReader, plan.plan)
			}
			if !plan.request {
				requireKeyedAnswersPlan(t, plan.plan, subject)
			}
		}
	}
}

func requireKeyedAnswersPlan(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("%s reads %v under no index condition:\n%s", subject, unkeyed, plan)
	}
}

// explainedUnder is explaintest.AnalyzedPlanUnder's plan explained and not run: the plan Postgres
// makes for statement with the values arguments, under settings, the `set local` statements the
// caller names, in a transaction of db that it rolls back (EXPLAIN (FORMAT JSON)).
func explainedUnder(t testing.TB, ctx context.Context, db explaintest.Beginner, statement string, settings []string, arguments ...any) json.RawMessage {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

func eventKeyCalls(t testing.TB, plan json.RawMessage, keys string) []explaintest.Node {
	t.Helper()
	return slices.DeleteFunc(explaintest.Nodes(t, plan), func(node explaintest.Node) bool { return node.FunctionName != keys })
}

func readsEventsByTheirIDs(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation != "events" || read.Node.Type == "Bitmap Heap Scan" {
			continue
		}
		if read.Node.Index != "events_pkey" || !explaintest.CondNamesFirstKey(read.Node.IndexCond, "id") {
			t.Errorf("%s reads events by %s on `%s`, want the ids that a function gives:\n%s", subject, read.Node, read.Node.IndexCond, plan)
		}
	}
}

// readsTheSessionsWindow holds plan, a plan of an answers read, run or only explained, to reading
// events only by the ids that a function gives, and to one call of destinationKeys, which it
// returns, or nil if the plan holds none or more than one. Each failure names subject and prints the
// plan through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsTheSessionsWindow(t testing.TB, plan json.RawMessage, subject string) *explaintest.Node {
	t.Helper()
	readsEventsByTheirIDs(t, plan, subject)
	windows := eventKeyCalls(t, plan, destinationKeys)
	if len(windows) != 1 {
		t.Errorf("%s finds the session's events by %s %d times, want once:\n%s", subject, destinationKeys, len(windows), plan)
		return nil
	}
	return &windows[0]
}
