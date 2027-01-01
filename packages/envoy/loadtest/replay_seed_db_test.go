//go:build bazel

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const replayShadowTestSchema = `
create table %[1]s.loadtest_replay_ids (
  kind text not null, logged_id text not null, local_id text not null, primary key (kind, logged_id));
create table %[1]s.loadtest_replay_anchors (
  kind text not null, logged_id text not null, local_id text not null, logged_doc text not null,
  branch text not null, block_id text not null, span_start int not null, span_end int not null,
  quote_at int not null default -1, primary key (kind, logged_id));`

func TestReplaySeedReadsPublicUnderAShadowingUserSchema(t *testing.T) {
	pool, dsn := seedTestDB(t)
	shadowed, schema := shadowSeedTestDB(t, pool, dsn)
	seedTestExec(t, pool, fmt.Sprintf(replayShadowTestSchema, schema))
	seedTestExec(t, shadowed, replayIDsDDL)
	ctx := t.Context()

	var madeSchema bool
	if err := shadowed.QueryRow(ctx, `select exists (select 1 from pg_namespace where nspname = 'loadtest')`).Scan(&madeSchema); err != nil {
		t.Fatal(err)
	}
	if madeSchema {
		t.Fatal("the replay created a separate loadtest schema")
	}
	ids, err := loadIDStore(ctx, shadowed)
	if err != nil {
		t.Fatalf("load replay ids under the shadow: %v", err)
	}
	if n := ids.len(); n != 0 {
		t.Fatalf("a fresh replay map has %d rows, want none", n)
	}
	wantIDs := map[[2]string]string{
		{idArtifact, "d1"}: "local-d1", {idComment, "c1"}: "local-c1", {idAsk, "a1"}: "local-a1",
	}
	for key, local := range wantIDs {
		if err := ids.put(ctx, key[0], key[1], local); err != nil {
			t.Fatalf("write %v under the shadow: %v", key, err)
		}
	}
	seeder := &replaySeeder{pool: shadowed, rules: map[string]int{}}
	doc := &issueDoc{a: &replayArtifact{ID: "d1", Kind: "doc"}, local: "local-d1"}
	if err := seeder.recordAnchor(ctx, idComment, "c1", "local-c1", doc,
		anchorChoice{Branch: ruleInBlock, BlockID: "b1", Start: 11, End: 42}); err != nil {
		t.Fatalf("write comment anchor under the shadow: %v", err)
	}
	occurrence := 1
	if err := seeder.recordAnchor(ctx, idAsk, "a1", "local-a1", doc,
		anchorChoice{Branch: ruleLoggedQuote, BlockID: "b2", Start: 50, End: 90, Occurrence: &occurrence, QuoteAt: 61}); err != nil {
		t.Fatalf("write ask anchor under the shadow: %v", err)
	}

	var shadowIDs, publicIDs, shadowAnchors, publicAnchors int
	if err := shadowed.QueryRow(ctx, `select (select count(*) from loadtest_replay_ids), (select count(*) from public.loadtest_replay_ids),
		(select count(*) from loadtest_replay_anchors), (select count(*) from public.loadtest_replay_anchors)`).
		Scan(&shadowIDs, &publicIDs, &shadowAnchors, &publicAnchors); err != nil {
		t.Fatal(err)
	}
	if shadowIDs != 0 || publicIDs != 3 || shadowAnchors != 0 || publicAnchors != 2 {
		t.Fatalf("shadow/public replay ids = %d/%d, anchors = %d/%d; want 0/3 and 0/2",
			shadowIDs, publicIDs, shadowAnchors, publicAnchors)
	}
	got, err := readReplayIDs(ctx, shadowed)
	if err != nil {
		t.Fatalf("read replay ids under the shadow: %v", err)
	}
	if !maps.Equal(got, wantIDs) {
		t.Errorf("replay ids under the shadow = %v, want %v", got, wantIDs)
	}
	anchors, err := readReplayAnchors(ctx, shadowed)
	if err != nil {
		t.Fatalf("read replay anchors under the shadow: %v", err)
	}
	wantAnchors := map[[2]string]anchorRow{
		{idComment, "c1"}: {ruleInBlock, 11, 42, -1},
		{idAsk, "a1"}:     {ruleLoggedQuote, 50, 90, 61},
	}
	if !maps.Equal(anchors, wantAnchors) {
		t.Errorf("replay anchors under the shadow = %v, want %v", anchors, wantAnchors)
	}
	resumed, err := loadIDStore(ctx, shadowed)
	if err != nil {
		t.Fatalf("resume replay under the shadow: %v", err)
	}
	if local, ok := resumed.get(idComment, "c1"); !ok || local != "local-c1" {
		t.Errorf("the resumed replay mapped c1 to %q (found %t), want local-c1", local, ok)
	}

	seedTestExec(t, pool, fmt.Sprintf(`
		create table public.asks (
			id text, state text, answer jsonb, node_kind text, block_artifact_id text, block_id text);
		create table public.graph_tuples (
			seq bigint, from_kind text, from_id text, kind text, to_kind text, to_id text, asserted boolean);
		create table %[1]s.asks (like public.asks);
		create table %[1]s.graph_tuples (like public.graph_tuples);
		insert into public.asks values ('ask-1', 'open', null, 'ask', 'doc-1', 'block-1');
		insert into public.graph_tuples values
			(1, 'ask', 'ask-1', 'answer_state', 'value', 'answered', true),
			(2, 'ask', 'ask-1', 'answer', 'value', 'public answer', true);
		insert into %[1]s.graph_tuples values
			(1, 'ask', 'ask-1', 'answer_state', 'value', 'answered', true),
			(2, 'ask', 'ask-1', 'answer', 'value', 'shadow answer', true);
	`, schema))
	conn, err := shadowed.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	served, err := servedAnswers(ctx, conn.Conn(), "doc-1")
	if err != nil {
		t.Fatalf("read served answers under the shadow: %v", err)
	}
	answer := served["block-1"]
	if len(served) != 1 || answer.state != "answered" || answer.text == nil {
		t.Fatalf("served answers under the shadow = %v, want one answered block-1 with text", served)
	}
	if *answer.text != "public answer" {
		t.Errorf("served answer under the shadow = %q, want public answer", *answer.text)
	}
}

func TestReplayWithdrawsTheExactAnswerWrittenByTheSeeder(t *testing.T) {
	pool, _ := seedTestDB(t)
	ctx := t.Context()
	seedTestExec(t, pool, replayIDsDDL)
	seedTestExec(t, pool, `create table public.asks (id text, state text);
		insert into public.asks values ('local-ask', 'open')`)
	ids, err := loadIDStore(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := ids.put(ctx, idAsk, "logged-ask", "local-ask"); err != nil {
		t.Fatal(err)
	}
	cut := time.Now().UTC().Truncate(time.Second)
	recorded, localAt := cut.Add(-time.Minute), cut.Add(time.Minute)
	actor := replayActor{Kind: "user", ID: "alice"}
	answer := &replayAskAnswer{User: actor.ID, At: recorded, Selected: []string{"Postgres"}}
	ask := replayAsk{ID: "logged-ask", Kind: "question", State: "answered", Answer: answer}
	attempts := make(chan time.Time, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/asks/local-ask":
			_ = json.NewEncoder(w).Encode(map[string]any{"ask": map[string]any{"edited_at": nil}})
		case "POST /api/v1/asks/local-ask/answer", "GET /api/v2/asks/local-ask":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "local-ask", "answer": map[string]any{"user": actor.ID, "at": localAt}})
		case "PUT /api/v2/asks/local-ask/state":
			var body struct {
				At time.Time `json:"expected_answer_at"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the withdrawal: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			attempts <- body.At
			if !body.At.Equal(localAt) {
				w.WriteHeader(http.StatusConflict)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	seeder := &replaySeeder{pool: pool, ids: ids, counts: map[string]int{},
		api: &api{base: srv.URL, client: srv.Client()}}
	if err := seeder.answer(ctx, "ACME-1", nil, &ask, "local-ask"); err != nil {
		t.Fatalf("seed the captured answer: %v", err)
	}
	persisted, err := readReplayIDs(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	revision, _ := askRevisionRef(ask.ID, answer)
	if got := persisted[[2]string{revision.Kind, revision.Logged}]; got != localAt.Format(time.RFC3339Nano) {
		t.Errorf("the seed stored revision %q, want %s", got, localAt.Format(time.RFC3339Nano))
	}
	issue := replayIssue{Key: "ACME-1", Exists: true, Asks: []replayAsk{ask}}
	payload, err := json.Marshal(rpAsk{ID: ask.ID, WithdrawnAnswer: answer})
	if err != nil {
		t.Fatal(err)
	}
	bundle := &replayBundle{State: replayState{Project: "ACME", At: cut, Issues: []replayIssue{issue}},
		Window: []replayEvent{{ID: 1, IssueKey: &issue.Key, Type: evAskOpened, Actor: actor, CreatedAt: cut.Add(time.Second), Payload: payload}}}
	options := replayOptions{rate: 1, to: time.Minute}
	plan, err := planReplay(bundle, options)
	if err != nil || len(plan.Actions) != 1 {
		t.Fatalf("plan for the seeded answer's withdrawal = %+v, %v, want one action", plan, err)
	}
	action := plan.Actions[0]
	run := &replayRun{setup: &replaySetup{plan: plan, opt: options}, ids: persisted,
		writes: map[string]*replayWriteCount{action.Kind: {}}, skipped: map[string]int{}}
	run.do(ctx, srv.URL, "", action, time.Now(), newCollector[reqRec](2))
	var triedAt time.Time
	select {
	case triedAt = <-attempts:
	default:
	}
	if !triedAt.Equal(localAt) || run.writes[action.Kind].Failed != 0 {
		t.Errorf("the withdrawal sent revision %v and %d attempts failed, want a successful withdrawal at %v",
			triedAt, run.writes[action.Kind].Failed, localAt)
	}
}
