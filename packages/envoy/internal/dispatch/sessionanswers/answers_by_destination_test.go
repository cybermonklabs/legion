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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	destinationKeys     = "dispatch_person_words_event_keys"
	formDestinationKeys = "dispatch_person_words_form_event_keys"
	askKeys             = "dispatch_ask_event_keys"
	failedDeliveryKeys  = "dispatch_session_failed_delivery_event_keys"
)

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

	inventory, err := List(ctx, f.database.Pool, *model.ServerViewer, nil, answersReader, since, false)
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
		listed, err := List(ctx, f.database.Pool, *model.ServerViewer, nil, answersReader, since, false)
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
			items, err := List(ctx, f.database.Pool, *model.ServerViewer, nil, session, read.since, false)
			if err != nil {
				t.Fatalf("list %s's answers since %v: %v", session, read.since, err)
			}
			listed[read] = items
		}
	}
	recordOnDispatchsForm(f)
	f.send()
	for read, before := range listed {
		items, err := List(ctx, f.database.Pool, *model.ServerViewer, nil, read.session, read.since, false)
		if err != nil {
			t.Fatalf("list %s's answers since %v on Dispatch's form: %v", read.session, read.since, err)
		}
		if !reflect.DeepEqual(items, before) {
			t.Errorf("with its deliveries recorded on Dispatch's form, %s's list since %v holds %d items, want the %d it held before, each once, in the same order",
				read.session, read.since, len(items), len(before))
		}
	}
}

func TestAnItemBothReadsListKeepsTheRowOfTheReadOfTheSessionsTopic(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	form, err := native.DispatchAgentSubject("AN", answersReader)
	if err != nil {
		t.Fatal(err)
	}
	at := f.now.Add(-10 * time.Minute)
	mentioned := f.comment(fixtureComment{issue: "AN-2", author: alice, body: "@session-reader, the pool again.", at: at})
	f.commentCreated(mentioned, form)
	f.commentDelivery(mentioned, answersReader, "sent", at)
	onForm := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Only on Dispatch's form.", at: at.Add(time.Minute)})
	f.commentCreated(onForm, form)
	f.send()

	items, err := List(context.Background(), f.database.Pool, *model.ServerViewer, nil, answersReader, f.now.Add(-72*time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	relations := map[string]string{}
	for _, item := range items {
		if item.Kind == model.SessionAnswerKindComment && (item.ID == mentioned.ID || item.ID == onForm.ID) {
			relations[item.ID] = item.Relation
		}
	}
	want := map[string]string{
		mentioned.ID: model.SessionAnswerRelationMentionedYou,
		onForm.ID:    model.SessionAnswerRelationCommentedOnIssue,
	}
	if !reflect.DeepEqual(relations, want) {
		t.Errorf("the list holds the two comments on Dispatch's form with relations %v, want %v: the mention keeps its relation", relations, want)
	}
}

// TestAnEventOnDispatchsFormThatNamesNoItemLeavesTheOthers holds each read to a person's event on
// Dispatch's form of the session's copy whose payload names no id, a comment.created of payload
// {}: the full read, at the present and at a cut, and the after read each list the comment beside
// it.
func TestAnEventOnDispatchsFormThatNamesNoItemLeavesTheOthers(t *testing.T) {
	t.Parallel()
	form, err := native.DispatchAgentSubject(contracts.NoProject, answersReader)
	if err != nil {
		t.Fatal(err)
	}
	const namesNoItem = `
		insert into events (seq, type, actor, payload, notify, created_at, published_at, published_destinations)
		values (0, 'comment.created', '{"kind": "user", "id": "alice"}', '{}', false, $1, $1, $2)`
	t.Run("the full read", func(t *testing.T) {
		t.Parallel()
		f := newCommandAnswersFixture(t)
		at := f.now.Add(-time.Hour)
		f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
		f.issue("AN-1", 1, "The queue's database", nil, nil)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment, form)
		f.exec(namesNoItem, at.Add(time.Second), []string{form})
		f.send()
		for _, read := range []struct {
			name string
			ctx  context.Context
		}{
			{"at the present", t.Context()},
			{"at a cut", asof.WithCut(t.Context(), asof.CutAt(at.Add(time.Minute)))},
		} {
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, nil, answersReader, at.Add(-time.Minute), false)
			if err != nil {
				t.Fatalf("list the reader's answers %s: %v", read.name, err)
			}
			if len(items) != 1 || items[0].Kind != model.SessionAnswerKindComment || items[0].ID != comment.ID {
				t.Errorf("the reader's list %s holds %+v, want the comment %s alone", read.name, items, comment.ID)
			}
		}
	})
	t.Run("the after read", func(t *testing.T) {
		t.Parallel()
		f := afterReadFixture(t)
		at := time.Now()
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment)
		f.exec(`
			update events set published_at = null, published_destinations = '{}'
			where type = 'comment.created' and payload->>'id' = $1
		`, comment.ID)
		f.exec(namesNoItem, at, []string{form})
		f.send()
		cursor := f.position(t)
		if cursor.Unsettled.IsZero() {
			t.Fatalf("the position %+v names no unsettled publication, want the comment's", cursor)
		}
		f.exec(`
			update events set published_at = now(), published_destinations = array[$2, $3]
			where type = 'comment.created' and payload->>'id' = $1
		`, comment.ID, comment.owner.topicStem+"comment.created", form)
		f.send()

		change := f.changesSince(t, answersReader, cursor)
		f.requireChanged(t, answersReader, change.Changed, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID})
	})
}

// TestTheAnswersReadListsACopyOnDispatchsFormForTheSessionTheSQLReadersName holds the forms the
// answers read reads (dispatchForms) to the session model.DispatchFormSessionSQL names on each,
// which every other reader of a recorded subject reads: a person's comment recorded on Dispatch's
// form of a session's copy under a registered project's key of five characters, one of ten and one
// with a digit after its first letter, and for a session id with an equals sign, is listed for the
// session the builder names. A comment on the form under a well-formed key that no project holds
// is listed for no session, though the builder names one: the answers read builds the forms of the
// registered projects alone.
func TestTheAnswersReadListsACopyOnDispatchsFormForTheSessionTheSQLReadersName(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	for _, project := range []string{"AN", "INFRA", "ABCDEFGHIJ", "A1"} {
		f.exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	f.issue("AN-1", 1, "The queue's database", nil, nil)
	at := f.now.Add(-time.Hour)
	copies := []struct {
		project, session string
		listed           bool
	}{
		{project: "INFRA", session: "session-five", listed: true},
		{project: "ABCDEFGHIJ", session: "session-ten", listed: true},
		{project: "A1", session: "session-digit", listed: true},
		{project: "AN", session: "session=equals", listed: true},
		{project: "TT", session: "session-unregistered"},
	}
	subjects, comments := make([]string, len(copies)), make([]string, len(copies))
	for i, c := range copies {
		subject, err := native.DispatchAgentSubject(c.project, c.session)
		if err != nil {
			t.Fatalf("build Dispatch's form of %s under %s: %v", c.session, c.project, err)
		}
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: fmt.Sprintf("Copy %d.", i), at: at.Add(time.Duration(i) * time.Second)})
		f.commentCreated(comment, subject)
		subjects[i], comments[i] = subject, comment.ID
	}
	f.send()
	for i, c := range copies {
		var named *string
		if err := f.database.Pool.QueryRow(t.Context(), `select `+model.DispatchFormSessionSQL("$1::text"), subjects[i]).Scan(&named); err != nil {
			t.Fatalf("read the session %s names: %v", subjects[i], err)
		}
		if named == nil || *named != c.session {
			t.Errorf("model.DispatchFormSessionSQL reads %s as session %v, want %q", subjects[i], named, c.session)
		}
		items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, nil, c.session, at.Add(-time.Minute), false)
		if err != nil {
			t.Fatalf("list %s's answers: %v", c.session, err)
		}
		listed := []string{}
		for _, item := range items {
			listed = append(listed, item.Kind+" "+item.ID)
		}
		want := []string{}
		if c.listed {
			want = append(want, model.SessionAnswerKindComment+" "+comments[i])
		}
		if !slices.Equal(listed, want) {
			t.Errorf("%s's list holds %v, want %v: the comment is recorded on %s", c.session, listed, want, subjects[i])
		}
	}
}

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

func TestTheReadsOfDispatchsFormsFindEventsByTheirFunction(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ctx := context.Background()
	recordOnDispatchsForm(f)
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	forms, err := readDispatchForms(ctx, f.database.Pool, answersReader)
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	if err := f.database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	since := f.now.Add(-72 * time.Hour)
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	for number, text := range []struct {
		name, statement string
		args            []any
	}{
		{"the probe of Dispatch's forms", formsProbeQuery, []any{forms, since}},
		{"the read of Dispatch's forms", formsQuery, []any{answersReader, since, forms, serverVisibility}},
		{"an after read's probe of Dispatch's forms", formsTouchedQuery, []any{forms, since, last}},
	} {
		parameters, literals := benchtime.PreparedArguments(t, text.name, text.args...)
		seqScansOff := []string{"set local enable_seqscan = off"}
		for _, plan := range []struct {
			name    string
			request bool
			plan    json.RawMessage
		}{
			{"the owner's generic plan", false, explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("forms_read_%d", number),
				text.statement, parameters, literals, seqScansOff...)},
			{"the owner's plan for its values", false, explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement, seqScansOff, text.args...)},
			{"a request's generic plan", true, explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("forms_request_%d", number),
				text.statement, parameters, literals, asRequest...)},
			{"a request's plan for its values", true, explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement, asRequest, text.args...)},
		} {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			readsEventsByTheirIDs(t, plan.plan, subject)
			if calls := eventKeyCalls(t, plan.plan, formDestinationKeys); len(calls) != 1 || calls[0].Loops != 1 || calls[0].Rows == 0 {
				t.Errorf("%s finds the events on Dispatch's forms by the calls %v of %s, want one that finds some:\n%s",
					subject, calls, formDestinationKeys, plan.plan)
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
