package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReplaySeedImportsAnAnswerBySomeoneOtherThanTheAddressee(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("replay-seed-test"), nil)
	for _, login := range []string{"alice", "bob", "carol"} {
		if err := people.Record(ctx, login); err != nil {
			t.Fatal(err)
		}
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() {
		if err := documents.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	const token = "replay-seed-test-token"
	tokens, err := auth.ParseSharedAgentTokens(token)
	if err != nil {
		t.Fatal(err)
	}
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people},
		ServerURL: "https://dispatch.example", Docs: documents, Events: broker,
		TestHooksEnabled: true, AgentTokens: tokens,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	t.Cleanup(dispatchapi.Register(mux, ctx, deps).Wait)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	pool, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	seeder := newReplaySeeder(endpoints{dispatch: server.URL, token: token}, pool, 1, 1, false)
	if _, err := pool.Exec(ctx, replayIDsDDL); err != nil {
		t.Fatal(err)
	}
	seeder.ids = newIDStore(pool, nil)

	post := func(path, login string, body map[string]any, status int) []byte {
		t.Helper()
		res := seeder.api.call(ctx, http.MethodPost, "/api/v1/"+path, who{person: login}, body)
		if res.err != nil || res.status != status {
			t.Fatalf("POST %s as %s: status %d, want %d; error %v; body %s", path, login, res.status, status, res.err, res.body)
		}
		return res.body
	}
	post("projects", "alice", map[string]any{"key": "HIST", "name": "History", "default_assignee": "alice"}, http.StatusCreated)
	post("issues", "alice", map[string]any{"project": "HIST", "title": "Historical answers", "spec": "# History\n"}, http.StatusCreated)
	const question = "Which region?"
	local := idOf(post("issues/HIST-1/asks", "alice", map[string]any{
		"question": question, "asked_of": "bob", "options": []map[string]string{{"label": "East"}, {"label": "West"}},
	}, http.StatusCreated))
	if local == "" {
		t.Fatal("ask create returned no id")
	}

	// The normal route must still reject the recorded answerer, who is not the addressee.
	selection := []string{"East"}
	text := "Use the east region."
	refused := post("asks/"+local+"/answer", "carol", map[string]any{
		"selected": selection, "text": text, "expected_edited_at": nil,
	}, http.StatusForbidden)
	if code := errorCode(refused); code != "ASK_NOT_ADDRESSEE" {
		t.Fatalf("live answer refusal = %q, want ASK_NOT_ADDRESSEE", code)
	}

	var openedAt time.Time
	if err := pool.QueryRow(ctx, `select created_at from public.asks where id = $1`, local).Scan(&openedAt); err != nil {
		t.Fatal(err)
	}
	answeredAt := openedAt.Add(time.Minute)
	logged := replayAsk{ID: "historical-ask", Kind: "question", State: "answered", Question: question,
		Answer: &replayAskAnswer{User: "carol", Selected: selection, Text: &text, At: answeredAt}}
	var comments []localComment
	if err := seeder.ask(ctx, "HIST-1", nil, &logged, nil, &comments); err != nil {
		t.Fatal(err)
	}

	var state, recipient string
	var answer model.AskAnswer
	if err := pool.QueryRow(ctx, `select state, asked_of, answer from public.asks where id = $1`, local).Scan(&state, &recipient, &answer); err != nil {
		t.Fatal(err)
	}
	if state != "answered" || recipient != "bob" || answer.User != "carol" ||
		!answer.At.Equal(answeredAt) || answer.Text == nil || *answer.Text != text || !slices.Equal(answer.Selected, selection) {
		t.Fatalf("seeded ask: state %q, addressed to %q, answer %+v; want original addressee bob and carol's recorded answer", state, recipient, answer)
	}
	var actor string
	if err := pool.QueryRow(ctx, `select actor->>'id' from public.events where type = 'ask.answered' and payload->>'id' = $1`, local).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if actor != "carol" {
		t.Fatalf("answer event actor = %q, want carol", actor)
	}
	if mapped, ok := seeder.ids.get(idAnswer, logged.ID); !ok || mapped != local {
		t.Fatalf("answer mapped to %q (present: %t), want %q", mapped, ok, local)
	}
}
