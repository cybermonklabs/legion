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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recipientsIndex is the index the read finds a session's rows of event_recipients in the window
// through: partial on a session's rows of a person's words, keyed by (addressee, event_at).
const recipientsIndex = "event_recipients_session"

const eventsKey = "events_pkey"

// askPayloadIndex is the index answer_events reads the listed asks' ask.answered events through,
// by their payload id. The one other read of events the statement makes of a post is of its
// receipts, by the post (isKindLookup).
const askPayloadIndex = "events_ask_payload_id"

// TestTheAnswersReadAnswersMainsRows holds the answers read (query) to the rows main's read
// (mainQuery) answers over the answers fixture, as release 1 departs from them on purpose: every
// message the base writes is a comment with the same id, which the read lists once
// (releaseOneRows).
//
// It first takes the inventory of the fixture: the list the reader reads over it must hold an
// item of each kind and of each relation the list holds, so the rows compared below hold every
// kind of item. Then, over the fixture as written and after each edit of an item, the two
// statements must answer the same rows by that rule, column for column and in the same order, for
// the reader and for two other sessions, with the window's start 72 hours and 7 days back. A window
// of 7 days holds the reader's deliveries 4 to 6 days old too.
//
// Last, with the same deliveries recorded on Dispatch's form and their rows written again by the
// catch-up pass, each event has one row for each of its sessions, also where it names one on both
// subjects, and each list holds the same items in the same order.
func TestTheAnswersReadAnswersMainsRows(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ctx := context.Background()
	since := f.now.Add(-72 * time.Hour)

	inventory, err := List(ctx, f.database.Pool, *model.ServerViewer, answersReader, since, false, false)
	if err != nil {
		t.Fatalf("list the reader's answers: %v", err)
	}
	kinds, relations := map[string]bool{}, map[string]bool{}
	for _, item := range inventory {
		kinds[item.Kind] = true
		relations[item.Relation] = true
	}
	for _, kind := range []string{
		model.SessionAnswerKindAnswer, model.SessionAnswerKindComment, model.SessionAnswerKindDeclined, model.SessionAnswerKindMessage,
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
	// again (the answer and the close refuse an ask that is resolved), so it has no step of its own.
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
			if item := listed(model.SessionAnswerKindComment, items.onIssueMessage.ID); item.EditedAt == nil || item.Text != "Ship it tomorrow." {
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
		listed, err := List(ctx, f.database.Pool, *model.ServerViewer, answersReader, since, false, false)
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
	lists := func() map[listing][]model.SessionAnswer {
		t.Helper()
		read := map[listing][]model.SessionAnswer{}
		for _, session := range []string{answersReader, answersAsker, noiseSession(3)} {
			for _, window := range []time.Duration{72 * time.Hour, 7 * 24 * time.Hour} {
				key := listing{session: session, since: f.now.Add(-window)}
				items, err := List(ctx, f.database.Pool, *model.ServerViewer, session, key.since, false, false)
				if err != nil {
					t.Fatalf("list %s's answers since %v: %v", session, key.since, err)
				}
				read[key] = items
			}
		}
		return read
	}
	publishedRows := func() []string {
		t.Helper()
		rows, err := f.database.Pool.Query(ctx, `
			select event_id || ' ' || addressee from event_recipients where reason = $1 order by event_id, addressee
		`, model.RecipientReasonPublished)
		if err != nil {
			t.Fatalf("read the rows of the published copies: %v", err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the rows of the published copies: %v", err)
		}
		return read
	}
	listed, rows := lists(), publishedRows()
	recordOnDispatchsForm(f)
	f.exec(`update event_recipients set comment_id = null where reason = $1`, model.RecipientReasonPublished)
	f.exec(`delete from event_recipients where reason = $1`, model.RecipientReasonPublished)
	f.exec(`delete from event_recipients_catch_up`)
	f.send()
	catchUp(t, f)
	if again := publishedRows(); len(rows) == 0 || !slices.Equal(again, rows) {
		t.Errorf("the catch-up pass writes %d rows of the deliveries on Dispatch's form, want the %d of the deliveries on the agent subjects: one for each session of an event",
			len(again), len(rows))
	}
	for read, items := range lists() {
		if before := listed[read]; !reflect.DeepEqual(items, before) {
			t.Errorf("with its deliveries recorded on Dispatch's form, %s's list since %v holds %d items, want the %d it held before, each once, in the same order",
				read.session, read.since, len(items), len(before))
		}
	}
}

// recordOnDispatchsForm records each copy of the fixture that is on an agent subject on Dispatch's
// form of the session's copy: a third under no project, a third under project AN, and a third
// under no project beside the agent subject, so those events name each session twice.
func recordOnDispatchsForm(f *answersFixture) {
	f.exec(`
		update event_delivery_state e set published_destinations = array(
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

// requireMainsRows holds query to mainQuery's rows over the fixture as step left it, as release 1
// answers them (sameAnswerRows), for the reader and two other sessions (the asker, and one of the 20
// sessions of the other topics), each with the window's start 72 hours and 7 days back. Each
// statement is bound as its List binds it:
// query the session, the window's start and a viewer that reads every project, and mainQuery the
// session's topic too (mainsArguments). The rows must be the same in number and order, and each
// column the same bytes the server sent, so a value that differs only in its type or its time zone
// differs too. main's read must answer some row for each, so the comparison holds something.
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
		reads.Go(func() {
			each.want, each.wantErr = queryAnswerRows(f.database, mainQuery, each.session, mainsArguments(each.session, each.since))
		})
		reads.Go(func() {
			each.got, each.gotErr = queryAnswerRows(f.database, queries.of(legacyReader), each.session, []any{each.session, each.since, serverVisibility})
		})
	}
	reads.Wait()
	var mains []answerRows
	for _, each := range comparisons {
		if each.wantErr != nil {
			t.Fatal(each.wantErr)
		}
		if each.gotErr != nil {
			t.Fatal(each.gotErr)
		}
		mains = append(mains, each.want)
	}
	shapes, err := messageShapes(f.database, mains...)
	if err != nil {
		t.Fatal(err)
	}
	for _, each := range comparisons {
		if len(each.want.raw) == 0 {
			t.Errorf("%s: main's read answers no row, so the comparison holds nothing", each.subject)
		}
		sameAnswerRows(t, each.subject, each.session, each.got, each.want, shapes)
	}
}

// sameAnswerRows holds got, what query answered session as subject, to want, what mainQuery answered
// it: the same columns but for direct, which main's read has no counterpart of, and the same rows in
// the same order, as release 1 departs from them (releaseOneRows), each column the same bytes the
// server sent and null only where main's is. It fails t through Errorf for each difference, and
// answers false where no row can be compared.
func sameAnswerRows(t testing.TB, subject, session string, got, want answerRows, shapes map[string]messageShape) bool {
	t.Helper()
	direct := got.column("direct")
	if direct < 0 {
		t.Errorf("%s answers no direct column", subject)
		return false
	}
	rows := got.without(direct)
	if !slices.Equal(rows.columns, want.columns) {
		t.Errorf("%s answers the columns %v without direct, want main's %v", subject, rows.columns, want.columns)
		return false
	}
	expected := releaseOneRows(want, session, shapes)
	if len(got.raw) != len(expected) {
		t.Errorf("%s answers %d rows, want release 1's %d of main's %d:\n%s\nmain's:\n%s", subject, len(got.raw), len(expected), len(want.raw), got, want)
		return false
	}
	same := func(a, b []byte) bool { return bytes.Equal(a, b) && (a == nil) == (b == nil) }
	for row, each := range expected {
		if got.values[row][direct] != each.set["direct"] {
			t.Errorf("%s answers row %d's direct as %v, want release 1's %v", subject, row, got.values[row][direct], each.set["direct"])
		}
		for column := range want.raw[each.main] {
			name, _, _ := strings.Cut(want.columns[column], " (type ")
			if value, set := each.set[name]; set {
				if rows.values[row][column] != value {
					t.Errorf("%s answers row %d's %s as %v, want release 1's %v (main's %v)", subject, row, name,
						rows.values[row][column], value, want.values[each.main][column])
				}
				continue
			}
			if !same(rows.raw[row][column], want.raw[each.main][column]) {
				t.Errorf("%s answers row %d's %s as %v, want main's %v", subject, row, name,
					rows.values[row][column], want.values[each.main][column])
			}
		}
	}
	return true
}

type releaseOneRow struct {
	main int
	set  map[string]any
}

// releaseOneRows are the rows that release 1 answers session for the rows want of main's read: each
// message as the comment of the same id, once where main's read gives its row as a comment too, in a
// message's kind only where a message frame brought it to the session.
func releaseOneRows(want answerRows, session string, shapes map[string]messageShape) []releaseOneRow {
	kind, id, issue := want.column("kind"), want.column("id"), want.column("issue_key")
	targeted, repliesToSession := want.column("targeted"), want.column("replies_to_session")
	messages := map[string]bool{}
	for row := range want.raw {
		if string(want.raw[row][kind]) == model.SessionAnswerKindMessage {
			messages[string(want.raw[row][id])] = true
		}
	}
	var rows []releaseOneRow
	for row := range want.raw {
		postKind, postID := string(want.raw[row][kind]), string(want.raw[row][id])
		set := map[string]any{"direct": false}
		switch {
		case postKind == model.SessionAnswerKindComment && messages[postID]:
			continue
		case postKind == model.SessionAnswerKindMessage:
			shape, direct := shapes[postID], want.raw[row][issue] == nil
			framed := slices.Contains(shape.framedTo, session)
			set["direct"], set["targeted"] = direct, framed
			set["mentioned"], set["in_comment_thread"] = want.values[row][targeted] == true, shape.replies
			set["replies_to_session"] = (direct || framed) && want.values[row][repliesToSession] == true
			if !framed {
				set["kind"] = model.SessionAnswerKindComment
			}
		}
		rows = append(rows, releaseOneRow{main: row, set: set})
	}
	return rows
}

// messageShape is what main's rows do not tell of a message: whether it replies to another, and the
// sessions that a message frame brought it to.
type messageShape struct {
	replies  bool
	framedTo []string
}

func messageShapes(database *store.Store, rows ...answerRows) (map[string]messageShape, error) {
	var ids []string
	for _, answered := range rows {
		kind, id := answered.column("kind"), answered.column("id")
		for _, row := range answered.raw {
			if string(row[kind]) == model.SessionAnswerKindMessage {
				ids = append(ids, string(row[id]))
			}
		}
	}
	found, err := database.Pool.Query(context.Background(), `
		select m.id::text, m.in_reply_to is not null, array(
			select distinct coalesce(receipt.payload->>'session_id', '') from `+postReceipts("receipt", "m.id::text")+`
			  and receipt.type = 'message.delivery' and receipt.payload->>'state' in `+model.DeliveryTakenStatesSQL+`
		) from messages m where m.id::text = any($1::text[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the shapes of the messages: %w", err)
	}
	shapes := make(map[string]messageShape, len(ids))
	var id string
	var shape messageShape
	if _, err := pgx.ForEachRow(found, []any{&id, &shape.replies, &shape.framedTo}, func() error {
		shapes[id] = messageShape{replies: shape.replies, framedTo: slices.Clone(shape.framedTo)}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the shapes of the messages: %w", err)
	}
	return shapes, nil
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

func mainsArguments(session string, since time.Time) []any {
	return []any{session, since, agentTopic(session), serverVisibility}
}

func readAnswerRows(t *testing.T, database *store.Store, statement, session string, arguments []any) answerRows {
	t.Helper()
	answered, err := queryAnswerRows(database, statement, session, arguments)
	if err != nil {
		t.Fatal(err)
	}
	return answered
}

// queryAnswerRows returns the error instead of failing a test, for callers off the test goroutine
// (requireMainsRows).
func queryAnswerRows(database *store.Store, statement, session string, arguments []any) (answerRows, error) {
	rows, err := database.Pool.Query(context.Background(), statement, arguments...)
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

// TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex holds the answers reads (queries, and
// asOfQueries at the newest event) to reading only the
// reader's rows of event_recipients in the window, through recipientsIndex, and each row's event
// through eventsKey. The plans are the generic plan that a prepared statement settles on
// (explaintest.AnalyzedGenericPlan) and a plan made for the values of the read
// (explaintest.AnalyzedPlanUnder), both run and measured, with sequential scans off and no other
// setting.
//
// Under each plan, the read must read event_recipients through recipientsIndex alone, by an Index
// Scan or by a Bitmap Heap Scan of its one Bitmap Index Scan, whose Index Cond names both the
// addressee and event_at, and events by one probe of eventsKey, but for answer_events' read
// through askPayloadIndex and failed_receipt_ids' scan (readsTheSessionsWindow). The index read
// must answer exactly the rows the fixture wrote for the reader from an hour before the window,
// one for each event of a person of the five types that reached it, once, the scan must keep each
// of them, and the probe must answer each of their events: so the read reads no row of the 4,000
// events delivered to other sessions in the window, none of the reader's 300 rows before that hour
// and none of the earlier rows of writeEarlierNoise, and none of the agents' events or the
// issue.updated events delivered to the reader in the window, of which the fixture holds no row.
// No scan of the plan may read a relation without an index condition
// (explaintest.ScansWithoutIndexCond).
// Only the reads with command outcomes read the session's failed attempts: each plan must scan that
// window once (failedAttemptScans); the others must not.
//
// The control is main's text, which reads the window's person's events and tests the session's
// topic on their published_destinations: the check of the read, run on it, must fail under each
// plan, and the test fails when it passes, since the check would then be one that cannot fail.
// That check reads each node's type, relation, index and index condition, never what a run
// measured, so the control's two plans are the same plans explained and not run
// (explaintest.GenericPlan, explainedUnder). The member's read holds the same under a viewer that
// reads one project of two.
func TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ctx := context.Background()
	var indexed bool
	if err := f.database.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, recipientsIndex).Scan(&indexed); err != nil {
		t.Fatalf("look for %s: %v", recipientsIndex, err)
	}
	if !indexed {
		t.Errorf("the schema holds no index %s, which the read finds the session's rows in the window through", recipientsIndex)
	}
	since := f.now.Add(-72 * time.Hour)
	const memberVisibility = `{"person":"alice","open":true,"private":true,"sees":["AN"]}`
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Private work', 'bob', 'private')`)
	f.writeBeforeTheWindow()
	f.send()
	delivered := f.delivered(answersReader, since.Add(-time.Hour), f.now)
	t.Logf("the fixture delivered %d events of a person of the five types to %s from an hour before the window", delivered, answersReader)
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	newest := f.newest(t)
	texts := []struct {
		name, statement    string
		arguments          []any
		control            bool
		failedAttemptScans int
	}{
		{"the legacy answers read", queries.of(legacyReader), []any{answersReader, since, serverVisibility}, false, 0},
		{"the command-capable answers read", queries.of(commandReader), []any{answersReader, since, serverVisibility}, false, 1},
		{"the member's answers read", queries.of(legacyReader), []any{answersReader, since, memberVisibility}, false, 0},
		{"the answers read as of a position", asOfQueries.of(legacyReader), []any{answersReader, since, serverVisibility, newest, []string{}}, false, 0},
		{"the command-capable answers read as of a position", asOfQueries.of(commandReader), []any{answersReader, since, serverVisibility, newest, []string{}}, false, 1},
		{"main's answers read", mainQuery, mainsArguments(answersReader, since), true, 0},
	}
	for number, text := range texts {
		parameters, literals := benchtime.PreparedArguments(t, text.name, text.arguments...)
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
				[]string{"set local enable_seqscan = off"}, text.arguments...)},
		}
		for _, plan := range plans {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the window's every event from a read of the session's rows",
					plan.plan, func(t testing.TB) { readsTheSessionsWindow(t, plan.plan, subject) })
				continue
			}
			if scans := failedAttemptScans(t, plan.plan, subject); scans != text.failedAttemptScans {
				t.Errorf("%s reads the window of the session's failed attempts %d times, want %d:\n%s",
					subject, scans, text.failedAttemptScans, plan.plan)
			}
			if read := readsTheSessionsWindow(t, plan.plan, subject); read != nil {
				t.Logf("%s reads event_recipients by %s and events by %s", subject, read.rows, read.events)
				if read.index.Loops != 1 || read.index.Rows != float64(delivered) {
					t.Errorf("%s reads %v rows through %s in each of %v loops, want once the %d rows the fixture wrote for %s from an hour before the window:\n%s",
						subject, read.index.Rows, recipientsIndex, read.index.Loops, delivered, answersReader, plan.plan)
				}
				if read.rows.Rows != read.index.Rows || read.rows.RowsRemovedByFilter != 0 || read.rows.RowsRemovedByIndexRecheck != 0 {
					t.Errorf("%s keeps %v of the %v rows %s answers, removing %v by its filter and %v by its recheck, want every row and none removed:\n%s",
						subject, read.rows.Rows, read.index.Rows, recipientsIndex, read.rows.RowsRemovedByFilter, read.rows.RowsRemovedByIndexRecheck, plan.plan)
				}
				if read.events.Loops != float64(delivered) || read.events.Rows != 1 || read.events.RowsRemovedByFilter != 0 {
					t.Errorf("%s probes %s %v times, answering %v rows a probe and removing %v by its filter, want once for each of the %d rows, each answering its event:\n%s",
						subject, eventsKey, read.events.Loops, read.events.Rows, read.events.RowsRemovedByFilter, delivered, plan.plan)
				}
			}
			requireKeyedAnswersPlan(t, plan.plan, subject)
		}
	}
}

// requireKeyedAnswersPlan holds plan to reading every table under an index condition, but three that a rule asks whole: of a
// direct message projects, with a row for each project, and session_projects_filled, with one at most, and of what a limited
// member wrote people, with a row for each person.
func requireKeyedAnswersPlan(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	unkeyed := slices.DeleteFunc(explaintest.ScansWithoutIndexCond(t, plan), func(scan string) bool {
		return scan == "Seq Scan on projects" || scan == "Seq Scan on session_projects_filled" || scan == "Seq Scan on people"
	})
	if len(unkeyed) > 0 {
		t.Errorf("%s reads %v under no index condition:\n%s", subject, unkeyed, plan)
	}
}

// TestTheCutAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex holds both answers reads at a cut
// (cutQueries), bound to the cut as the store binds them (asof.Bind), to reading
// the reader's rows of event_recipients through recipientsIndex from an hour before the window's
// start to the cut and no further: the events shadow bounds its events' created_at by the cut, and
// the planner does not carry that bound onto a row's event_at. The cut is 45 minutes before the
// fixture's now, so the reader holds rows of the fixture on both sides of it. The plans are the
// generic plan and the plan for the read's values, run and measured with sequential scans off, as
// TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex reads them.
//
// Under each plan, the read must read recipientsIndex once, by an Index Cond that names the
// addressee and bounds event_at from below and from above, and that read must answer exactly the
// rows the fixture wrote for the reader from an hour before the window's start to the cut,
// removing none.
func TestTheCutAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ctx := context.Background()
	cut := asof.CutAt(f.now.Add(-45 * time.Minute))
	since := cut.Time().Add(-72 * time.Hour)
	f.writeBeforeTheWindow()
	f.send()
	delivered, after := f.delivered(answersReader, since.Add(-time.Hour), cut.Time()), f.delivered(answersReader, cut.Time().Add(time.Microsecond), f.now)
	if after == 0 {
		t.Fatalf("the fixture delivered no event of a person of the five types to %s after the cut %s, so no read could reach past it", answersReader, cut)
	}
	t.Logf("the fixture delivered %d events of a person of the five types to %s from an hour before the window's start to the cut, and %d after it",
		delivered, answersReader, after)
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	arguments := []any{answersReader, since, cut.Time(), serverVisibility}
	for number, text := range []struct{ name, statement string }{
		{"the legacy answers read at a cut", cutQueries.of(legacyReader)},
		{"the command-capable answers read at a cut", cutQueries.of(commandReader)},
	} {
		bound, err := asof.Bind(text.statement, cut)
		if err != nil {
			t.Fatalf("bind %s to the cut %s: %v", text.name, cut, err)
		}
		parameters, literals := benchtime.PreparedArguments(t, text.name, arguments...)
		for _, plan := range []struct {
			name string
			plan json.RawMessage
		}{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("cut_answers_read_%d", number),
				bound, parameters, literals, "set local enable_seqscan = off")},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, bound,
				[]string{"set local enable_seqscan = off"}, arguments...)},
		} {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			var reads []explaintest.Node
			for _, node := range explaintest.Nodes(t, plan.plan) {
				if node.Index == recipientsIndex {
					reads = append(reads, node)
				}
			}
			if len(reads) != 1 {
				t.Errorf("%s reads %s %d times, want once:\n%s", subject, recipientsIndex, len(reads), plan.plan)
				continue
			}
			read := reads[0]
			if !explaintest.CondNamesFirstKey(read.IndexCond, "addressee") ||
				!strings.Contains(read.IndexCond, "event_at >=") || !strings.Contains(read.IndexCond, "event_at <=") {
				t.Errorf("%s reads %s on `%s`, want a condition on the addressee and on event_at from an hour before the window's start to the cut:\n%s",
					subject, read, read.IndexCond, plan.plan)
			}
			if read.Loops != 1 || read.Rows != float64(delivered) || read.RowsRemovedByFilter != 0 {
				t.Errorf("%s reads %v rows through %s in each of %v loops and removes %v by its filter, want once the %d rows the fixture wrote for %s from an hour before the window's start to the cut:\n%s",
					subject, read.Rows, recipientsIndex, read.Loops, read.RowsRemovedByFilter, delivered, answersReader, plan.plan)
			}
		}
	}
}

func (f *answersFixture) writeBeforeTheWindow() {
	f.commentCreated(f.comment(fixtureComment{issue: "AN-4", author: alice, body: "The queue is empty.", at: f.now.Add(-72*time.Hour - 50*time.Minute)}),
		agentTopic(answersReader))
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

// sessionsWindowRead is what readsTheSessionsWindow finds of S1 in a plan: its read of
// recipientsIndex (index), the scan of event_recipients that answers its rows (rows: the same
// Index Scan, or the Bitmap Heap Scan above the index's Bitmap Index Scan), and its one probe of
// events.
type sessionsWindowRead struct {
	index, rows, events explaintest.Node
}

// readsTheSessionsWindow holds plan, a plan of an answers read, run or only explained, to its
// reads of event_recipients and of events, by each node's type, relation, index and index
// condition alone. S1 reads event_recipients through recipientsIndex alone, by an Index Scan or a
// Bitmap Heap Scan of its one Bitmap Index Scan, whose Index Cond names both the addressee and
// event_at, and probes events by one Index Scan of eventsKey by the event's id. The other event
// reads are answer_events' per-ask reads through askPayloadIndex, the intent arm's one probe of an
// intent's event by its id (isOwnWriteProbe), the read of a listed post's receipts by the post that
// gives it its kind (isKindLookup), and, as of a position, the reads of a post's receipts by the post
// (isReceiptLookup, isMovedReceiptLookup). It returns S1's reads, or nil if the plan holds none or
// more than one of either. Each failure names subject and prints the plan through t.Errorf, which
// is what a control reads (explaintest.RequireControlFails).
func readsTheSessionsWindow(t testing.TB, plan json.RawMessage, subject string) *sessionsWindowRead {
	t.Helper()
	keyed := func(index explaintest.Node) bool {
		return index.Index == recipientsIndex &&
			explaintest.CondNamesFirstKey(index.IndexCond, "addressee") && explaintest.CondNamesFirstKey(index.IndexCond, "event_at")
	}
	var reads []sessionsWindowRead
	var probes []explaintest.Node
	ownWrites := 0
	nodes := explaintest.Nodes(t, plan)
	for at, node := range nodes {
		switch {
		case node.Relation == "event_recipients" && node.Type == "Bitmap Heap Scan":
		case node.Relation == "event_recipients":
			if node.Type != "Index Scan" || !keyed(node) {
				t.Errorf("%s reads event_recipients by %s on `%s`, want a read of %s whose condition names both addressee and event_at, which keeps the read to the session's rows in the window:\n%s",
					subject, node, node.IndexCond, recipientsIndex, plan)
				continue
			}
			reads = append(reads, sessionsWindowRead{index: node, rows: node})
		case node.Relation != "events" || node.Type == "Bitmap Heap Scan":
		case isOwnWriteProbe(node):
			ownWrites++
		case (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == askPayloadIndex:
		case isReceiptLookup(node) || isMovedReceiptLookup(node) || isKindLookup(nodes, at):
		case node.Type == "Index Scan" && node.Index == eventsKey && explaintest.CondNamesFirstKey(node.IndexCond, "id"):
			probes = append(probes, node)
		default:
			t.Errorf("%s reads events by %s, want a probe of %s by the row's event, or an indexed read by ask or by post:\n%s",
				subject, node, eventsKey, plan)
		}
	}
	for _, scan := range explaintest.BitmapHeapScans(t, plan, "event_recipients") {
		if scan.Bitmap.Type != "Bitmap Index Scan" || !keyed(scan.Bitmap) {
			t.Errorf("%s reads event_recipients by a Bitmap Heap Scan through %s on `%s`, want one Bitmap Index Scan of %s whose condition names both addressee and event_at:\n%s",
				subject, scan.Bitmap, scan.Bitmap.IndexCond, recipientsIndex, plan)
			continue
		}
		reads = append(reads, sessionsWindowRead{index: scan.Bitmap, rows: scan.Scan})
	}
	for _, scan := range explaintest.BitmapHeapScans(t, plan, "events") {
		if len(scan.BitmapIndexScans) == 0 || slices.ContainsFunc(scan.BitmapIndexScans, func(index explaintest.Node) bool {
			return index.Index != askPayloadIndex && index.Index != receiptsIndex
		}) {
			t.Errorf("%s reads events by a Bitmap Heap Scan through %s, want a probe of %s by the row's event, or an indexed read by ask or by post:\n%s",
				subject, scan.Bitmap, eventsKey, plan)
		}
	}
	if ownWrites != 1 {
		t.Errorf("%s probes an intent's event %d times, want once in the intent arm:\n%s", subject, ownWrites, plan)
	}
	if len(reads) != 1 || len(probes) != 1 {
		t.Errorf("%s reads event_recipients through %s %d times and probes events through %s %d times, want each once:\n%s",
			subject, recipientsIndex, len(reads), eventsKey, len(probes), plan)
		return nil
	}
	read := reads[0]
	read.events = probes[0]
	return &read
}

func failedAttemptScans(t testing.TB, plan json.RawMessage, subject string) int {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	children := explaintest.Children(nodes)
	scans := 0
	for at, node := range nodes {
		if node.Relation != "comment_deliveries" || node.Alias != "failed" {
			continue
		}
		scans++
		cond := node.IndexCond
		for _, child := range children[at] {
			if nodes[child].Type == "Bitmap Index Scan" {
				cond = nodes[child].IndexCond
			}
		}
		if !explaintest.CondNamesFirstKey(cond, "session_id") || !explaintest.CondNamesFirstKey(cond, "created_at") {
			t.Errorf("%s reads the session's failed attempts by %s on `%s`, want a condition on both session_id and created_at:\n%s",
				subject, node, cond, plan)
		}
	}
	return scans
}

// isKindLookup is whether nodes[at] is the read of a listed post's receipts that gives the post its
// kind (deliveredAsMessage): a read of receiptsIndex whose condition names the post.
func isKindLookup(nodes []explaintest.Node, at int) bool {
	return nodes[at].Index == receiptsIndex && strings.HasPrefix(scanAlias(nodes, at), "reached") && strings.Contains(nodes[at].IndexCond, "COALESCE")
}

// isOwnWriteProbe is the intent arm's probe of an intent's event by its id, by which it tells an
// intent its post's own write committed (ownWrite). EXPLAIN names each probe after the first by
// the alias with a suffix of its own (own_write_1).
func isOwnWriteProbe(node explaintest.Node) bool {
	return (node.Alias == "own_write" || strings.HasPrefix(node.Alias, "own_write_")) && node.Type == "Index Scan" &&
		node.Index == eventsKey && explaintest.CondNamesFirstKey(node.IndexCond, "id")
}
