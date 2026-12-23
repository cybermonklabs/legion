package sessionanswers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// destinationsIndex is the index the read finds a session's events in the window through where
// the window holds many of a person's events, as production's does and as this file's fixture
// makes the window it reads: a GIN index of published_destinations and created_at, partial on a
// person's events of the five types.
const destinationsIndex = "events_person_words_destinations"

// askPayloadIndex is the index answer_events reads the listed asks' ask.answered events through,
// by their payload id. It is the one other read of events the statement makes.
const askPayloadIndex = "events_ask_payload_id"

// TestTheAnswersReadAnswersMainsRows holds the answers read (query) to the rows main's read
// (mainQuery) answers, over the answers fixture.
//
// It first takes the inventory of the fixture: the list the reader reads over it must hold an
// item of each kind and of each relation the list holds, so the rows compared below hold every
// kind of item. Then, over the fixture as written and after each edit of an item, the two
// statements must answer the same rows, column for column and in the same order, for the reader
// and for two other sessions, with the window's start 72 hours and 7 days back. A window of 7
// days holds the reader's deliveries 4 to 6 days old too. Last, the deliveries are recorded on
// Dispatch's form (recordOnDispatchsForm): query must answer over them the rows main's read
// answered over the deliveries as they were recorded before, and each list must hold what it held
// before, each item once.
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

	type listing struct {
		session string
		since   time.Time
	}
	listed := map[listing][]model.SessionAnswer{}
	for _, session := range []string{answersReader, answersAsker, noiseSession(3)} {
		for _, window := range []time.Duration{72 * time.Hour, 7 * 24 * time.Hour} {
			read := listing{session: session, since: f.now.Add(-window)}
			items, err := List(ctx, f.database.Pool, *model.ServerViewer, session, read.since, false)
			if err != nil {
				t.Fatalf("list %s's answers since %v: %v", session, read.since, err)
			}
			listed[read] = items
		}
	}
	requireMainsRowsAcross(t, f, "the deliveries recorded on Dispatch's form", func() {
		recordOnDispatchsForm(f)
		f.send()
	})
	for read, before := range listed {
		items, err := List(ctx, f.database.Pool, *model.ServerViewer, read.session, read.since, false)
		if err != nil {
			t.Fatalf("list %s's answers since %v on Dispatch's form: %v", read.session, read.since, err)
		}
		if !reflect.DeepEqual(items, before) {
			t.Errorf("with its deliveries recorded on Dispatch's form, %s's list since %v holds %d items, want the %d it held before, each once",
				read.session, read.since, len(items), len(before))
		}
	}
}

// recordOnDispatchsForm queues the rewrite of each delivery the fixture recorded on a session's
// own subject as a release that records Dispatch's form records it (native.DispatchAgentSubject),
// by turns over the events' ids: on Dispatch's form with no project, on Dispatch's form under the
// project AN, and on both the session's own subject and Dispatch's form with no project.
func recordOnDispatchsForm(f *answersFixture) {
	f.exec(`
		update events e set published_destinations = array(
			select recorded
			from unnest(e.published_destinations) with ordinality d (subject, place)
			cross join lateral unnest(case
				when d.subject not like $1::text || '%' then array[d.subject]
				when e.id % 3 = 0 then array[$2::text || '_.' || substr(d.subject, length($1::text) + 1)]
				when e.id % 3 = 1 then array[$2::text || 'AN.' || substr(d.subject, length($1::text) + 1)]
				else array[d.subject, $2::text || '_.' || substr(d.subject, length($1::text) + 1)]
			end) recorded
			order by d.place
		)
		where exists (select 1 from unnest(e.published_destinations) d (subject) where d.subject like $1::text || '%')
	`, contracts.AgentTopicPrefix, native.DispatchAgentPrefix)
}

// requireMainsRows holds query to mainQuery's rows over the fixture as step left it, for the
// reader and two other sessions (the asker, and one of the 20 sessions of the other topics), each
// with the window's start 72 hours and 7 days back. Each statement is bound as List binds it
// (queryAnswerRows). The rows must be the same in number and order, and each column the same bytes
// the server sent, so a value that differs only in its type or its time zone differs too. main's
// read must answer some row for each, so the comparison holds something.
//
// The twelve reads run at once, each on a connection of its own from the fixture's pool, which
// store.Open sizes far above twelve (store.sharedPoolSize), so none waits for another. Each pair is
// then compared on the test's goroutine, the one that may fail t, in the order the sessions and
// windows are listed.
func requireMainsRows(t *testing.T, f *answersFixture, step string) {
	t.Helper()
	requireMainsRowsAcross(t, f, step, nil)
}

// requireMainsRowsAcross is requireMainsRows with main's six reads made first and, where rewrite
// is not nil, query's six made once rewrite has written the fixture again: query over the fixture
// rewrite leaves is held to main's rows over the fixture as it was.
func requireMainsRowsAcross(t *testing.T, f *answersFixture, step string, rewrite func()) {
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
	}
	if rewrite != nil {
		reads.Wait()
		rewrite()
	}
	for i := range comparisons {
		each := &comparisons[i]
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

// queryAnswerRows runs statement for session since since, bound as List binds the read: the
// session, the window's start, the session's own topic and the viewer, and for the read, not main's
// (mainQuery), Dispatch's forms of the session's copy (readDispatchForms). It answers why where the
// read fails, for a caller that reads off the test's goroutine, which alone may fail the test
// (requireMainsRows).
func queryAnswerRows(database *store.Store, statement, session string, since time.Time, viewer ...string) (answerRows, error) {
	args := []any{session, since, agentTopic(session)}
	for _, seen := range viewer {
		args = append(args, seen)
	}
	if statement != mainQuery {
		forms, err := readDispatchForms(context.Background(), database.Pool, session)
		if err != nil {
			return answerRows{}, fmt.Errorf("read %s's forms: %w", session, err)
		}
		args = append(args, forms)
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
// and commandQuery) to reading only the reader's deliveries in the window through destinationsIndex.
// The plans are the generic plan that a prepared statement settles on
// (explaintest.AnalyzedGenericPlan) and a plan made for the values of the read
// (explaintest.AnalyzedPlanUnder), both run and measured, with sequential scans off and no other
// setting.
//
// Under each plan, the read must read events through destinationsIndex alone, but for
// answer_events' read through askPayloadIndex (readsTheSessionsWindow), once for each arm of its
// union. The Bitmap Index Scan of the arm on the session's own topic must answer exactly the events
// the fixture delivered to the reader in the window that are a person's and of the five types, the
// one of the arm on Dispatch's forms none, the fixture recording none on them, and each Bitmap Heap
// Scan must answer each row of its bitmap: so the read reads none of the agents' events and none of
// the issue.updated events delivered to the reader in the window, none of the 4,000 events
// delivered to other sessions in the window, and none of the reader's 300 deliveries before it. No
// scan of the plan may read a relation without an index condition
// (explaintest.ScansWithoutIndexCond).
// Only commandQuery reads failed receipts: each plan must scan that window once; query must not.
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
	var indexed bool
	if err := f.database.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, destinationsIndex).Scan(&indexed); err != nil {
		t.Fatalf("look for %s: %v", destinationsIndex, err)
	}
	if !indexed {
		t.Errorf("the schema holds no index %s, which the read finds the session's events in the window through", destinationsIndex)
	}
	since := f.now.Add(-72 * time.Hour)
	const memberVisibility = `{"person":"alice","open":true,"private":true,"sees":["AN"]}`
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Private work', 'bob', 'private')`)
	f.send()
	forms, err := readDispatchForms(ctx, f.database.Pool, answersReader)
	if err != nil {
		t.Fatal(err)
	}
	topic := agentTopic(answersReader)
	delivered := f.delivered(answersReader, since)
	t.Logf("the fixture delivered %d events of a person of the five types to %s in the window", delivered, answersReader)
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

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
		args := []any{answersReader, since, topic, text.viewer, forms}
		if text.control {
			args = []any{answersReader, since, topic}
		}
		parameters, literals := benchtime.PreparedArguments(t, "the answers read", args...)
		genericPlan, planUnder := explaintest.AnalyzedGenericPlan, explaintest.AnalyzedPlanUnder
		if text.control {
			genericPlan, planUnder = explaintest.GenericPlan, explainedUnder
		}
		plans := []struct {
			name string
			plan json.RawMessage
		}{
			{"the generic plan", genericPlan(t, ctx, connection, fmt.Sprintf("answers_read_%d", number),
				text.statement, parameters, literals, "set local enable_seqscan = off")},
			{"the plan for its values", planUnder(t, ctx, f.database.Pool, text.statement,
				[]string{"set local enable_seqscan = off"}, args...)},
		}
		for _, plan := range plans {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the window's every event from a read of the session's",
					plan.plan, func(t testing.TB) { readsTheSessionsWindow(t, plan.plan, subject) })
				continue
			}
			var failedReceiptScans int
			for _, node := range explaintest.Nodes(t, plan.plan) {
				if isFailedReceiptScan(node) {
					failedReceiptScans++
				}
			}
			if failedReceiptScans != text.failedReceiptScans {
				t.Errorf("%s reads the session's failed receipt window %d times, want %d:\n%s",
					subject, failedReceiptScans, text.failedReceiptScans, plan.plan)
			}
			if arms := readsTheSessionsWindow(t, plan.plan, subject); arms != nil {
				for arm, want := range map[string]int{"@>": delivered, "&&": 0} {
					read := arms[arm]
					t.Logf("%s: %s of %s, Index Cond %s, %v rows in %v loop(s)",
						subject, read.Bitmap.Type, read.Bitmap.Index, read.Bitmap.IndexCond, read.Bitmap.Rows, read.Bitmap.Loops)
					if read.Bitmap.Loops != 1 || read.Bitmap.Rows != float64(want) {
						t.Errorf("%s reads %v rows through %s by %s in each of %v loops, want once the %d events the fixture delivered to %s in the window on that arm's subjects:\n%s",
							subject, read.Bitmap.Rows, destinationsIndex, arm, read.Bitmap.Loops, want, answersReader, plan.plan)
					}
					if read.Scan.Rows != read.Bitmap.Rows || read.Scan.RowsRemovedByFilter != 0 {
						t.Errorf("%s answers %v of the %v rows its bitmap by %s holds and removes %v by its filter, want every row and none removed by its filter or its recheck:\n%s",
							subject, read.Scan.Rows, read.Bitmap.Rows, arm, read.Scan.RowsRemovedByFilter, plan.plan)
					}
				}
			}
			requireKeyedAnswersPlan(t, plan.plan, subject)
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

// readsTheSessionsWindow holds plan, a plan of an answers read, run or only explained, to its read
// of events, by each node's type, relation, index and index condition alone.
// Each arm of the destination union (destinationArms) is one Bitmap Heap Scan through
// destinationsIndex, whose Index Cond names both published_destinations and created_at: the arm
// on the session's own topic tests it with @>, and the arm on Dispatch's forms of its copy with
// &&. The other event reads are answer_events' per-ask probes and failed_receipt_ids' scan of the
// session's failed receipts in the window. It returns the two destination scans by their test, @>
// and &&, or nil unless the plan holds exactly one of each. Each failure names subject and prints
// the plan through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsTheSessionsWindow(t testing.TB, plan json.RawMessage, subject string) map[string]*explaintest.BitmapHeapScan {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "events" || node.Type == "Bitmap Heap Scan" {
			continue
		}
		if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == askPayloadIndex {
			continue
		}
		if isFailedReceiptScan(node) {
			continue
		}
		t.Errorf("%s reads events by %s, want a Bitmap Heap Scan through %s or an indexed read by ask or session actor:\n%s",
			subject, node, destinationsIndex, plan)
	}
	var reads []explaintest.BitmapHeapScan
	for _, scan := range explaintest.BitmapHeapScans(t, plan, "events") {
		answerEvents := len(scan.BitmapIndexScans) > 0 && !slices.ContainsFunc(scan.BitmapIndexScans, func(index explaintest.Node) bool {
			return index.Index != askPayloadIndex
		})
		if answerEvents {
			continue
		}
		if isFailedReceiptScan(scan.Bitmap) {
			continue
		}
		if scan.Bitmap.Type != "Bitmap Index Scan" || scan.Bitmap.Index != destinationsIndex {
			t.Errorf("%s reads events by a Bitmap Heap Scan through %s, want one Bitmap Index Scan of %s:\n%s",
				subject, scan.Bitmap, destinationsIndex, plan)
			continue
		}
		if cond := scan.Bitmap.IndexCond; !explaintest.CondNamesFirstKey(cond, "published_destinations") ||
			!explaintest.CondNamesFirstKey(cond, "created_at") {
			t.Errorf("%s reads %s on `%s`, want a condition on both published_destinations and created_at, which keeps the read to the session's events in the window:\n%s",
				subject, scan.Bitmap, scan.Bitmap.IndexCond, plan)
			continue
		}
		reads = append(reads, scan)
	}
	arms := map[string]*explaintest.BitmapHeapScan{}
	for index := range reads {
		arm := "@>"
		if strings.Contains(reads[index].Bitmap.IndexCond, "&&") {
			arm = "&&"
		}
		if arms[arm] != nil {
			t.Errorf("%s reads events through %s twice by %s, want once:\n%s", subject, destinationsIndex, arm, plan)
			return nil
		}
		arms[arm] = &reads[index]
	}
	if arms["@>"] == nil || arms["&&"] == nil {
		t.Errorf("%s reads events through %s %d times, want once on the session's own topic (@>) and once on Dispatch's forms of its copy (&&):\n%s",
			subject, destinationsIndex, len(reads), plan)
		return nil
	}
	return arms
}

func isFailedReceiptScan(node explaintest.Node) bool {
	return node.Index == "events_session_failed_message_deliveries" &&
		explaintest.CondNamesFirstKey(node.IndexCond, "id") &&
		explaintest.CondNamesFirstKey(node.IndexCond, "created_at")
}
