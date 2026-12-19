package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/wordrecords"
	"github.com/sjawhar/envoy/internal/testwait"
)

const aboutStore = `{"verdict":"asks_word_meaning","words":["store"]}`
const notAbout = `{"verdict":"none","words":[]}`

type recordsRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	srv      *server
	issue    string
	jobClock *clocktest.Fake
}

func newRecordsRig(t *testing.T) *recordsRig {
	t.Helper()
	handler, db, _, srv := newRegisteredTestServer(t, testServerOptions{clock: clocktest.New(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))})
	issue := createInteractionIssue(t, handler, "WRD", "Records issue", "Seed paragraph here.\n")
	return &recordsRig{t: t, handler: handler, database: db, srv: srv, issue: issue.Key, jobClock: clocktest.New(time.Now().Add(time.Hour).Truncate(time.Microsecond))}
}

func (r *recordsRig) job(stand *modeltest.Model, from time.Time) *wordrecords.Job {
	r.t.Helper()
	return wordrecords.New(wordrecords.Config{Store: r.database, Horizon: r.srv.horizon(), From: from, Clock: r.jobClock,
		Classifier: wordrecords.Classifier{Model: agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: stand.URL, Token: func(context.Context) (string, error) { return "stand-in", nil }}, ID: "stand-in-records", Effort: "off"}},
	})
}
func (r *recordsRig) agentAsk(question string) string {
	r.t.Helper()
	answer := agentRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/asks", map[string]any{"question": question, "actor": map[string]any{"kind": "session", "id": "records-writer"}}, "agent-token")
	if answer.Code != http.StatusCreated {
		r.t.Fatalf("agent ask: %d %s", answer.Code, answer.Body.String())
	}
	return decodeBody[model.Ask](r.t, answer).ID
}
func (r *recordsRig) comment(body, ask string) string {
	r.t.Helper()
	input := map[string]any{"body": body}
	if ask != "" {
		input["ask_id"] = ask
	}
	answer := dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", input, "alice")
	if answer.Code != http.StatusCreated {
		r.t.Fatalf("person comment: %d %s", answer.Code, answer.Body.String())
	}
	return decodeBody[model.Comment](r.t, answer).ID
}

type wordRecord struct {
	ID, EventID                                       int64
	Person, State, Verdict, Answer, Day, Error, Model string
	Words                                             []string
	Attempts                                          int
	Next                                              time.Time
}

func (r *recordsRig) records() []wordRecord {
	r.t.Helper()
	rows, err := r.database.Pool.Query(r.t.Context(), `select id,event_id,coalesce(person,''),state,coalesce(verdict,''),coalesce(answers,''),day::text,coalesce(last_error,''),coalesce(model,''),words,attempts,next_attempt_at from word_questions where source='event' order by id`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var out []wordRecord
	for rows.Next() {
		var q wordRecord
		if err := rows.Scan(&q.ID, &q.EventID, &q.Person, &q.State, &q.Verdict, &q.Answer, &q.Day, &q.Error, &q.Model, &q.Words, &q.Attempts, &q.Next); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, q)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return out
}
func (r *recordsRig) words(login string) []string {
	r.t.Helper()
	answer := agentRequest(r.t, r.handler, http.MethodGet, "/api/v1/words?reader="+url.QueryEscape(login), nil, "agent-token")
	if answer.Code != http.StatusOK {
		r.t.Fatalf("reader words: %d %s", answer.Code, answer.Body.String())
	}
	return wordsOf(decodeBody[page[store.ReaderWord]](r.t, answer))
}
func (r *recordsRig) counts(first, last string) store.WritingCheckCounts {
	r.t.Helper()
	answer := dispatchRequest(r.t, r.handler, http.MethodGet, "/api/v1/writing-check/counts?first="+first+"&last="+last, nil, "alice")
	if answer.Code != http.StatusOK {
		r.t.Fatalf("counts: %d %s", answer.Code, answer.Body.String())
	}
	return decodeBody[store.WritingCheckCounts](r.t, answer)
}
func recordCountRow(counts store.WritingCheckCounts, day, project, person string) store.WritingCheckRow {
	for _, row := range counts.Items {
		if row.Day == day && row.Project == project && row.Person == person {
			return row
		}
	}
	return store.WritingCheckRow{}
}
func recordsPass(t *testing.T, job *wordrecords.Job) {
	t.Helper()
	if err := job.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The writes return while a real classifier request is still held by the model stand-in.
func TestWordRecordsRecordAQuestionAndNeverDelayAPersonsWrite(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	stand := modeltest.New(t,
		modeltest.Rule{Once: true, Contains: "<person_text kind=\"comment\">\nWhat is a store?", Match: func(modeltest.Request) bool { entered <- struct{}{}; <-release; return true }, Reply: modeltest.Reply{Text: aboutStore}},
		modeltest.Rule{Contains: "<person_text kind=\"comment\">\nWhat is a store?", Reply: modeltest.Reply{Text: aboutStore}},
		modeltest.Rule{Reply: modeltest.Reply{Text: notAbout}},
	)
	ask := r.agentAsk("Which store holds the cache?")
	r.comment("What is a store?", ask)
	r.comment("Approved, thanks.", "")
	if got := r.records(); len(got) != 0 {
		t.Fatalf("job off produced %+v", got)
	}
	job := r.job(stand, time.Now().Add(-time.Hour))
	ended := make(chan error, 1)
	go func() { ended <- job.Pass(t.Context()) }()
	testwait.Receive(t, "the records model's held request", entered)
	secondAsk := r.agentAsk("Which store holds the logs?")
	r.comment("What is a store?", secondAsk)
	r.comment("Approved, thanks.", "")
	select {
	case err := <-ended:
		t.Fatalf("model was not held: %v", err)
	default:
	}
	close(release)
	if err := testwait.Receive(t, "the first pass after both writes returned", ended); err != nil {
		t.Fatal(err)
	}
	recordsPass(t, job)
	rows := r.records()
	if len(rows) != 4 {
		t.Fatalf("records = %+v, want the two texts written with the job off and the two written while its model was held", rows)
	}
	questions := 0
	for _, q := range rows {
		if q.Person != "alice" || q.State != "done" || q.Attempts != 1 || q.Model != "stand-in-records" {
			t.Errorf("classified row = %+v", q)
		}
		if q.Verdict == wordrecords.WordMeaning {
			questions++
			if (q.Answer != "ask:"+ask && q.Answer != "ask:"+secondAsk) || !slices.Equal(q.Words, []string{"store"}) {
				t.Errorf("question = %+v", q)
			}
		} else if q.Verdict != wordrecords.None || len(q.Words) != 0 {
			t.Errorf("plain text = %+v", q)
		}
	}
	if questions != 2 || !slices.Equal(r.words("alice"), []string{"store"}) || len(r.words("bob")) != 0 {
		t.Fatalf("questions=%d, alice=%v bob=%v", questions, r.words("alice"), r.words("bob"))
	}
}

func TestWordRecordsRetryAFailedTextUntilTheModelAnswers(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	stand := modeltest.New(t, modeltest.Rule{Once: true, Reply: modeltest.Reply{Status: 400, Text: "fixture refusal"}}, modeltest.Rule{Reply: modeltest.Reply{Text: aboutStore}})
	ask := r.agentAsk("Which store holds the cache?")
	r.comment("What is a store?", ask)
	job := r.job(stand, time.Now().Add(-time.Hour))
	recordsPass(t, job)
	rows := r.records()
	if len(rows) != 1 {
		t.Fatalf("records = %+v", rows)
	}
	q := rows[0]
	if q.State != "failed" || q.Attempts != 1 || q.Verdict != "" || q.Error == "" || q.Answer != "ask:"+ask || !q.Next.Equal(r.jobClock.Now().Add(wordrecords.DefaultBackoff)) {
		t.Fatalf("failed = %+v", q)
	}
	if len(r.words("alice")) != 0 {
		t.Fatal("failed text appeared in words")
	}
	counted := recordCountRow(r.counts(q.Day, q.Day), q.Day, "WRD", "alice")
	if counted.Texts != 1 || counted.TextsUnread != 1 || counted.WordQuestions != 0 {
		t.Errorf("failed counts = %+v", counted)
	}
	recordsPass(t, job)
	if r.records()[0].Attempts != 1 {
		t.Fatal("not-due row retried")
	}
	r.jobClock.Advance(wordrecords.DefaultBackoff)
	recordsPass(t, job)
	got := r.records()[0]
	if got.ID != q.ID || got.EventID != q.EventID || got.State != "done" || got.Attempts != 2 || got.Error != "" || !slices.Equal(got.Words, []string{"store"}) {
		t.Fatalf("recovered = %+v", got)
	}
	counted = recordCountRow(r.counts(q.Day, q.Day), q.Day, "WRD", "alice")
	if counted.Texts != 1 || counted.TextsUnread != 0 || counted.WordQuestions != 1 {
		t.Errorf("recovered counts = %+v", counted)
	}
}

// Scripted replies prove the HTTP/event/input/protocol/persistence boundaries, not semantics.
func TestWordRecordsReadAQuotedReplyByThePersonsOwnLines(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	const clause = "holds rows that a delete already removed"
	requests := make(chan modeltest.Request, 2)
	stand := modeltest.New(t, modeltest.Rule{Contains: "<person_text kind=\"comment\">\nWhat does that mean?\n</person_text>", Match: func(q modeltest.Request) bool { requests <- q; return true }, Reply: modeltest.Reply{Text: `{"verdict":"cannot_understand","words":["` + clause + `"]}`}},
		modeltest.Rule{Match: func(q modeltest.Request) bool { requests <- q; return true }, Reply: modeltest.Reply{Text: notAbout}})
	ask := r.agentAsk("The mirror " + clause + ". What is a store?")
	r.comment("> "+clause+"\nWhat does that mean?", ask)
	r.comment("> What is a store?\nDone.", ask)
	recordsPass(t, r.job(stand, time.Now().Add(-time.Hour)))
	for range 2 {
		q := testwait.Receive(t, "the composed quoted-reply request", requests)
		if strings.Contains(q.Text, "<person_text kind=\"comment\">\n>") {
			t.Errorf("quoted line remained in own text: %s", q.Text)
		}
	}
	rows := r.records()
	if len(rows) != 2 {
		t.Fatalf("records = %+v", rows)
	}
	if rows[0].Verdict != wordrecords.CannotUnderstand || !slices.Equal(rows[0].Words, []string{clause}) || rows[1].Verdict != wordrecords.None || len(rows[1].Words) != 0 || !slices.Equal(r.words("alice"), []string{clause}) {
		t.Fatalf("quote records = %+v, words = %v", rows, r.words("alice"))
	}
}

func (r *recordsRig) redateComment(id string, at time.Time) int64 {
	r.t.Helper()
	var event int64
	if _, err := r.database.Pool.Exec(r.t.Context(), `update comments set created_at=$2 where id=$1::uuid`, id, at); err != nil {
		r.t.Fatal(err)
	}
	if err := r.database.Pool.QueryRow(r.t.Context(), `update events set created_at=$2 where type='comment.created' and payload->>'id'=$1 returning id`, id, at).Scan(&event); err != nil {
		r.t.Fatal(err)
	}
	return event
}

func TestWordRecordsBackfillTheEventLogFromItsFirstDay(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	stand := modeltest.New(t, modeltest.Rule{Contains: "<person_text kind=\"comment\">\nWhat is a store?", Reply: modeltest.Reply{Text: aboutStore}}, modeltest.Rule{Reply: modeltest.Reply{Text: notAbout}})
	from := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	ask := r.agentAsk("Which store holds the cache?")
	early := r.redateComment(r.comment("What is a store?", ask), from.Add(-time.Second))
	first := r.redateComment(r.comment("What is a store?", ask), from)
	last := r.redateComment(r.comment("Thanks.", ask), from.AddDate(0, 0, 1))
	var cursor *int64
	if err := r.database.Pool.QueryRow(t.Context(), `select event_id from word_records_cursor`).Scan(&cursor); err != nil || cursor != nil {
		t.Fatalf("fresh cursor = %v %v", cursor, err)
	}
	job := r.job(stand, from)
	recordsPass(t, job)
	recordsPass(t, job)
	rows := r.records()
	if len(rows) != 2 || rows[0].EventID != first || rows[1].EventID != last {
		t.Fatalf("backfill = %+v (early event %d)", rows, early)
	}
	if rows[0].Day != "2026-10-16" || rows[1].Day != "2026-10-17" || rows[0].Answer != "ask:"+ask {
		t.Fatalf("backfill ownership/date/reference = %+v", rows)
	}
	counts := r.counts("2026-10-15", "2026-10-17")
	if len(counts.Days) != 3 || recordCountRow(counts, "2026-10-16", "WRD", "alice").WordQuestions != 1 || recordCountRow(counts, "2026-10-15", "WRD", "alice").Texts != 0 {
		t.Errorf("backfill counts = %+v", counts)
	}
}

func TestATypedSessionTextIsItsOwnersQuestion(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	token := mintPersonalToken(t, r.handler, "bob", "typed writer", []string{model.ScopePerson})
	writes := writingCheckRig{t: t, handler: r.handler, token: token}
	path := "/api/v1/issues/" + r.issue + "/comments"
	body := map[string]any{"body": "What is a store?", "actor": map[string]any{"kind": "session", "id": "typed-session"}}
	for _, owned := range []bool{true, false} {
		request := writes.tokenWrite("typed-session", http.MethodPost, path, body)
		if !owned {
			request = writes.sessionWrite("shared-session", http.MethodPost, path, body)
		}
		answer := writes.send(request, "Dispatch-Person-Typed", "1")
		if answer.Code != http.StatusCreated {
			t.Fatalf("typed write: %d %s", answer.Code, answer.Body.String())
		}
	}
	// An otherwise identical unmarked session write must not count as its owner's text.
	answer := writes.send(writes.tokenWrite("typed-session", http.MethodPost, path, body))
	if answer.Code != http.StatusCreated {
		t.Fatalf("untyped write: %d %s", answer.Code, answer.Body.String())
	}
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: aboutStore}})
	recordsPass(t, r.job(stand, time.Now().Add(-time.Hour)))
	rows := r.records()
	if len(rows) != 2 || rows[0].Person != "bob" || rows[1].Person != "" {
		t.Fatalf("typed ownership = %+v; neither text is the reader alice's", rows)
	}
	// Each row records that its person came from the client's typed mark, so the counts can tell
	// it from a text a person's own credential wrote.
	var typed []bool
	if err := r.database.Pool.QueryRow(t.Context(), `select array_agg(person_typed order by id) from word_questions`).Scan(&typed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(typed, []bool{true, true}) {
		t.Errorf("person_typed of the typed rows = %v, want true for each", typed)
	}
	if !slices.Equal(r.words("bob"), []string{"store"}) || len(r.words("alice")) != 0 {
		t.Fatalf("owner's words = %v; reader's = %v", r.words("bob"), r.words("alice"))
	}
	for _, q := range rows {
		if got := recordCountRow(r.counts(q.Day, q.Day), q.Day, "WRD", q.Person); got.WordQuestions != 1 || got.Texts != 1 {
			t.Errorf("typed counts = %+v", got)
		}
	}
}

func TestRecordAnswerMetricsExcludeRestorationsAndTypedSessions(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	ask := r.agentAsk("Which store holds the cache?")
	// A different person may have replied before alice's answer.
	response := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", map[string]any{"body": "Please explain the choices.", "ask_id": ask}, "bob")
	if response.Code != http.StatusCreated {
		t.Fatalf("earlier reply: %d %s", response.Code, response.Body.String())
	}
	response = dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Use disk.", "expected_edited_at": nil}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", response.Code, response.Body.String())
	}
	var at time.Time
	var raw []byte
	if err := r.database.Pool.QueryRow(t.Context(), `select created_at,payload from events where type='ask.answered' and payload->>'id'=$1`, ask).Scan(&at, &raw); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	payload["id"] = "00000000-0000-4000-8000-000000000001"
	payload["restored"] = true
	for _, restored := range []bool{true, false} {
		payload["restored"] = restored
		payload["person_typed"] = !restored
		p, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		a := `{"kind":"user","id":"alice"}`
		if !restored {
			a = `{"kind":"session","id":"typed-session","owner":"alice"}`
		}
		insertEventRow(t, r.database, r.issue, "ask.answered", a, string(p), at)
	}
	optionAsk := agentRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/asks", map[string]any{
		"question": "Which cache store?", "options": []map[string]string{{"label": "Disk"}, {"label": "Memory"}},
		"actor": map[string]any{"kind": "session", "id": "records-writer"},
	}, "agent-token")
	if optionAsk.Code != http.StatusCreated {
		t.Fatalf("option ask: %d %s", optionAsk.Code, optionAsk.Body.String())
	}
	optionID := decodeBody[model.Ask](t, optionAsk).ID
	response = dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/asks/"+optionID+"/answer", map[string]any{"selected": []string{"Disk"}, "expected_edited_at": nil}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("option answer: %d %s", response.Code, response.Body.String())
	}
	var selectedAt time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select created_at from events where type='ask.answered' and payload->>'id'=$1`, optionID).Scan(&selectedAt); err != nil {
		t.Fatal(err)
	}
	counts := r.counts(at.UTC().Format(time.DateOnly), selectedAt.UTC().Format(time.DateOnly))
	var answered, replied int
	for _, row := range counts.Items {
		if row.Project == "WRD" && row.Person == "alice" {
			answered += row.AsksAnswered
			replied += row.AsksRepliedBeforeAnswer
		}
	}
	if answered != 2 || replied != 1 {
		t.Errorf("answer metrics = answered %d, after reply %d: %+v", answered, replied, counts.Items)
	}
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: notAbout}})
	recordsPass(t, r.job(stand, time.Now().Add(-time.Hour)))
	var optionTexts int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from word_questions q join events e on e.id=q.event_id
		where e.type='ask.answered' and e.payload->>'id'=$1`, optionID).Scan(&optionTexts); err != nil {
		t.Fatal(err)
	}
	if optionTexts != 0 {
		t.Fatal("a selected-only answer inflated the person-text denominator")
	}
}

func TestRecordsKeepReplyWalksWholeBodiesAndDocumentOrigins(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	rootAnswer := agentRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", map[string]any{
		"body": "The shard map lists the cache locations.", "actor": map[string]any{"kind": "session", "id": "records-writer"},
	}, "agent-token")
	if rootAnswer.Code != http.StatusCreated {
		t.Fatalf("agent comment: %d %s", rootAnswer.Code, rootAnswer.Body.String())
	}
	root := decodeBody[model.Comment](t, rootAnswer).ID
	middle := createThreadComment(t, r.handler, r.issue, map[string]any{"body": "Please keep this context.", "reply_to": root}, "alice").ID
	final := createThreadComment(t, r.handler, r.issue, map[string]any{"body": "What is a shard map?", "reply_to": middle}, "alice").ID
	fullBody := "What is a store? " + strings.Repeat("x", 1000) + " FULL_BODY_MARKER"
	truncated := createThreadComment(t, r.handler, r.issue, map[string]any{"body": fullBody, "reply_to": root}, "alice").ID
	if _, err := r.database.Pool.Exec(t.Context(), `update events set payload=jsonb_set(jsonb_set(payload,'{body}','"What is a store?"'),'{body_truncated}','true')
		where type='comment.created' and payload->>'id'=$1`, truncated); err != nil {
		t.Fatal(err)
	}
	personDoc := createProjectDocument(t, r.handler, "WRD", "person-record.md", "# Person record\n\nPERSON_DOCUMENT_MARKER.\n")
	agentDoc := createProjectDocument(t, r.handler, "WRD", "agent-record.md", "# Agent record\n\nAGENT_DOCUMENT_MARKER.\n")
	awaitSettledDocuments(t, r.database)
	// Version authors are the input this reader uses, independently of the review's actor.
	if _, err := r.database.Pool.Exec(t.Context(), `update artifact_versions set authors='[{"kind":"session","id":"records-writer"}]' where artifact_id=$1::uuid`, agentDoc.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{personDoc.ID, agentDoc.ID} {
		answer := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]any{
			"state": "changes_requested", "reason": "What does the selected paragraph mean?",
		}, "alice")
		if answer.Code != http.StatusCreated {
			t.Fatalf("document review: %d %s", answer.Code, answer.Body.String())
		}
	}
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: notAbout}})
	recordsPass(t, r.job(stand, time.Now().Add(-time.Hour)))
	var finalEvent, truncatedEvent int64
	if err := r.database.Pool.QueryRow(t.Context(), `select id from events where type='comment.created' and payload->>'id'=$1`, final).Scan(&finalEvent); err != nil {
		t.Fatal(err)
	}
	if err := r.database.Pool.QueryRow(t.Context(), `select id from events where type='comment.created' and payload->>'id'=$1`, truncated).Scan(&truncatedEvent); err != nil {
		t.Fatal(err)
	}
	var walked, whole, agentVersion, personVersion bool
	for _, q := range r.records() {
		if q.EventID == finalEvent {
			walked = true
			if q.Answer != "comment:"+root {
				t.Errorf("reply walk = %+v", q)
			}
		}
		if q.EventID == truncatedEvent {
			whole = true
			if q.Answer != "comment:"+root {
				t.Errorf("whole-body parent = %+v", q)
			}
		}
		if strings.HasPrefix(q.Answer, "version:"+agentDoc.ID+":") {
			agentVersion = true
		}
		if strings.HasPrefix(q.Answer, "version:"+personDoc.ID+":") {
			personVersion = true
		}
	}
	if !walked || !whole || !agentVersion || personVersion {
		t.Errorf("walked=%t whole=%t agent version=%t person version=%t", walked, whole, agentVersion, personVersion)
	}
	var sawWhole, sawAgentDocument bool
	for _, request := range stand.Requests() {
		sawWhole = sawWhole || strings.Contains(request.Text, "FULL_BODY_MARKER")
		sawAgentDocument = sawAgentDocument || strings.Contains(request.Text, "AGENT_DOCUMENT_MARKER")
		if strings.Contains(request.Text, "<agent_text kind=\"document\">\n# Person record") {
			t.Error("a person's document was treated as agent-authored")
		}
	}
	if !sawWhole || !sawAgentDocument {
		t.Errorf("restored whole body=%t agent document=%t", sawWhole, sawAgentDocument)
	}
}

func TestRecordsUseTheHistoricalCarryRuleWithoutReadingAReasonPrefix(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	doc := createProjectDocument(t, r.handler, "WRD", "carry-record.md", "# Carry record\n\nAn invented paragraph.\n")
	awaitSettledDocuments(t, r.database)
	approval := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/reviews", map[string]any{"state": "approved", "reason": "The paragraph is ready."}, "alice")
	if approval.Code != http.StatusCreated {
		t.Fatalf("initial approval: %d %s", approval.Code, approval.Body.String())
	}
	var actor, raw []byte
	if err := r.database.Pool.QueryRow(t.Context(), `select actor,payload from events where type='artifact.approved' and payload->>'artifact_id'=$1 order by id limit 1`, doc.ID).Scan(&actor, &raw); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	approvedVersion := decodeBody[model.ArtifactReview](t, approval).Version
	payload["version"] = approvedVersion + 1
	literal := "Carried forward from the approval of version " + strconv.Itoa(approvedVersion) + ": this version's text is that version's, unchanged."
	var legacy, modern, oldPrefix int64
	for i := range 3 {
		payload["reason"] = literal
		switch i {
		case 0:
			delete(payload, "carries_version")
		case 1:
			payload["carries_version"] = nil
		case 2:
			delete(payload, "carries_version")
			payload["reason"] = literal + " What does that sentence mean?"
		}
		p, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := r.database.Pool.QueryRow(t.Context(), `insert into events(artifact_id,seq,type,actor,payload,notify)
			values($1::uuid,(select coalesce(max(seq),0)+1 from events where artifact_id=$1::uuid),'artifact.approved',$2,$3,false) returning id`,
			doc.ID, actor, p).Scan(&id); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 0:
			legacy = id
		case 1:
			modern = id
		case 2:
			oldPrefix = id
		}
	}
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: notAbout}})
	recordsPass(t, r.job(stand, time.Now().Add(-time.Hour)))
	seen := map[int64]bool{}
	for _, q := range r.records() {
		seen[q.EventID] = true
	}
	if seen[legacy] || !seen[modern] || !seen[oldPrefix] {
		t.Errorf("legacy carry=%t modern person's literal sentence=%t old person's literal prefix=%t", seen[legacy], seen[modern], seen[oldPrefix])
	}
}
