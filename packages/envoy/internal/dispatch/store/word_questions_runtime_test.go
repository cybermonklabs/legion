package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func insertLogEvent(t *testing.T, database *Store, eventType string, actor, payload map[string]any, at time.Time) int64 {
	t.Helper()
	a, err := json.Marshal(actor)
	if err != nil {
		t.Fatal(err)
	}
	p, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (seq,type,actor,payload,notify,created_at)
		values ((select coalesce(max(seq),0)+1 from events),$1,$2,$3,false,$4) returning id`, eventType, a, p, at).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func usersTexts(event WordRecordsEvent) []WordRecordsText {
	var actor struct{ Kind, ID string }
	if json.Unmarshal(event.Actor, &actor) != nil || actor.Kind != "user" {
		return nil
	}
	return []WordRecordsText{{Key: "event:" + strconv.FormatInt(event.ID, 10), Person: actor.ID, Kind: "comment"}}
}

func TestTheRecordsIntakeStartsAtItsFromTime(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	from := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	person := map[string]any{"kind": "user", "id": "alice"}
	early := insertLogEvent(t, db, "comment.created", person, map[string]any{"body": "too early"}, from.Add(-time.Second))
	first := insertLogEvent(t, db, "comment.created", person, map[string]any{"body": "first"}, from)
	lateIDOldTime := insertLogEvent(t, db, "comment.created", person, map[string]any{"body": "old timestamp"}, from.Add(-time.Hour))
	last := insertLogEvent(t, db, "ask.answered", person, map[string]any{"answer": map[string]any{"text": "yes"}}, from.AddDate(0, 0, 1))
	full, err := db.WordRecordsIntake(ctx, from, last, 2, usersTexts)
	if err != nil || !full {
		t.Fatalf("first page: %t %v", full, err)
	}
	if cursor := wordRecordsCursor(t, db); cursor == nil || *cursor != lateIDOldTime {
		t.Fatalf("full page cursor = %v, want %d", cursor, lateIDOldTime)
	}
	for full {
		full, err = db.WordRecordsIntake(ctx, from, last, 2, usersTexts)
		if err != nil {
			t.Fatal(err)
		}
	}
	got := records(t, db)
	if len(got) != 2 || got[0].EventID != first || got[1].EventID != last {
		t.Fatalf("records = %+v; early %d and old timestamp %d must be absent", got, early, lateIDOldTime)
	}
	for _, row := range got {
		if row.State != WordQuestionPending || row.Attempts != 0 || row.Person != "alice" {
			t.Errorf("pending row = %+v", row)
		}
	}
	// A changed FROM and a stale safe value cannot rewind a committed cursor.
	if _, err := db.WordRecordsIntake(ctx, from.AddDate(0, 0, -1), first, 2, usersTexts); err != nil {
		t.Fatal(err)
	}
	if cursor := wordRecordsCursor(t, db); cursor == nil || *cursor != last {
		t.Fatalf("stale safe rewound cursor: %v", cursor)
	}
	if len(records(t, db)) != 2 {
		t.Fatal("a repeated pass duplicated records")
	}
}

func TestTheRecordsIntakeCommitsItsCursorWithItsRows(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	at := time.Now()
	id := insertLogEvent(t, db, "comment.created", map[string]any{"kind": "user", "id": "reject"}, map[string]any{"body": "text"}, at)
	if _, err := db.Pool.Exec(ctx, `alter table word_questions add constraint reject_fixture check (person <> 'reject')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WordRecordsIntake(ctx, at.Add(-time.Hour), id, 500, usersTexts); err == nil {
		t.Fatal("intake accepted a rejected record")
	}
	if wordRecordsCursor(t, db) != nil || len(records(t, db)) != 0 {
		t.Fatal("failed intake committed its cursor or a partial page")
	}
	if _, err := db.Pool.Exec(ctx, `alter table word_questions drop constraint reject_fixture`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WordRecordsIntake(ctx, at.Add(-time.Hour), id, 500, usersTexts); err != nil {
		t.Fatal(err)
	}
	if len(records(t, db)) != 1 {
		t.Fatal("retry lost the rolled-back page")
	}
}

func TestCompetingRecordsIntakesKeepOneMonotoneCursor(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	at := time.Now()
	var last int64
	for range 3 {
		last = insertLogEvent(t, db, "comment.created", map[string]any{"kind": "user", "id": "alice"}, map[string]any{"body": "text"}, at)
	}
	// Each intake has one backend, so the wait identifies these calls rather than another waiter.
	firstStore := storeWithPool(t, db.Pool.Config().ConnString(), poolOf(1))
	secondStore := storeWithPool(t, db.Pool.Config().ConnString(), poolOf(1))
	var firstPID, secondPID int32
	if err := firstStore.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&firstPID); err != nil {
		t.Fatalf("read the first intake's backend: %v", err)
	}
	if err := secondStore.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&secondPID); err != nil {
		t.Fatalf("read the second intake's backend: %v", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	intakeCtx, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	// Release and join both intakes before any test store closes its pool, even after a failure.
	defer func() {
		cancel()
		select {
		case <-release:
		default:
			close(release)
		}
		running.Wait()
	}()
	first := make(chan error, 1)
	running.Go(func() {
		_, err := firstStore.WordRecordsIntake(intakeCtx, at.Add(-time.Hour), last, 500, func(e WordRecordsEvent) []WordRecordsText {
			select {
			case <-entered:
			default:
				close(entered)
				<-release
			}
			return usersTexts(e)
		})
		first <- err
	})
	testwait.Receive(t, "the first intake holding the cursor", entered)
	second := make(chan error, 1)
	running.Go(func() {
		_, err := secondStore.WordRecordsIntake(intakeCtx, at.Add(-time.Hour), last-1, 500, usersTexts)
		second <- err
	})
	testwait.Until(t, "the second intake waiting for the singleton", func() (bool, bool) {
		select {
		case err := <-second:
			t.Fatalf("the second intake returned before waiting for the singleton: %v", err)
		default:
		}
		var waiting bool
		// A row-lock wait can target a transaction ID, whose pg_locks database is null.
		err := db.Pool.QueryRow(ctx, `select $1::integer = any(pg_blocking_pids($2))`, firstPID, secondPID).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	close(release)
	if err := testwait.Receive(t, "first intake commit", first); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "second intake commit", second); err != nil {
		t.Fatal(err)
	}
	if rows := records(t, db); len(rows) != 3 {
		t.Fatalf("records = %+v, want three once each", rows)
	}
	if cursor := wordRecordsCursor(t, db); cursor == nil || *cursor != last {
		t.Fatalf("cursor = %v, want %d", cursor, last)
	}
}

func TestAFullRecordsPageStopsAtItsLastEvent(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `insert into events(seq,type,actor,payload,notify,created_at)
		select g,'comment.created','{"kind":"user","id":"alice"}','{"body":"text"}',false,'2026-10-16'::timestamptz from generate_series(1,501) g`); err != nil {
		t.Fatal(err)
	}
	var safe, boundary int64
	if err := db.Pool.QueryRow(ctx, `select max(id),min(id)+499 from events`).Scan(&safe, &boundary); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	if full, err := db.WordRecordsIntake(ctx, from, safe, 500, usersTexts); err != nil || !full {
		t.Fatalf("page: %t %v", full, err)
	}
	if cursor := wordRecordsCursor(t, db); cursor == nil || *cursor != boundary {
		t.Fatalf("cursor = %v, want %d", cursor, boundary)
	}
	if len(records(t, db)) != 500 {
		t.Fatal("first page did not contain 500 records")
	}
	if full, err := db.WordRecordsIntake(ctx, from, safe, 500, usersTexts); err != nil || full {
		t.Fatalf("last page: %t %v", full, err)
	}
	if len(records(t, db)) != 501 {
		t.Fatal("last record lost")
	}
}

func TestTheRecordsVerdictsWordsAndCounts(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	day := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	person := map[string]any{"kind": "user", "id": "alice"}
	question := insertLogEvent(t, db, "comment.created", person, map[string]any{"body": "What is a Store?"}, day)
	plain := insertLogEvent(t, db, "comment.created", person, map[string]any{"body": "Thanks."}, day.Add(time.Minute))
	later := insertLogEvent(t, db, "comment.created", person, map[string]any{"body": "What is a store now?"}, day.Add(48*time.Hour))
	if _, err := db.WordRecordsIntake(ctx, day, later, 500, usersTexts); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	due, err := db.DueWordQuestions(ctx, 100, now)
	if err != nil || len(due) != 3 {
		t.Fatalf("due = %+v %v", due, err)
	}
	ids := map[int64]int64{}
	for _, q := range due {
		ids[q.EventID] = q.ID
	}
	if err := db.RecordWordFailure(ctx, ids[question], "ask:fixture", "model down", 30*time.Second, now); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{now, now.Add(30*time.Second - time.Microsecond)} {
		got, err := db.DueWordQuestions(ctx, 100, at)
		if err != nil || len(got) != 2 {
			t.Fatalf("not-due failure = %+v %v", got, err)
		}
	}
	got, err := db.DueWordQuestions(ctx, 100, now.Add(30*time.Second))
	if err != nil || len(got) != 3 {
		t.Fatalf("retry boundary = %+v %v", got, err)
	}
	for id, v := range map[int64]WordVerdict{
		question: {Verdict: "asks_word_meaning", Words: []string{"Store"}, Model: "served-model", Answers: "ask:fixture"},
		plain:    {Verdict: "none", Words: []string{"must be cleared"}, Model: "served-model"},
		later:    {Verdict: "asks_word_meaning", Words: []string{"store", "lane"}, Model: "served-model"},
	} {
		if err := db.RecordWordVerdict(ctx, ids[id], v); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RecordWordVerdict(ctx, ids[question], WordVerdict{Verdict: "none"}); err == nil {
		t.Fatal("done verdict overwritten")
	}
	if err := db.RecordWordFailure(ctx, ids[question], "", "late failure", time.Hour, now); err != nil {
		t.Fatal(err)
	}
	var state, model, answers string
	var failure *string
	var attempts int
	if err := db.Pool.QueryRow(ctx, `select state,model,answers,last_error,attempts from word_questions where id=$1`, ids[question]).Scan(&state, &model, &answers, &failure, &attempts); err != nil {
		t.Fatal(err)
	}
	if state != "done" || model != "served-model" || answers != "ask:fixture" || failure != nil || attempts != 2 {
		t.Fatalf("recovery = %s %s %s %v %d", state, model, answers, failure, attempts)
	}
	for _, use := range []DefineUse{
		{DefinitionID: "alice-definition", Person: "alice", Project: "WCK", Words: []string{"cursor"}, At: day.Add(time.Hour)},
		{DefinitionID: "bob-definition", Person: "bob", Words: []string{"STORE"}, At: day.Add(72 * time.Hour)},
	} {
		if err := db.RecordDefineUse(ctx, db.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := db.InsertWritingCheckEvent(ctx, WritingCheckEvent{Route: "/api/v1/asks/{id}/rewrites", Method: "POST", ActorKind: "user", ActorID: "alice", Outcome: WritingCheckRewriteRequested, Reader: "alice", Project: "WCK", At: day}); err != nil {
			t.Fatal(err)
		}
	}
	words, err := db.ReaderWords(ctx, "alice", time.Time{}, ReaderWordsVisibility{})
	if err != nil {
		t.Fatal(err)
	}
	if len(words) != 3 || words[0].Word != "lane" || words[1].Word != "store" || words[1].Times != 2 || words[2].Word != "cursor" {
		t.Errorf("alice's mixed event/Define words = %+v", words)
	}
	bob, err := db.ReaderWords(ctx, "bob", time.Time{}, ReaderWordsVisibility{})
	if err != nil || len(bob) != 1 || bob[0].Times != 1 {
		t.Errorf("bob's isolated words = %+v %v", bob, err)
	}
	before, err := db.ReaderWords(ctx, "alice", day.Add(30*time.Minute), ReaderWordsVisibility{})
	if err != nil || len(before) != 1 || before[0].Word != "Store" {
		t.Errorf("time-position words = %+v %v", before, err)
	}
	counts, err := db.CountWritingCheck(ctx, day, day.Add(48*time.Hour), 50, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []WritingCheckRow{
		{Day: "2026-10-20", Person: "alice", Texts: 2, WordQuestions: 1},
		{Day: "2026-10-20", Project: "WCK", Person: "alice", DefineUses: 1, RewriteUses: 2},
		{Day: "2026-10-22", Person: "alice", Texts: 1, WordQuestions: 1},
	}
	if !slices.Equal(counts.Items, want) || counts.Total != 3 || len(counts.Days) != 3 || counts.Days[0].Total != 2 {
		t.Errorf("counts = %+v, want rows %+v", counts, want)
	}
	for _, offset := range []int{1, 3, 9} {
		page, err := db.CountWritingCheck(ctx, day, day.Add(48*time.Hour), 1, offset, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.Total != 3 || len(page.Days) != 3 || fmt.Sprint(page.Days) != fmt.Sprint(counts.Days) {
			t.Errorf("page %d = %+v", offset, page)
		}
		if offset == 1 && !slices.Equal(page.Items, want[1:2]) || offset >= 3 && len(page.Items) != 0 {
			t.Errorf("page %d items = %+v", offset, page.Items)
		}
	}
}

func TestAWordOneRecordNamesTwiceCountsOnce(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into word_questions(source,text_key,event_id,person,written_at,day,verdict,words,state)
		values ('event','event:1',1,'alice','2026-10-20','2026-10-20','asks_word_meaning','{lane,Lane,lane}','done')`); err != nil {
		t.Fatal(err)
	}
	words, err := db.ReaderWords(ctx, "alice", time.Time{}, ReaderWordsVisibility{})
	if err != nil || len(words) != 1 || words[0].Times != 1 {
		t.Fatalf("words = %+v %v", words, err)
	}
}

func TestDiscardingANonTextKeepsCompletedRecords(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `
		insert into word_questions (source, text_key, event_id, person, written_at, day, state, verdict, last_error)
		values ('event', 'failed', 1, 'alice', '2026-10-20', '2026-10-20', 'failed', null, 'decode failure'),
			('event', 'pending', 2, 'alice', '2026-10-20', '2026-10-20', 'pending', null, null),
			('event', 'done', 3, 'alice', '2026-10-20', '2026-10-20', 'done', 'none', null),
			('define', 'define:kept', null, 'alice', '2026-10-20', '2026-10-20', 'done', 'asks_word_meaning', null)`); err != nil {
		t.Fatal(err)
	}
	rows := records(t, db)
	for _, row := range rows {
		var id int64
		if err := db.Pool.QueryRow(ctx, `select id from word_questions where text_key = $1`, row.Key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if err := db.DiscardWordQuestion(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	remaining := records(t, db)
	if len(remaining) != 2 || remaining[0].Key != "done" || remaining[0].Verdict != "none" ||
		remaining[1].Key != "define:kept" || remaining[1].Verdict != "asks_word_meaning" {
		t.Fatalf("remaining records = %+v", remaining)
	}
}
