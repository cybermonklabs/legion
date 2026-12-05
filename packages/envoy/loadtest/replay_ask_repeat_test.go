package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestTheReplayRecreatesARecordedAskWhoseRepeatIsAlreadyAnswered: with a matching answered ask
// already present on the server, both the replay plan's ask-open path (replay_plan.go) and the
// replay seed's ask path (replay_seed_asks.go questionBody) send force: true so each recorded ask
// is recreated instead of refused with 409 POSSIBLE_REPEAT, and the following answer or resolution
// uses the ask id the create returned.
func TestTheReplayRecreatesARecordedAskWhoseRepeatIsAlreadyAnswered(t *testing.T) {
	const repeatedQuestion = "Should the worker drain in-flight jobs before rolling?"

	var mu sync.Mutex
	nextAsk := 0
	createdAsks := map[string]bool{}
	answeredAsks := []string{}
	resolvedAsks := []string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/issues/ACME-1/asks":
			var body struct {
				Question string `json:"question"`
				Force    bool   `json:"force"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body.Question == repeatedQuestion && !body.Force {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"code":"POSSIBLE_REPEAT","error":"likely repeats an earlier answer; use dispatch ask --force"}`)
				return
			}
			nextAsk++
			id := fmt.Sprintf("local-ask-%d", nextAsk)
			createdAsks[id] = true
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"id":%q,"edited_at":null}`, id)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/asks/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/asks/")
			if !createdAsks[id] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprintf(w, `{"ask":{"id":%q,"edited_at":null}}`, id)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/answer"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/asks/"), "/answer")
			if !createdAsks[id] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			answeredAsks = append(answeredAsks, id)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/resolve"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/asks/"), "/resolve")
			if !createdAsks[id] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			resolvedAsks = append(resolvedAsks, id)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Run("replay plan path", func(t *testing.T) {
		p := rpPlan(t, rpOptions(), []string{
			rpEvent(1, "ask.opened", "ACME-1", rpSession, 1*time.Second, map[string]any{
				"id": "A-plan-1", "question": repeatedQuestion, "kind": "question",
				"options": []any{map[string]any{"label": "Drain"}}, "urgency": "high",
				"forced": map[string]any{"past": []any{map[string]any{"kind": "ask", "ref": "dispatch://ACME-1/ask/earlier"}}},
			}),
			rpEvent(2, "ask.answered", "ACME-1", rpUser, 2*time.Second, map[string]any{
				"id": "A-plan-1", "answer": map[string]any{"user": "person-a", "selected": []string{"Drain"}},
			}),
			rpEvent(3, "ask.opened", "ACME-1", rpSession, 3*time.Second, map[string]any{
				"id": "A-plan-2", "question": repeatedQuestion, "kind": "question",
				"options": []any{map[string]any{"label": "Drain"}}, "urgency": "med",
			}),
			rpEvent(4, "ask.resolved", "ACME-1", rpSession, 4*time.Second, map[string]any{
				"id": "A-plan-2", "resolution": map[string]any{"kind": "resolved", "reason": "Handled."},
			}),
		}, nil)
		if len(p.Actions) != 4 {
			t.Fatalf("planned %d actions, want 4", len(p.Actions))
		}
		for _, idx := range []int{0, 2} {
			if force, _ := p.Actions[idx].Stages[0][0].Body["force"].(bool); !force {
				t.Fatalf("action %d ask-open body = %v, want force: true", idx, p.Actions[idx].Stages[0][0].Body)
			}
		}

		rr := &replayRun{
			setup:   &replaySetup{plan: p, opt: rpOptions()},
			futures: map[replayRef]*replayFuture{},
			ids:     map[[2]string]string{{idIssue, "ACME-1"}: "ACME-1"},
			writes:  map[string]*replayWriteCount{},
			skipped: map[string]int{},
		}
		for _, a := range p.Actions {
			if rr.writes[a.Kind] == nil {
				rr.writes[a.Kind] = &replayWriteCount{}
			}
			rr.writes[a.Kind].Planned++
			for _, st := range a.Stages {
				for _, r := range st {
					for _, pr := range r.Produces {
						rr.futures[pr.Ref] = &replayFuture{done: make(chan struct{})}
					}
				}
			}
		}
		recs := newCollector[reqRec](16)
		for _, a := range p.Actions {
			rr.do(context.Background(), srv.URL, "tok", a, time.Now(), recs)
		}
		for _, kind := range []string{rkAskOpen, rkAskAnswer, rkAskResolve} {
			if w := rr.writes[kind]; w.Failed != 0 || rr.skipped[kind] != 0 {
				t.Fatalf("%s writes = %+v skipped=%d, want 0 failed and 0 skipped", kind, *w, rr.skipped[kind])
			}
		}
		mu.Lock()
		gotAnswered := append([]string(nil), answeredAsks...)
		gotResolved := append([]string(nil), resolvedAsks...)
		mu.Unlock()
		if len(gotAnswered) != 1 || gotAnswered[0] != "local-ask-1" {
			t.Fatalf("answered ask ids = %v, want [local-ask-1]", gotAnswered)
		}
		if len(gotResolved) != 1 || gotResolved[0] != "local-ask-2" {
			t.Fatalf("resolved ask ids = %v, want [local-ask-2]", gotResolved)
		}
	})

	t.Run("replay seed path", func(t *testing.T) {
		ctx := context.Background()
		ask := &replayAsk{
			ID:       "A-seed-1",
			Kind:     "question",
			Question: repeatedQuestion,
			Options:  []replayAskOption{{Label: "Drain"}},
			Urgency:  "high",
			Author:   replayActor{Kind: "session", ID: "ses-seed"},
			State:    "answered",
			Answer:   &replayAskAnswer{User: "alice", Selected: []string{"Drain"}},
		}
		w, body, err := questionBody(ask)
		if err != nil {
			t.Fatalf("questionBody: %v", err)
		}
		if force, _ := body["force"].(bool); !force {
			t.Fatalf("questionBody = %v, want force: true", body)
		}

		seeder := &replaySeeder{
			api:    newAPI(srv.URL, "tok", 1),
			ids:    newIDStore(nil, map[[2]string]string{{idIssue, "ACME-1"}: "ACME-1"}),
			lg:     log.New(io.Discard, "", 0),
			counts: map[string]int{},
			marks:  map[string]int{},
		}
		res, err := seeder.write(ctx, seedWrite{
			kind: "ask", issue: "ACME-1", step: "ask-create", logged: ask.ID,
			method: http.MethodPost, path: "/api/v1/issues/ACME-1/asks", w: w, body: jsonBody(body),
		})
		if err != nil {
			t.Fatalf("seed ask-create: %v", err)
		}
		localID := idOf(res)
		if localID != "local-ask-3" {
			t.Fatalf("seeded ask id = %q, want local-ask-3", localID)
		}
		editedAt, err := seeder.askEditedAt(ctx, ask.ID, localID)
		if err != nil {
			t.Fatalf("askEditedAt: %v", err)
		}
		if _, err := seeder.write(ctx, seedWrite{
			kind: "answer", issue: "ACME-1", step: "answer", logged: ask.ID,
			method: http.MethodPost, path: "/api/v1/asks/" + localID + "/answer",
			w: who{person: ask.Answer.User}, body: jsonBody(answerBody(ask, editedAt)),
		}); err != nil {
			t.Fatalf("seed answer: %v", err)
		}
		mu.Lock()
		lastAnswered := answeredAsks[len(answeredAsks)-1]
		mu.Unlock()
		if lastAnswered != localID {
			t.Fatalf("seed answer targeted %q, want created ask %q", lastAnswered, localID)
		}
	})
}
