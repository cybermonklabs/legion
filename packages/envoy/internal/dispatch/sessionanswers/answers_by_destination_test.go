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
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// destinationsIndex is the index the read finds a session's events in the window through where
// the window holds many of a person's events, as production's does and as this file's fixture
// makes the window it reads: a GIN index of published_destinations and created_at, partial on a
// person's events of the five types.
const destinationsIndex = "events_person_words_destinations"

// askPayloadIndex is the index answer_events reads the listed asks' ask.answered events through,
// by their payload id. The one other read of events the statement makes is of the receipt of a
// send, by its id (readsAReceipt).
const askPayloadIndex = "events_ask_payload_id"

// readsAReceipt is whether node reads events by the id of the receipt of one attempt's send
// (deliveredAsMessage).
func readsAReceipt(node explaintest.Node) bool {
	return node.Type == "Index Scan" && strings.HasPrefix(node.Alias, "sent") && node.Index == "events_pkey" && strings.Contains(node.IndexCond, "(id = ")
}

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
	listed := map[listing][]model.SessionAnswer{}
	for _, session := range []string{answersReader, answersAsker, noiseSession(3)} {
		for _, window := range []time.Duration{72 * time.Hour, 7 * 24 * time.Hour} {
			read := listing{session: session, since: f.now.Add(-window)}
			items, err := List(ctx, f.database.Pool, *model.ServerViewer, session, read.since, false, false)
			if err != nil {
				t.Fatalf("list %s's answers since %v: %v", session, read.since, err)
			}
			listed[read] = items
		}
	}
	recordOnDispatchsForm(f)
	f.send()
	for read, before := range listed {
		items, err := List(ctx, f.database.Pool, *model.ServerViewer, read.session, read.since, false, false)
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

	items, err := List(context.Background(), f.database.Pool, *model.ServerViewer, answersReader, f.now.Add(-72*time.Hour), false, false)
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
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, answersReader, at.Add(-time.Minute), false, false)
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
// answers read reads (readOtherForms) to the session subjectnames.AgentSessionSQL names on each,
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
		if err := f.database.Pool.QueryRow(t.Context(), `select `+subjectnames.AgentSessionSQL("$1::text"), subjects[i]).Scan(&named); err != nil {
			t.Fatalf("read the session %s names: %v", subjects[i], err)
		}
		if named == nil || *named != c.session {
			t.Errorf("subjectnames.AgentSessionSQL reads %s as session %v, want %q", subjects[i], named, c.session)
		}
		items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, c.session, at.Add(-time.Minute), false, false)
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

// requireMainsRows holds query to mainQuery's rows over the fixture as step left it, as release 1
// answers them (sameAnswerRows), for the reader and two other sessions (the asker, and one of the
// 20 sessions of the other topics), each with the window's start 72 hours and 7 days back. Each
// statement is bound as List binds it: the session, the window's start and the session's topic.
// The rows must be the same in number and order, and each column the same bytes the server sent,
// so a value that differs only in its type or its time zone differs too. main's read must answer
// some row for each, so the comparison holds something.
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
			each.got, each.gotErr = queryAnswerRows(f.database, queries.of(legacyReader), each.session, each.since, serverVisibility)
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
	replies, err := messageReplies(f.database, mains...)
	if err != nil {
		t.Fatal(err)
	}
	for _, each := range comparisons {
		if len(each.want.raw) == 0 {
			t.Errorf("%s: main's read answers no row, so the comparison holds nothing", each.subject)
		}
		sameAnswerRows(t, each.subject, each.got, each.want, replies)
	}
}

// sameAnswerRows holds got, what the legacy reader's query answered as subject, to want, what
// mainQuery answered, as release 1 answers main's rows (releaseOneRows): the same columns, and the
// same rows in the same order, each column the same bytes the server sent and null only where
// main's is, but each column release 1 sets itself, which holds the value it sets. The command
// outcome column has no counterpart in main's query, and the direct and targeted columns hold
// release 1's marks. row_answer, the ask row's own answer beside answer, is held to main's answer
// before it is removed: the query reads answer off the ask's node (R3) where main's read the
// row's. It fails t through Errorf for each difference, and answers false where no row can be
// compared.
func sameAnswerRows(t testing.TB, subject string, got, want answerRows, replies map[string]bool) bool {
	t.Helper()
	outcome := got.column("command_outcome")
	if outcome < 0 {
		t.Errorf("%s answers no command_outcome column", subject)
		return false
	}
	got = got.without(outcome)
	marks := map[string][]any{}
	for _, name := range []string{"direct", "targeted"} {
		index := got.column(name)
		if index < 0 {
			t.Errorf("%s answers no %s column", subject, name)
			return false
		}
		for row := range got.values {
			marks[name] = append(marks[name], got.values[row][index])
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
	expected := releaseOneRows(want, replies)
	if len(rows.raw) != len(expected) {
		t.Errorf("%s answers %d rows, want release 1's %d of main's %d:\n%s\nmain's:\n%s", subject, len(rows.raw), len(expected), len(want.raw), got, want)
		return false
	}
	same := func(a, b []byte) bool { return bytes.Equal(a, b) && (a == nil) == (b == nil) }
	for row, each := range expected {
		if !same(got.raw[row][rowAnswer], want.raw[each.main][answer]) {
			t.Errorf("%s answers row %d's row_answer as %v, want main's answer %v", subject, row,
				got.values[row][rowAnswer], want.values[each.main][answer])
		}
		for name, mark := range marks {
			if mark[row] != each.set[name] {
				t.Errorf("%s answers row %d's %s as %v, want release 1's %v", subject, row, name, mark[row], each.set[name])
			}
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

// releaseOneRow is a row release 1 answers in place of main's row main: the bytes of main's row in
// each column but those set names, which hold the values release 1 sets.
type releaseOneRow struct {
	main int
	set  map[string]any
}

// releaseOneRows is main's rows, want, as release 1 answers them to a reader that does not declare
// targetedComments. Every message the base writes is a comment with the same id, which the read
// lists once. Where main's read answers that id as a comment too, which its mention arm reads
// through the attempts the bridge carried to the comment, the base delivered the message to the
// session, and that row stands for both: a message, targeted, which replies to the session where
// its message replies to one the session wrote. Otherwise the message's row turns into its
// comment's, which no mention delivered and which is in a comment thread where the message replies
// to another (replies, messageReplies). A post of no issue and no document is direct, and no other
// row is targeted or replies to the session.
func releaseOneRows(want answerRows, replies map[string]bool) []releaseOneRow {
	kind, id := want.column("kind"), want.column("id")
	issue, project, repliesToSession := want.column("issue_key"), want.column("project_key"), want.column("replies_to_session")
	twinned, messageRepliesToSession := map[string]bool{}, map[string]bool{}
	for row := range want.raw {
		switch string(want.raw[row][kind]) {
		case model.SessionAnswerKindComment:
			twinned[string(want.raw[row][id])] = true
		case model.SessionAnswerKindMessage:
			messageRepliesToSession[string(want.raw[row][id])] = want.values[row][repliesToSession] == true
		}
	}
	var rows []releaseOneRow
	for row := range want.raw {
		postKind, postID := string(want.raw[row][kind]), string(want.raw[row][id])
		post := (postKind == model.SessionAnswerKindMessage || postKind == model.SessionAnswerKindComment) &&
			want.raw[row][issue] == nil && want.raw[row][project] == nil
		set := map[string]any{"direct": post, "targeted": false, "replies_to_session": false}
		switch postKind {
		case model.SessionAnswerKindMessage:
			if twinned[postID] {
				continue
			}
			set["kind"], set["mentioned"], set["in_comment_thread"] = model.SessionAnswerKindComment, false, replies[postID]
		case model.SessionAnswerKindComment:
			if replied, delivered := messageRepliesToSession[postID]; delivered {
				set["kind"], set["targeted"], set["replies_to_session"] = model.SessionAnswerKindMessage, true, replied
			}
		}
		rows = append(rows, releaseOneRow{main: row, set: set})
	}
	return rows
}

// messageReplies is which of the messages rows answer reply to another message, as the base's own
// record holds it (messages.in_reply_to): release 1 reads each as a reply in a comment thread, since
// the bridge sets its comment's reply_to to its thread's first post.
func messageReplies(database *store.Store, rows ...answerRows) (map[string]bool, error) {
	var ids []string
	for _, answered := range rows {
		kind, id := answered.column("kind"), answered.column("id")
		for _, row := range answered.raw {
			if string(row[kind]) == model.SessionAnswerKindMessage {
				ids = append(ids, string(row[id]))
			}
		}
	}
	found, err := database.Pool.Query(context.Background(),
		`select id::text from messages where id::text = any($1::text[]) and in_reply_to is not null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read which messages reply: %w", err)
	}
	replying, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which messages reply: %w", err)
	}
	replies := make(map[string]bool, len(replying))
	for _, reply := range replying {
		replies[reply] = true
	}
	return replies, nil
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
// and commandQuery) to reading only the reader's deliveries in the window through destinationsIndex.
// The plans are the generic plan that a prepared statement settles on
// (explaintest.AnalyzedGenericPlan) and a plan made for the values of the read
// (explaintest.AnalyzedPlanUnder), both run and measured, with sequential scans off and no other
// setting.
//
// Under each plan, the read must read events through destinationsIndex alone, but for
// answer_events' read through askPayloadIndex (readsTheSessionsWindow). That Bitmap Index Scan
// must answer exactly the events the fixture delivered to the reader in the window that are a
// person's and of the five types, and the Bitmap Heap Scan must answer each of them: so the read
// reads none of the agents' events and none of the issue.updated events delivered to the reader
// in the window, none of the 4,000 events delivered to other sessions in the window, and none of
// the reader's 300 deliveries before it. No scan of the plan may read a relation without an index
// condition (explaintest.ScansWithoutIndexCond).
// Only commandQuery reads failed receipts: each of its plans must read the session's failed
// attempts in the window once (failedReceiptScans), and query's none.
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
		{"the legacy answers read", queries.of(legacyReader), false, 0, serverVisibility},
		{"the command-capable answers read", queries.of(commandReader), false, 1, serverVisibility},
		{"the member's answers read", queries.of(legacyReader), false, 0, memberVisibility},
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
			if scans := failedReceiptScans(t, plan.plan, subject); scans != text.failedReceiptScans {
				t.Errorf("%s reads the session's failed receipt window %d times, want %d:\n%s",
					subject, scans, text.failedReceiptScans, plan.plan)
			}
			if read := readsTheSessionsWindow(t, plan.plan, subject); read != nil {
				if read.Bitmap.Loops != 1 || read.Bitmap.Rows != float64(delivered) {
					t.Errorf("%s reads %v rows through %s in each of %v loops, want once the %d events the fixture delivered to %s in the window:\n%s",
						subject, read.Bitmap.Rows, destinationsIndex, read.Bitmap.Loops, delivered, answersReader, plan.plan)
				}
				if read.Scan.Rows != read.Bitmap.Rows || read.Scan.RowsRemovedByFilter != 0 {
					t.Errorf("%s answers %v of the %v rows its bitmap holds and removes %v by its filter, want every row and none removed by its filter or its recheck:\n%s",
						subject, read.Scan.Rows, read.Bitmap.Rows, read.Scan.RowsRemovedByFilter, plan.plan)
				}
			}
			requireKeyedAnswersPlan(t, plan.plan, subject)
		}
	}
}

func TestTheReadsOfDispatchsFormsReadEventsThroughTheDestinationsIndex(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ctx := context.Background()
	recordOnDispatchsForm(f)
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	forms, err := readOtherForms(ctx, f.database.Pool, answersReader)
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
		{"the probe of the other forms", formsProbeQuery, []any{forms, since}},
		{"the read of the other forms", formsQueries.of(legacyReader), []any{answersReader, since, forms, serverVisibility}},
		{"an after read's probe of the other forms", formsTouchedQuery, []any{forms, since, last}},
	} {
		parameters, literals := benchtime.PreparedArguments(t, text.name, text.args...)
		for _, plan := range []struct {
			name string
			plan json.RawMessage
		}{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("forms_read_%d", number),
				text.statement, parameters, literals, "set local enable_seqscan = off")},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement,
				[]string{"set local enable_seqscan = off"}, text.args...)},
		} {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			readsDispatchsForms(t, plan.plan, subject)
			requireKeyedAnswersPlan(t, plan.plan, subject)
		}
	}
}

func readsDispatchsForms(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "events" || node.Type == "Bitmap Heap Scan" || readsAReceipt(node) {
			continue
		}
		if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == askPayloadIndex {
			continue
		}
		t.Errorf("%s reads events by %s, want a Bitmap Heap Scan through %s or an indexed read by ask:\n%s",
			subject, node, destinationsIndex, plan)
	}
	reads := 0
	for _, scan := range explaintest.BitmapHeapScans(t, plan, "events") {
		if len(scan.BitmapIndexScans) > 0 && !slices.ContainsFunc(scan.BitmapIndexScans, func(index explaintest.Node) bool {
			return index.Index != askPayloadIndex
		}) {
			continue
		}
		reads++
		if scan.Bitmap.Type != "Bitmap Index Scan" || scan.Bitmap.Index != destinationsIndex ||
			!strings.Contains(scan.Bitmap.IndexCond, "published_destinations &&") {
			t.Errorf("%s reads events by a Bitmap Heap Scan through %s on `%s`, want one Bitmap Index Scan of %s by published_destinations &&:\n%s",
				subject, scan.Bitmap, scan.Bitmap.IndexCond, destinationsIndex, plan)
		}
	}
	if reads != 1 {
		t.Errorf("%s reads events through %s %d times, want once:\n%s", subject, destinationsIndex, reads, plan)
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
// The destination arm is one Bitmap Heap Scan through destinationsIndex, whose Index Cond
// names both published_destinations and created_at. The other event reads are answer_events'
// per-ask probes and the reads of a receipt by its id. It returns the one destination scan, or nil if the plan holds none or more than
// one. Each failure names subject and prints the plan through t.Errorf, which is what a control
// reads (explaintest.RequireControlFails).
func readsTheSessionsWindow(t testing.TB, plan json.RawMessage, subject string) *explaintest.BitmapHeapScan {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "events" || node.Type == "Bitmap Heap Scan" {
			continue
		}
		if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == askPayloadIndex || readsAReceipt(node) {
			continue
		}
		t.Errorf("%s reads events by %s, want a Bitmap Heap Scan through %s, an indexed read by ask or a receipt's read by its id:\n%s",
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
	if len(reads) != 1 {
		t.Errorf("%s reads events through %s %d times, want once:\n%s", subject, destinationsIndex, len(reads), plan)
		return nil
	}
	return &reads[0]
}

// failedReceiptScans counts plan's reads of the session's failed attempts (failed_receipt_ids, the
// alias failed), and fails t for each that reads them under no index condition, its own or its
// bitmap's, on both the session and the window's start.
func failedReceiptScans(t testing.TB, plan json.RawMessage, subject string) int {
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
