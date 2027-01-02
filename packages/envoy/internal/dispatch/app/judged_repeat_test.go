//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

func newJudgedRemarks(t *testing.T) *judgedRemarks {
	t.Helper()
	served := &judgedRemarks{database: storetest.Open(t)}
	served.exec(t, `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`)
	served.server = apptest.New(t, apptest.WithDatabase(served.database),
		apptest.WithModule(apptest.Serving("scratch", served.binding(routing.Hooks{AuthorizeStoredSuccess: served.judge}))))
	return served
}

func (served *judgedRemarks) mayAdd(ctx context.Context, project string) error {
	if !core.ProjectSeen(ctx)(project) {
		return apicode.Refuse(apicode.ProjectNotFound, "no project has the key %s", project)
	}
	return served.refuses
}

func (served *judgedRemarks) judge(ctx context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
	var kept judgedRemark
	if err := json.Unmarshal(stored, &kept); err != nil {
		return nil, err
	}
	return stored, served.mayAdd(ctx, kept.Project)
}

func (served *judgedRemarks) add(ctx context.Context, in *judgedRemarkInput) (*judgedRemarkOutput, error) {
	if err := served.mayAdd(ctx, in.Body.Project); err != nil {
		return nil, err
	}
	remark := judgedRemark{Project: in.Body.Project, Text: in.Body.Text}
	err := served.database.Pool.QueryRow(ctx, `insert into comments (author, body, direct_session_id)
		values ('{"kind":"user","id":"alice"}', $1, 's-alpha') returning id::text`, remark.Text).Scan(&remark.ID)
	return &judgedRemarkOutput{Body: remark}, err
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

// TestTheServerDoesNotStartWithAJudgedWriteThatHasNoJudge: nor with one that has a Recovery beside its judge, since
// the Recovery would answer a repeat that nobody judged. Without one, the repeat of a lost answer is refused.
func TestTheServerDoesNotStartWithAJudgedWriteThatHasNoJudge(t *testing.T) {
	t.Parallel()
	served := &judgedRemarks{}
	start := func(hooks routing.Hooks) string {
		return apptest.StartRefusal(t, append(app.Modules(), apptest.Serving("scratch", served.binding(hooks))), core.Deps{})
	}
	if refusal := start(routing.Hooks{}); !strings.Contains(refusal, "has no AuthorizeStoredSuccess: POST /api/v2/judged-remarks") {
		t.Errorf("the start without the judge is refused with %q, want the write that has none", refusal)
	}
	unjudged := routing.Recover(func(context.Context, *routing.Request, core.DefinitionRecovery) (*judgedRemarkOutput, error) {
		return nil, nil
	}, routing.ReplaysEach)
	if refusal := start(routing.Hooks{AuthorizeStoredSuccess: served.judge, Recovery: unjudged}); !strings.Contains(refusal, "answers from a record too: POST /api/v2/judged-remarks") {
		t.Errorf("the start with a Recovery beside the judge is refused with %q, want the write that answers from it", refusal)
	}
	if refusal := start(routing.Hooks{AuthorizeStoredSuccess: served.judge}); refusal != "" {
		t.Errorf("the start with the judge is refused with %q, want none", refusal)
	}
}

// TestAJudgedRepeatIsAnsweredToWhoMaySendItNow takes the right to write from the caller by its project and by its
// actor. No row is hidden from a caller whose actor is refused, so its sight alone would let it through. An answer
// that a delete ended is refused to a caller who keeps the right, in words that one without it does not get.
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
		for _, ended := range []bool{false, true} {
			name := right.name
			if ended {
				name += ", its answer ended by a delete"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				served := newJudgedRemarks(t)
				remark := served.written(t)
				if ended {
					served.exec(t, `update comments set deleted_at = now(), deleted_by = author`)
				}
				answered := func(when string) {
					repeat := served.send(t, judgedKey)
					var kept judgedRemark
					if err := json.Unmarshal(repeat.Body.Bytes(), &kept); err != nil {
						t.Fatalf("%s: read %s: %v", when, repeat.Body, err)
					}
					switch {
					case ended:
						if !strings.Contains(repeat.Body.String(), codeOf(contracts.IdempotencyAnswerNotKept)) {
							t.Errorf("%s: the repeat answers %d %s, want %s", when, repeat.Code, repeat.Body, contracts.IdempotencyAnswerNotKept)
						}
					case repeat.Code != http.StatusCreated, !apitest.Replayed(repeat), kept != remark:
						t.Errorf("%s: the repeat answers %d %s, want the kept %+v", when, repeat.Code, repeat.Body, remark)
					}
				}
				answered("with the right")
				right.take(t, served)
				repeat, fresh := served.send(t, judgedKey), served.send(t, "another-remark")
				if fresh.Code < http.StatusBadRequest || repeat.Code != fresh.Code || repeat.Body.String() != fresh.Body.String() || apitest.Replayed(repeat) {
					t.Errorf("without the right the repeat answers %d %s, replayed %t, want what a new request gets: %d %s",
						repeat.Code, repeat.Body, apitest.Replayed(repeat), fresh.Code, fresh.Body)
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
	served := newJudgedRemarks(t)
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
