//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type newJudgedRemark struct {
	Project string `json:"project"`
	Text    string `json:"text"`
}

type judgedRemark struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Text    string `json:"text"`
}

type judgedRemarkInput struct{ Body newJudgedRemark }

type judgedRemarkOutput struct{ Body judgedRemark }

type judgedRemarks struct {
	server   apptest.Server
	database *store.Store
	refuses  error
	recovers bool
	replayed atomic.Int32
}

const judgedKey = "a-judged-remark"

func (served *judgedRemarks) binding(hooks routing.Hooks) routing.Binding {
	return routing.Bind(routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[judgedRemarkInput, judgedRemarkOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/judged-remarks", DefaultStatus: http.StatusCreated, Description: "Add a remark to the project that the body names."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightFiltered, Kind: routing.KindCollection,
			Scope: routing.ScopeDeployment, CrossProject: true, Versions: routing.OnlyV2, KeptAnswer: routing.KeptJudged,
		},
	}), served.add, hooks)
}

func newJudgedRemarks(t *testing.T, recovers bool) *judgedRemarks {
	t.Helper()
	served := &judgedRemarks{database: storetest.Open(t), recovers: recovers}
	served.exec(t, `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`)
	hooks := routing.Hooks{AuthorizeStoredSuccess: served.judge}
	if recovers {
		hooks.Recovery = routing.Recover(served.read, routing.ReplaysEach)
	}
	served.server = apptest.New(t, apptest.WithDatabase(served.database), apptest.WithModule(apptest.Serving("scratch", served.binding(hooks))))
	return served
}

func (served *judgedRemarks) mayAdd(ctx context.Context, project string) error {
	if !core.ProjectSeen(ctx)(project) {
		return apicode.Refuse(apicode.ProjectNotFound, "no project has the key %s", project)
	}
	return served.refuses
}

func (served *judgedRemarks) judge(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	var sent newJudgedRemark
	if err := routing.ReadJSON(request.Raw, &sent); err != nil {
		return nil, err
	}
	return stored, served.mayAdd(ctx, sent.Project)
}

func (served *judgedRemarks) read(ctx context.Context, _ *routing.Request, point core.DefinitionRecovery) (*judgedRemarkOutput, error) {
	served.replayed.Add(1)
	remark := judgedRemark{ID: point.DefinitionID, Project: "ACME"}
	err := served.database.Pool.QueryRow(ctx, `select body from comments where id = $1::uuid`, remark.ID).Scan(&remark.Text)
	return &judgedRemarkOutput{Body: remark}, err
}

func (served *judgedRemarks) add(ctx context.Context, in *judgedRemarkInput) (*judgedRemarkOutput, error) {
	if err := served.mayAdd(ctx, in.Body.Project); err != nil {
		return nil, err
	}
	tx, err := served.database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	remark := judgedRemark{Project: in.Body.Project, Text: in.Body.Text}
	if err := tx.QueryRow(ctx, `insert into comments (author, body, direct_session_id)
		values ('{"kind":"user","id":"alice"}', $1, 's-alpha') returning id::text`, remark.Text).Scan(&remark.ID); err != nil {
		return nil, err
	}
	if served.recovers {
		if err := (core.RecoveryHandle[core.DefinitionRecovery]{}).Bind(ctx, tx, core.DefinitionRecovery{DefinitionID: remark.ID}); err != nil {
			return nil, err
		}
	}
	return &judgedRemarkOutput{Body: remark}, tx.Commit(ctx)
}

func (served *judgedRemarks) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := served.database.Pool.Exec(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
}

func (served *judgedRemarks) send(t *testing.T, key string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, served.server.Mux, http.MethodPost, "/api/v2/judged-remarks", map[string]any{"project": "ACME", "text": "plainly said"}, "alice", key)
}

func (served *judgedRemarks) written(t *testing.T) (remark judgedRemark) {
	t.Helper()
	first := served.send(t, judgedKey)
	if err := json.Unmarshal(first.Body.Bytes(), &remark); err != nil || first.Code != http.StatusCreated || apitest.Replayed(first) {
		t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
	}
	return remark
}

func (served *judgedRemarks) wroteOnce(t *testing.T) {
	t.Helper()
	var rows int
	if err := served.database.Pool.QueryRow(t.Context(), `select count(*) from comments`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("the repeats left %d remarks, want the one of the write", rows)
	}
}

// TestTheServerDoesNotStartWithAJudgedWriteThatHasNoJudge: a Recovery beside the judge is no fault, since the judge is
// asked before it, and it is not required, since without one the repeat of a lost answer is refused.
func TestTheServerDoesNotStartWithAJudgedWriteThatHasNoJudge(t *testing.T) {
	t.Parallel()
	served := &judgedRemarks{}
	start := func(hooks routing.Hooks) string {
		return apptest.StartRefusal(t, append(app.Modules(), apptest.Serving("scratch", served.binding(hooks))), core.Deps{})
	}
	if refusal := start(routing.Hooks{}); !strings.Contains(refusal, "has no AuthorizeStoredSuccess: POST /api/v2/judged-remarks") {
		t.Errorf("the start without the judge is refused with %q, want the write that has none", refusal)
	}
	for _, hooks := range []routing.Hooks{
		{AuthorizeStoredSuccess: served.judge},
		{AuthorizeStoredSuccess: served.judge, Recovery: routing.Recover(served.read, routing.ReplaysEach)},
	} {
		if refusal := start(hooks); refusal != "" {
			t.Errorf("the start with the judge is refused with %q, want none", refusal)
		}
	}
}

// TestAJudgedRepeatIsAnsweredToWhoMaySendItNow takes the right to write from the caller by its project and by its
// actor. No row is hidden from a caller whose actor is refused, so its sight alone would let it through. An answer
// that a delete ended is refused to a caller who keeps the right, in words that one without it does not get. A
// Recovery reads the remark as it stands, so its answer shows the edit, and it reads nothing for a caller without
// the right.
func TestAJudgedRepeatIsAnsweredToWhoMaySendItNow(t *testing.T) {
	t.Parallel()
	for _, right := range []struct {
		name           string
		take, giveBack func(*testing.T, *judgedRemarks)
	}{
		{"a project that the caller no longer sees",
			func(t *testing.T, served *judgedRemarks) {
				served.exec(t, `update projects set visibility = 'private', owner = 'bob'`)
			},
			func(t *testing.T, served *judgedRemarks) {
				served.exec(t, `update projects set visibility = 'public'`)
			}},
		{"an actor that the caller may no longer name",
			func(_ *testing.T, served *judgedRemarks) {
				served.refuses = apicode.Refuse(apicode.ActorSessionMismatch, "the credential is of another session")
			},
			func(_ *testing.T, served *judgedRemarks) { served.refuses = nil }},
	} {
		for _, answer := range []struct {
			name                  string
			ended, recovers, lost bool
		}{
			{name: "kept"}, {name: "ended by a delete", ended: true},
			{name: "kept beside a Recovery", recovers: true}, {name: "lost beside a Recovery", recovers: true, lost: true},
		} {
			t.Run(right.name+", its answer "+answer.name, func(t *testing.T) {
				t.Parallel()
				served := newJudgedRemarks(t, answer.recovers)
				remark := served.written(t)
				if answer.ended {
					served.exec(t, `update comments set deleted_at = now(), deleted_by = author`)
				}
				if answer.recovers {
					served.exec(t, `update comments set body = 'edited'`)
					remark.Text = "edited"
				}
				if answer.lost {
					apitest.LoseAnswer(t, served.database, judgedKey)
				}
				answered := func(when string) {
					repeat := served.send(t, judgedKey)
					var got judgedRemark
					if err := json.Unmarshal(repeat.Body.Bytes(), &got); err != nil {
						t.Fatalf("%s: read %s: %v", when, repeat.Body, err)
					}
					switch {
					case answer.ended:
						if !strings.Contains(repeat.Body.String(), codeOf(contracts.IdempotencyAnswerNotKept)) {
							t.Errorf("%s: the repeat answers %d %s, want %s", when, repeat.Code, repeat.Body, contracts.IdempotencyAnswerNotKept)
						}
					case repeat.Code != http.StatusCreated, !apitest.Replayed(repeat), got != remark:
						t.Errorf("%s: the repeat answers %d %s, want %+v as a replay", when, repeat.Code, repeat.Body, remark)
					}
				}
				answered("with the right")
				read := served.replayed.Load()
				right.take(t, served)
				repeat, fresh := served.send(t, judgedKey), served.send(t, "another-remark")
				if fresh.Code < http.StatusBadRequest || repeat.Code != fresh.Code || repeat.Body.String() != fresh.Body.String() || apitest.Replayed(repeat) {
					t.Errorf("without the right the repeat answers %d %s, replayed %t, want what a new request gets: %d %s",
						repeat.Code, repeat.Body, apitest.Replayed(repeat), fresh.Code, fresh.Body)
				}
				if again := served.replayed.Load(); again != read {
					t.Errorf("without the right the Recovery ran %d times, want none", again-read)
				}
				right.giveBack(t, served)
				answered("with the right again")
				served.wroteOnce(t)
			})
		}
	}
}

// TestAJudgedRepeatOfALostAnswerLearnsOnlyThatTheWriteStands has no Recovery, which alone could say what was written.
func TestAJudgedRepeatOfALostAnswerLearnsOnlyThatTheWriteStands(t *testing.T) {
	t.Parallel()
	served := newJudgedRemarks(t, false)
	remark := served.written(t)
	apitest.LoseAnswer(t, served.database, judgedKey)
	served.exec(t, `update request_keys set committed_at = now()`)
	learnsNothing := func(when string) {
		repeat := served.send(t, judgedKey)
		said := repeat.Body.String()
		if repeat.Code != http.StatusConflict || !strings.Contains(said, codeOf(contracts.IdempotencyKeyCommitted)) {
			t.Errorf("%s the repeat answers %d %s, want 409 %s", when, repeat.Code, said, contracts.IdempotencyKeyCommitted)
		}
		for _, word := range []string{remark.ID, remark.Text, remark.Project} {
			if strings.Contains(said, word) {
				t.Errorf("%s the refusal holds %q of the remark: %s", when, word, said)
			}
		}
	}
	learnsNothing("while its caller sees the project")
	served.exec(t, `update projects set visibility = 'private', owner = 'bob'`)
	learnsNothing("once its caller does not see the project")
	served.wroteOnce(t)
}

// TestAJudgedRefusalGoesBackToItsWriterAlone: the judge decides on a success. A refusal can name what its writer saw, so
// another agent of the same person reads only that it is not kept for it, while a project is hidden from the person.
func TestAJudgedRefusalGoesBackToItsWriterAlone(t *testing.T) {
	t.Parallel()
	served := newJudgedRemarks(t, false)
	served.exec(t, `insert into projects (key, name, default_assignee, visibility, owner) values ('HIDE', 'Hidden', 'bob', 'private', 'bob')`)
	served.refuses = apicode.Refuse(apicode.InvalidInput, "the remark names the lantern")
	send := func(token string) *httptest.ResponseRecorder {
		request := apitest.BrokerRequest(t, http.MethodPost, "/api/v2/judged-remarks", map[string]any{"project": "ACME", "text": "plainly said"}, "Bearer "+token, "")
		request.Header.Set(contracts.IdempotencyKeyHeader, judgedKey)
		response := httptest.NewRecorder()
		served.server.Mux.ServeHTTP(response, request)
		return response
	}
	writer := apitest.MintPersonalToken(t, served.server.Mux, "alice", "the writer", nil).Token
	another := apitest.MintPersonalToken(t, served.server.Mux, "alice", "another agent", nil).Token
	first := send(writer)
	if first.Code != http.StatusBadRequest || apitest.Replayed(first) || !strings.Contains(first.Body.String(), "the lantern") {
		t.Fatalf("the write answered %d %s, want 400 that names the lantern", first.Code, first.Body)
	}
	served.refuses = nil
	if again := send(writer); again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("the writer's repeat answers %d %s, want the kept refusal %s", again.Code, again.Body, first.Body)
	}
	if again := send(another); strings.Contains(again.Body.String(), "the lantern") || !strings.Contains(again.Body.String(), codeOf(contracts.IdempotencyAnswerNotKept)) {
		t.Errorf("the repeat of another agent answers %d %s, want %s without the refusal's words", again.Code, again.Body, contracts.IdempotencyAnswerNotKept)
	}
}
