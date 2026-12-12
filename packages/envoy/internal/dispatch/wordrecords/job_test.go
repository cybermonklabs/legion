package wordrecords

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func recordsModel(stand *modeltest.Model) Classifier {
	return Classifier{Model: agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: stand.URL, Token: func(context.Context) (string, error) { return "stand-in", nil }}, ID: "stand-in-records", Effort: "off"}}
}

func appendCaptured(t *testing.T, db *store.Store, e store.WordRecordsEvent) int64 {
	t.Helper()
	var id int64
	if err := db.Pool.QueryRow(t.Context(), `insert into events(seq,type,actor,payload,notify,created_at)
		values ((select coalesce(max(seq),0)+1 from events),$1,$2,$3,false,$4) returning id`, e.Type, e.Actor, e.Payload, e.CreatedAt).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func testJob(t *testing.T, stand *modeltest.Model) (*Job, *store.Store, *clocktest.Fake) {
	t.Helper()
	db := storetest.Open(t)
	now := clocktest.New(time.Now().Add(time.Hour).Truncate(time.Microsecond))
	return New(Config{Store: db, Horizon: events.NewHorizon(db.Pool), Classifier: recordsModel(stand), From: time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC), Clock: now}), db, now
}

type questionState struct {
	ID, EventID                                   int64
	Person, State, Error, Answers, Model, Verdict string
	Words                                         []string
	Attempts                                      int
	Next                                          time.Time
}

func onlyQuestion(t *testing.T, db *store.Store) questionState {
	t.Helper()
	var q questionState
	if err := db.Pool.QueryRow(t.Context(), `select id,event_id,coalesce(person,''),state,coalesce(last_error,''),coalesce(answers,''),coalesce(model,''),coalesce(verdict,''),words,attempts,next_attempt_at from word_questions`).Scan(&q.ID, &q.EventID, &q.Person, &q.State, &q.Error, &q.Answers, &q.Model, &q.Verdict, &q.Words, &q.Attempts, &q.Next); err != nil {
		t.Fatal(err)
	}
	return q
}
func pass(t *testing.T, j *Job) {
	t.Helper()
	if err := j.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordsJobLogsEachFailedClassificationOnce(t *testing.T) {
	// Not parallel: captures the process's default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Status: 400, Text: "permanent fixture refusal"}})
	job, db, now := testJob(t, stand)
	event := appendCaptured(t, db, capturedEvent(t, "comment.created"))
	for attempt := 1; attempt <= 10; attempt++ {
		pass(t, job)
		q := onlyQuestion(t, db)
		retry := DefaultBackoff
		for range attempt - 1 {
			retry = min(2*retry, DefaultMaxBackoff)
		}
		if q.EventID != event || q.State != "failed" || q.Attempts != attempt || q.Verdict != "" || q.Error == "" || !q.Next.Equal(now.Now().Add(retry)) {
			t.Fatalf("attempt %d: %+v, wait %s", attempt, q, retry)
		}
		var matching []slog.Record
		for _, r := range logs.Records() {
			if r.Message == "dispatch: the records job could not classify a text; it reads it again later" {
				matching = append(matching, r)
			}
		}
		if len(matching) != attempt {
			t.Fatalf("attempt %d produced %d failure lines", attempt, len(matching))
		}
		attrs := map[string]slog.Value{}
		matching[attempt-1].Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value; return true })
		if len(attrs) != 4 || attrs["record"].Int64() != q.ID || attrs["attempt"].Int64() != int64(attempt) || attrs["retry_in"].Duration() != retry || !strings.Contains(attrs["error"].String(), "permanent fixture refusal") {
			t.Errorf("failure fields = %v", attrs)
		}
		before := len(stand.Requests())
		pass(t, job)
		if len(stand.Requests()) != before {
			t.Fatal("a not-due failure called the model")
		}
		now.Advance(retry)
	}
}

func TestRecordsCancellationLeavesTheHeldTextDue(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	stand := modeltest.New(t, modeltest.Rule{Match: func(modeltest.Request) bool { entered <- struct{}{}; <-release; return true }, Reply: modeltest.Reply{Text: `{"verdict":"none","words":[]}`}})
	job, db, now := testJob(t, stand)
	appendCaptured(t, db, capturedEvent(t, "comment.created"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- job.Pass(ctx) }()
	testwait.Receive(t, "the classifier held at the provider", entered)
	before := onlyQuestion(t, db)
	cancel()
	if err := testwait.Receive(t, "the cancelled pass", ended); !errors.Is(err, context.Canceled) {
		t.Errorf("pass = %v", err)
	}
	after := onlyQuestion(t, db)
	if after.State != before.State || after.Attempts != before.Attempts || after.Error != before.Error || !after.Next.Equal(before.Next) {
		t.Fatalf("cancel changed the record: before %+v after %+v", before, after)
	}
	due, err := db.DueWordQuestions(t.Context(), 100, now.Now())
	if err != nil || len(due) != 1 {
		t.Fatalf("cancelled record not due: %+v %v", due, err)
	}
	fresh := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"asks_word_meaning","words":["settlement"]}`}})
	restarted := New(Config{Store: db, Horizon: job.cfg.Horizon, Classifier: recordsModel(fresh), From: job.cfg.From, Clock: now})
	pass(t, restarted)
	if q := onlyQuestion(t, db); q.State != "done" || q.Attempts != 1 || q.Model != "stand-in-records" {
		t.Errorf("restart: %+v", q)
	}
}

func TestTheRecordsJobPersistsEachKindOfModelFailure(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		reply modeltest.Reply
	}{
		{"error status", modeltest.Reply{Status: 400, Text: "fixture refusal"}},
		{"unparsable", modeltest.Reply{Text: `{"verdict":"not-a-verdict","words":[]}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Once: true, Reply: c.reply}, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"none","words":["discard"]}`}})
			job, db, now := testJob(t, stand)
			appendCaptured(t, db, capturedEvent(t, "comment.created"))
			pass(t, job)
			failed := onlyQuestion(t, db)
			if failed.State != "failed" || failed.Attempts != 1 || failed.Error == "" || failed.Verdict != "" {
				t.Fatalf("failure: %+v", failed)
			}
			now.Advance(DefaultBackoff)
			pass(t, job)
			q := onlyQuestion(t, db)
			if q.State != "done" || q.Attempts != 2 || q.Error != "" || q.Verdict != None || len(q.Words) != 0 {
				t.Errorf("recovered: %+v", q)
			}
			calls := len(stand.Requests())
			pass(t, job)
			if len(stand.Requests()) != calls || onlyQuestion(t, db).Attempts != 2 {
				t.Error("done record was classified again")
			}
		})
	}
}

func TestRecordsTimeoutIsAFailedAttemptNotShutdown(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	stand := modeltest.New(t, modeltest.Rule{Match: func(modeltest.Request) bool { entered <- struct{}{}; <-release; return true }, Reply: modeltest.Reply{Text: `{"verdict":"none","words":[]}`}})
	job, db, now := testJob(t, stand)
	appendCaptured(t, db, capturedEvent(t, "comment.created"))
	ended := make(chan error, 1)
	go func() { ended <- job.Pass(t.Context()) }()
	testwait.Receive(t, "the model call before its deadline", entered)
	now.Advance(DefaultCallTime)
	if err := testwait.Receive(t, "the model's expired call", ended); err != nil {
		t.Fatal(err)
	}
	if q := onlyQuestion(t, db); q.State != "failed" || q.Attempts != 1 || q.Error == "" {
		t.Errorf("timed-out row = %+v", q)
	}
}

func TestMalformedEventFailuresAreRereadAndRecover(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"asks_word_meaning","words":["settlement"]}`}})
	job, db, now := testJob(t, stand)
	e := capturedEvent(t, "comment.created")
	e.Payload = json.RawMessage(`{"body":17}`)
	id := appendCaptured(t, db, e)
	if _, err := db.WordRecordsIntake(t.Context(), job.cfg.From, id, 500, PersonTexts); err != nil {
		t.Fatal(err)
	}
	initial := onlyQuestion(t, db)
	if initial.State != "failed" || initial.Error == "" || initial.Attempts != 0 || initial.Person != "fixture@example.test" {
		t.Fatalf("malformed intake = %+v", initial)
	}
	pass(t, job)
	failed := onlyQuestion(t, db)
	if failed.Attempts != 1 || failed.State != "failed" || len(stand.Requests()) != 0 {
		t.Fatalf("decode retry = %+v", failed)
	}
	// A corrected stored packet stands for a later parser that can read this shape. The job
	// must read the event again, not retain the first decode failure as its input.
	if _, err := db.Pool.Exec(t.Context(), `update events set payload=$2 where id=$1`, id, capturedEvent(t, "comment.created").Payload); err != nil {
		t.Fatal(err)
	}
	now.Advance(DefaultBackoff)
	pass(t, job)
	if q := onlyQuestion(t, db); q.ID != initial.ID || q.EventID != id || q.State != "done" || q.Attempts != 2 || q.Error != "" {
		t.Errorf("corrected event = %+v", q)
	}
}

func TestMalformedEventThatReadsAsNoPersonsTextLeavesNoRecord(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, fixture string
		changes       map[string]any
	}{
		{"agent text", "comment.created", map[string]any{"body": "An agent's text.", "person_typed": false}},
		{"empty text", "comment.created", map[string]any{"body": " \n\t"}},
		{"approval answer", "ask.answered", map[string]any{"kind": "approval"}},
		{"command", "message.created", map[string]any{"body": "!dispatch comment --issue WORD-1 --body 'What is a shard?'"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"none","words":[]}`}})
			job, db, now := testJob(t, stand)
			valid := eventWith(t, capturedEvent(t, c.fixture), nil, c.changes)
			if c.name == "agent text" {
				valid.Actor = json.RawMessage(`{"kind":"session","id":"agent"}`)
			}
			broken := valid
			broken.Payload = json.RawMessage(`{"body":17}`)
			id := appendCaptured(t, db, broken)
			pass(t, job)
			if failed := onlyQuestion(t, db); failed.State != "failed" || failed.Attempts != 1 {
				t.Fatalf("decode failure = %+v", failed)
			}
			if _, err := db.Pool.Exec(t.Context(), `update events set payload = $2 where id = $1`, id, valid.Payload); err != nil {
				t.Fatal(err)
			}
			now.Advance(DefaultBackoff)
			pass(t, job)
			var count int
			if err := db.Pool.QueryRow(t.Context(), `select count(*) from word_questions`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 || len(stand.Requests()) != 0 {
				t.Fatalf("non-person text retained %d records and made %d calls", count, len(stand.Requests()))
			}
			counts, err := db.CountWritingCheck(t.Context(), valid.CreatedAt, valid.CreatedAt, 50, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range counts.Items {
				if row.Texts != 0 || row.TextsUnread != 0 || row.WordQuestions != 0 {
					t.Errorf("non-person text still counted: %+v", row)
				}
			}
			pass(t, job)
			if err := db.Pool.QueryRow(t.Context(), `select count(*) from word_questions`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("settled non-text returned: %d, %v", count, err)
			}
		})
	}
}

// Observations still execute against PostgreSQL. The channel only reports that they began.
type observedHorizonDB struct {
	*store.Pool
	observed chan struct{}
}

func (db observedHorizonDB) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	select {
	case db.observed <- struct{}{}:
	default:
	}
	return db.Pool.SendBatch(ctx, b)
}

func TestRecordsAwaitTheFirstSafeHorizonAndKeepAnUncommittedLowerID(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"none","words":[]}`}})
	job, db, _ := testJob(t, stand)
	ctx := t.Context()
	e := capturedEvent(t, "comment.created")
	lower, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lower.Rollback(ctx)
	if _, err := lower.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	var low int64
	if err := lower.QueryRow(ctx, `insert into events(seq,type,actor,payload,notify,created_at) values(1,$1,$2,$3,false,$4) returning id`, e.Type, e.Actor, e.Payload, e.CreatedAt).Scan(&low); err != nil {
		t.Fatal(err)
	}
	high := appendCaptured(t, db, e)
	observed := make(chan struct{}, 16)
	job.cfg.Horizon = events.NewHorizon(observedHorizonDB{Pool: db.Pool, observed: observed})
	ended := make(chan error, 1)
	go func() { ended <- job.Pass(ctx) }()
	for range 3 {
		testwait.Receive(t, "the zero-safe pass awaiting a proven horizon", observed)
	}
	var cursor *int64
	var count int
	if err := db.Pool.QueryRow(ctx, `select event_id,(select count(*) from word_questions) from word_records_cursor`).Scan(&cursor, &count); err != nil {
		t.Fatal(err)
	}
	if cursor != nil || count != 0 {
		t.Fatalf("advanced over lower event %d behind committed %d: cursor %v rows %d", low, high, cursor, count)
	}
	if err := lower.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass after the lower commit", ended); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select count(*) from word_questions where event_id=any($1)`, []int64{low, high}).Scan(&count); err != nil || count != 2 {
		t.Fatalf("lower/higher records = %d %v", count, err)
	}
}

func TestRecordsRunNoPassWhileAnotherProcessHoldsTheirLease(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"none","words":[]}`}})
	job, db, now := testJob(t, stand)
	appendCaptured(t, db, capturedEvent(t, "comment.created"))
	leases := storetest.Leases(t, db.Pool)
	held, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	first := make(chan bool, 1)
	go func() {
		first <- duty.Exclusive(t.Context(), nil, leases, Lease, now.Now(), DefaultInterval, func(context.Context) { close(held); <-release })
	}()
	testwait.Receive(t, "another session holding the records lease", held)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { job.Run(ctx, storetest.Leases(t, db.Pool)); close(ended) }()
	testcleanup.Add(t, func() { cancel(); testwait.Receive(t, "the records loop stopping", ended) })
	now.AwaitArmedAt(t, "the next records pass while its lease is held", now.Now().Add(DefaultInterval))
	var count int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from word_questions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 || len(stand.Requests()) != 0 {
		t.Fatalf("lease-held pass wrote %d records or called a model", count)
	}
	close(release)
	if !testwait.Receive(t, "the first lease holder finishing", first) {
		t.Fatal("first holder did not run")
	}
	now.Advance(DefaultInterval)
	now.AwaitArmedAt(t, "the next records pass after its lease was released", now.Now().Add(DefaultInterval))
	if q := onlyQuestion(t, db); q.State != "done" {
		t.Errorf("next leased pass = %+v", q)
	}
}

func TestAnIssuelessMessageReadsTheAgentsAnswerInThatPersonsConversation(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	const session = "shared-records-session"
	message := func(author, body string, inReplyTo *string, target *string, at time.Duration) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(t.Context(), `
			insert into messages (issue_key, author, body, target, in_reply_to, created_at)
			values (null, $1::jsonb, $2, $3, $4::uuid, $5) returning id::text`,
			author, body, target, inReplyTo, base.Add(at)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	target := "session:" + session
	agent := `{"kind":"session","id":"` + session + `"}`
	bobRoot := message(`{"kind":"user","id":"bob@example.test"}`, "Can you explain the cache?", nil, &target, time.Minute)
	bobAnswer := message(agent, "BOB_ANSWER: The cache holds recent rows.", &bobRoot, &target, 2*time.Minute)
	bobSecondRoot := message(`{"kind":"user","id":"bob@example.test"}`, "Can you explain the queue?", nil, &target, 3*time.Minute)
	bobSecondAnswer := message(agent, "BOB_SECOND_ANSWER: The queue holds pending work.", &bobSecondRoot, &target, 3*time.Minute+30*time.Second)
	aliceRoot := message(`{"kind":"user","id":"alice@example.test"}`, "Can you explain the shard?", nil, &target, 4*time.Minute)
	aliceAnswer := message(agent, "ALICE_ANSWER: The shard map lists locations.", &aliceRoot, &target, 4*time.Minute+30*time.Second)
	read := func(person, id string, inReplyTo *string) (string, string) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"id": id, "body": "What is that word?", "target": target, "issue_key": nil, "in_reply_to": inReplyTo,
		})
		if err != nil {
			t.Fatal(err)
		}
		event := appendCaptured(t, db, store.WordRecordsEvent{
			Type: "message.created", Actor: json.RawMessage(`{"kind":"user","id":" ` + strings.ToUpper(person) + ` "}`),
			Payload: payload, CreatedAt: base.Add(5 * time.Minute),
		})
		input, answers, err := reader{pool: db.Pool}.input(t.Context(), store.WordQuestion{EventID: event})
		if err != nil {
			t.Fatal(err)
		}
		return input, answers
	}
	bobLater := message(`{"kind":"user","id":"bob@example.test"}`, "What is that word?", nil, &target, 5*time.Minute)
	input, answers := read("bob@example.test", bobLater, nil)
	if answers != "message:"+bobSecondAnswer || !strings.Contains(input, "BOB_SECOND_ANSWER") || strings.Contains(input, "ALICE_ANSWER") {
		t.Fatalf("bob's fallback = %q, %q; want his own latest answer %s, not alice's newer %s", answers, input, bobSecondAnswer, aliceAnswer)
	}
	carolLater := message(`{"kind":"user","id":"carol@example.test"}`, "What is that word?", nil, &target, 5*time.Minute)
	if input, answers := read("carol@example.test", carolLater, nil); answers != "" || strings.Contains(input, "_ANSWER") {
		t.Fatalf("a person with no conversation got another person's answer: %q, %q", answers, input)
	}
	bobReply := message(`{"kind":"user","id":"bob@example.test"}`, "What is that word?", &bobAnswer, &target, 5*time.Minute)
	if _, answers := read("bob@example.test", bobReply, &bobAnswer); answers != "message:"+bobAnswer {
		t.Fatalf("the explicit reply chain answered %q, want %s rather than the fallback %s", answers, bobAnswer, bobSecondAnswer)
	}
	carolRoot := message(`{"kind":"user","id":"carol@example.test"}`, "What is a lease?", nil, &target, 4*time.Minute+31*time.Second)
	for n := range 50 {
		message(agent, "CAROL_ANSWER: The lease holds one unit of work.", &carolRoot, &target, 4*time.Minute+32*time.Second+time.Duration(n)*time.Microsecond)
	}
	if input, answers := read("bob@example.test", bobLater, nil); answers != "" || strings.Contains(input, "_ANSWER") {
		t.Fatalf("the bounded fallback reached an older candidate: %q, %q", answers, input)
	}
}

func TestConversationFallbackReadsTheSessionsMessagesByIndex(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), "explain (costs off) "+lastInConversationStatement, "shared-session", time.Now(), mostReplySteps)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.String(), "messages_direct_session_author") {
		t.Fatalf("the conversation candidates do not read the session's messages by its index:\n%s", plan.String())
	}
}

func TestRecordsIntakeCountsCapturedWriterTextsOnce(t *testing.T) {
	t.Parallel()
	for _, path := range writerPaths {
		t.Run(path.name, func(t *testing.T) {
			db := storetest.Open(t)
			var safe int64
			for _, item := range capturedWriterPath(t, path.name).Events {
				safe = appendCaptured(t, db, decodeCapturedEvent(t, item.Event))
			}
			for range 2 {
				if _, err := db.WordRecordsIntake(t.Context(), time.Time{}, safe, 500, PersonTexts); err != nil {
					t.Fatal(err)
				}
			}
			var count int
			if err := db.Pool.QueryRow(t.Context(), `select count(*) from word_questions`).Scan(&count); err != nil || count != path.distinct {
				t.Fatalf("records = %d, want %d (%v)", count, path.distinct, err)
			}
		})
	}
}
