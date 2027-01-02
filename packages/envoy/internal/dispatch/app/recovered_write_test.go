//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type keptRemark struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Advice string `json:"advice,omitempty"`
	Aside  string `json:"aside,omitempty"`
}

type newKeptRemark struct {
	Text string `json:"text" required:"true"`
}

type keepRemarkInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body newKeptRemark
}

type refusedByHuma struct{}

type resolvedRemark newKeptRemark

func (*resolvedRemark) Resolve(ctx huma.Context) []error {
	if ctx.Context().Value(refusedByHuma{}) != nil {
		return []error{apicode.RefuseInput("text", apicode.CapExceeded, "text is too long")}
	}
	return nil
}

type keepResolvedRemarkInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body resolvedRemark
}

type keepRemarkOutput struct{ Body keptRemark }

type keptRemarks struct {
	server            apptest.Server
	database          *store.Store
	handled, replayed atomic.Int32
	committed         func()
	keep              func(ctx context.Context, bind func() error) error
	later             []string
	refuses           error
}

const (
	byTheDecoder = "a request that the decoder reads"
	byHuma       = "a request that Huma reads"
	remarkKey    = "a-kept-remark"
)

func keepsRemarks[I any](policy routing.Policy, hooks routing.Hooks, add func(context.Context, *I) (*keepRemarkOutput, error)) routing.Binding {
	return routing.Bind(routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[I, keepRemarkOutput]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/kept-remarks", DefaultStatus: http.StatusCreated, Description: "Keep a remark of a project."},
		Policy: policy,
	}), add, hooks)
}

func newKeptRemarks(t *testing.T, reader string, replays routing.Replays, more ...func(*routing.Policy, *routing.Hooks)) *keptRemarks {
	t.Helper()
	served := &keptRemarks{database: storetest.Open(t), committed: func() {}, keep: func(_ context.Context, bind func() error) error { return bind() }}
	served.exec(t, `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`)
	served.exec(t, `create table scratch_remarks (id uuid primary key default gen_random_uuid(), text text not null)`)
	hooks := scratchHooks
	policy := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2,
	}
	if replays != 0 {
		hooks.Recovery = routing.Recover(served.read, replays)
	}
	for _, add := range more {
		add(&policy, &hooks)
	}
	binding := keepsRemarks(policy, hooks, func(ctx context.Context, in *keepResolvedRemarkInput) (*keepRemarkOutput, error) {
		return served.add(ctx, in.Body.Text)
	})
	if reader == byTheDecoder {
		binding = keepsRemarks(policy, hooks, func(ctx context.Context, in *keepRemarkInput) (*keepRemarkOutput, error) {
			return served.add(ctx, in.Body.Text)
		}).AtServedAddress()
	}
	served.server = apptest.New(t, apptest.WithDatabase(served.database), apptest.WithModule(apptest.Serving("scratch", binding)))
	return served
}

func (served *keptRemarks) add(ctx context.Context, text string) (*keepRemarkOutput, error) {
	served.handled.Add(1)
	tx, err := served.database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	remark := keptRemark{Text: text, Advice: "say why", Aside: "for its writer"}
	if err := tx.QueryRow(ctx, `insert into scratch_remarks (text) values ($1) returning id::text`, remark.Text).Scan(&remark.ID); err != nil {
		return nil, err
	}
	if err := served.keep(ctx, func() error {
		return core.RecoveryHandle[core.DefinitionRecovery]{}.Bind(ctx, tx, core.DefinitionRecovery{DefinitionID: remark.ID})
	}); err != nil {
		return nil, err
	}
	if err := core.HandOverIn(ctx, tx, core.WriteAnswer{Status: http.StatusCreated, Body: remark, Later: served.later}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	served.committed()
	return &keepRemarkOutput{Body: remark}, nil
}

func (served *keptRemarks) read(ctx context.Context, request *routing.Request, point core.DefinitionRecovery) (*keepRemarkOutput, error) {
	served.replayed.Add(1)
	if served.refuses != nil {
		return nil, served.refuses
	}
	if project := request.PathValue("key"); project != "ACME" {
		return nil, apicode.Refuse(apicode.ProjectNotFound, "no project has the key %s", project)
	}
	remark := keptRemark{ID: point.DefinitionID}
	var found bool
	err := served.database.Pool.QueryRow(ctx, `select coalesce(max(text), ''), count(*) = 1 from scratch_remarks where id = $1::uuid`, remark.ID).Scan(&remark.Text, &found)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, apicode.Refuse(apicode.NotFound, "the remark is gone")
	}
	return &keepRemarkOutput{Body: remark}, nil
}

func (served *keptRemarks) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := served.database.Pool.Exec(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
}

func (served *keptRemarks) send(ctx context.Context, body io.Reader) *httptest.ResponseRecorder {
	return served.sendWith(ctx, identity.UserHeader, "alice", body)
}

func (served *keptRemarks) sendWith(ctx context.Context, credential, value string, body io.Reader) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v2/projects/ACME/kept-remarks", body)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(credential, value)
	request.Header.Set(contracts.IdempotencyKeyHeader, remarkKey)
	response := httptest.NewRecorder()
	served.server.Mux.ServeHTTP(response, request)
	return response
}

func (served *keptRemarks) text(ctx context.Context, text string) *httptest.ResponseRecorder {
	return served.send(ctx, strings.NewReader(`{"text":"`+text+`"}`))
}

func (served *keptRemarks) wroteOnce(t *testing.T, why string) {
	t.Helper()
	var rows int
	if err := served.database.Pool.QueryRow(t.Context(), `select count(*) from scratch_remarks`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if runs := served.handled.Load(); rows != 1 || runs != 1 {
		t.Errorf("%s: %d runs of the handler stored %d remarks, want one of each", why, runs, rows)
	}
}

type recoveredAnswer struct {
	keptRemark
	Code       string `json:"code"`
	Recipients *struct {
		Known bool `json:"known"`
	} `json:"write_recipients"`
}

func repeatAnswered(t *testing.T, why string, response *httptest.ResponseRecorder, status int, want keptRemark, known bool) {
	t.Helper()
	var got recoveredAnswer
	err := json.Unmarshal(response.Body.Bytes(), &got)
	switch {
	case err != nil, response.Code != status, got.keptRemark != want, got.Recipients == nil, got.Recipients.Known != known:
		t.Errorf("%s: answered %d %s (%v), want %d %+v with its recipients known: %t", why, response.Code, response.Body, err, status, want, known)
	case response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1", response.Header().Get(contracts.IdempotencyKeyHeader) != remarkKey:
		t.Errorf("%s: answered with %v, want it marked as a replay under its key", why, response.Header())
	}
}

func refusedAs(t *testing.T, why string, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if !strings.Contains(response.Body.String(), `"code":"`+code.Name()+`"`) || response.Code != code.Status() {
		t.Errorf("%s: answered %d %s, want %d %s", why, response.Code, response.Body, code.Status(), code.Name())
	}
}

// TestARepeatOfACommittedWriteIsAnsweredFromItsPoint edits a remark after it was written, so that an
// answer shows whether it was kept or read anew, and repeats the write while its first answer is kept and
// after that answer was lost. The replay leaves the remark's aside out, so only an answer that goes back as
// it was kept has it.
func TestARepeatOfACommittedWriteIsAnsweredFromItsPoint(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{byTheDecoder, byHuma} {
		for _, form := range []struct {
			name                string
			replays             routing.Replays
			text, advice, aside string
			runs                int32
		}{
			{"a replay of a lost answer", routing.ReplaysLost, "first", "say why", "for its writer", 1},
			{"a replay of each repeat", routing.ReplaysEach, "edited", "", "", 2},
			{"a replay with what the kept answer adds", routing.ReplaysMerged, "edited", "say why", "", 2},
		} {
			t.Run(reader+", "+form.name, func(t *testing.T) {
				t.Parallel()
				served := newKeptRemarks(t, reader, form.replays)
				first := served.text(t.Context(), "first")
				var written keptRemark
				if err := json.Unmarshal(first.Body.Bytes(), &written); err != nil || first.Code != http.StatusCreated || written.Text != "first" {
					t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
				}
				served.exec(t, `update scratch_remarks set text = 'edited'`)
				repeatAnswered(t, "the repeat of a kept answer", served.text(t.Context(), "first"), http.StatusCreated,
					keptRemark{ID: written.ID, Text: form.text, Advice: form.advice, Aside: form.aside}, true)
				apitest.LoseAnswer(t, served.database, remarkKey)
				repeatAnswered(t, "the repeat of a lost answer", served.text(t.Context(), "first"), http.StatusCreated,
					keptRemark{ID: written.ID, Text: "edited"}, false)
				if runs := served.replayed.Load(); runs != form.runs {
					t.Errorf("the replay ran %d times, want %d", runs, form.runs)
				}
				refusedAs(t, "another remark under the key", served.text(t.Context(), "another"), apicode.KeyReused)
				served.wroteOnce(t, "after the repeats")
				served.exec(t, `delete from scratch_remarks`)
				refusedAs(t, "the repeat of a remark that is gone", served.text(t.Context(), "first"), apicode.NotFound)
				if runs := served.handled.Load(); runs != 1 {
					t.Errorf("the handler ran %d times, want once", runs)
				}
			})
		}
	}
}

// TestTheCommitOfATypedWriteStoresItsFirstAnswer repeats the write between its commit and its answer.
func TestTheCommitOfATypedWriteStoresItsFirstAnswer(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{byTheDecoder, byHuma} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			served := newKeptRemarks(t, reader, routing.ReplaysLost)
			var during *httptest.ResponseRecorder
			served.committed = func() { during = served.text(t.Context(), "first") }
			first := served.text(t.Context(), "first")
			var written keptRemark
			if err := json.Unmarshal(first.Body.Bytes(), &written); err != nil || first.Code != http.StatusCreated {
				t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
			}
			repeatAnswered(t, "the repeat before the first answer", during, http.StatusCreated, written, true)
			if during.Body.String() != first.Body.String() {
				t.Errorf("the repeat answered %s, want the first answer %s", during.Body, first.Body)
			}
			served.wroteOnce(t, "after the repeat")
			if runs := served.replayed.Load(); runs != 0 {
				t.Errorf("the replay ran %d times, want none, since the commit stored the answer", runs)
			}
		})
	}
}

// TestARefusedReplayIsMarkedAsOneUnlessItsCallerMayNotWrite: the refusal's code is the error's own either way.
func TestARefusedReplayIsMarkedAsOneUnlessItsCallerMayNotWrite(t *testing.T) {
	t.Parallel()
	gone := apicode.Refuse(apicode.NotFound, "the remark is gone")
	for _, reader := range []string{byTheDecoder, byHuma} {
		for _, c := range []struct {
			mark    string
			refusal error
		}{{"?1", gone}, {"", routing.NotAsReplay{Err: gone}}, {"", &routing.NotAsReplay{Err: gone}}} {
			for _, lost := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %T, marked %q, its answer lost: %t", reader, c.refusal, c.mark, lost), func(t *testing.T) {
					t.Parallel()
					served := newKeptRemarks(t, reader, routing.ReplaysEach)
					served.refuses = c.refusal
					served.text(t.Context(), "first")
					if lost {
						apitest.LoseAnswer(t, served.database, remarkKey)
					}
					repeat := served.text(t.Context(), "first")
					refusedAs(t, "the repeat", repeat, apicode.NotFound)
					if got := repeat.Header().Get(contracts.IdempotencyReplayedHeader); got != c.mark {
						t.Errorf("the refusal is marked %q as a replay, want %q", got, c.mark)
					}
					served.wroteOnce(t, "after the repeat")
				})
			}
		}
	}
}

// TestALostAnswerWithNoRecoveryIsRefused: without a Recovery the repeat learns only that the write stands.
func TestALostAnswerWithNoRecoveryIsRefused(t *testing.T) {
	t.Parallel()
	served := newKeptRemarks(t, byTheDecoder, 0)
	served.text(t.Context(), "first")
	apitest.LoseAnswer(t, served.database, remarkKey)
	refusedAs(t, "the repeat", served.text(t.Context(), "first"), apicode.KeyCommitted)
	served.wroteOnce(t, "after the repeat")
}

func noPoint(context.Context, func() error) error { return nil }

func asScratch(*routing.Policy, *routing.Hooks) {}

func judgesRemarks(_ *routing.Policy, hooks *routing.Hooks) {
	hooks.AuthorizeStoredSuccess = func(_ context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
		return stored, nil
	}
}

// TestARepeatUnderReplaysEachIsAlwaysAnsweredByTheRecovery runs beside no other test, since it reads the
// log of the process, where a server that is given no logger writes.
func TestARepeatUnderReplaysEachIsAlwaysAnsweredByTheRecovery(t *testing.T) {
	const line = "kept no recovery point"
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	for _, form := range []struct {
		name    string
		replays routing.Replays
		keep    func(context.Context, func() error) error
		hooks   func(*routing.Policy, *routing.Hooks)
		refused bool
	}{
		{"a replay of a lost answer", routing.ReplaysLost, noPoint, asScratch, false},
		{"a replay of each repeat", routing.ReplaysEach, noPoint, asScratch, true},
		{"a replay of each repeat, and a judge", routing.ReplaysEach, noPoint, judgesRemarks, false},
		{"a replay with what the kept answer adds", routing.ReplaysMerged, noPoint, asScratch, false},
	} {
		t.Run(form.name, func(t *testing.T) {
			var logged bytes.Buffer
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			served := newKeptRemarks(t, byTheDecoder, form.replays, form.hooks)
			served.keep = form.keep
			if first := served.text(t.Context(), "first"); first.Code != http.StatusCreated {
				t.Fatalf("the write answered %d %s, want 201", first.Code, first.Body)
			}
			if told := strings.Contains(logged.String(), line) && strings.Contains(logged.String(), "/projects/{key}/kept-remarks"); told != form.refused {
				t.Errorf("the server logged the write with no point: %t, want %t, in\n%s", told, form.refused, &logged)
			}
			repeat := served.text(t.Context(), "first")
			if form.refused {
				refusedAs(t, "the repeat", repeat, apicode.KeyCommitted)
				if body := repeat.Body.String(); strings.Contains(body, "for its writer") || !strings.Contains(body, "has no answer that it can repeat") {
					t.Errorf("the refusal of the repeat is %s, want it without the remark, and that no answer can be repeated", body)
				}
			} else if repeat.Code != http.StatusCreated || !strings.Contains(repeat.Body.String(), `"text":"first"`) {
				t.Errorf("the repeat answered %d %s, want the kept answer", repeat.Code, repeat.Body)
			}
			served.wroteOnce(t, "after the repeat")
			if runs := served.replayed.Load(); runs != 0 {
				t.Errorf("the replay ran %d times with no point, want none", runs)
			}
		})
	}
}

// TestTheJudgeDecidesEachKeptSuccessWithNoPoint under ReplaysEach, as it does for a row: a repeat gets what the
// judge leaves of the kept answer. The Recovery answers where the request kept a point.
func TestTheJudgeDecidesEachKeptSuccessWithNoPoint(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{byTheDecoder, byHuma} {
		for _, form := range []struct {
			name             string
			keep             func(context.Context, func() error) error
			text, advice     string
			judged, replayed int32
		}{
			{"no point", noPoint, "first", "say why", 1, 0},
			{"a point", func(_ context.Context, bind func() error) error { return bind() }, "edited", "", 0, 1},
		} {
			t.Run(reader+", "+form.name, func(t *testing.T) {
				t.Parallel()
				var judged atomic.Int32
				served := newKeptRemarks(t, reader, routing.ReplaysEach, func(_ *routing.Policy, hooks *routing.Hooks) {
					hooks.AuthorizeStoredSuccess = func(_ context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
						judged.Add(1)
						return bytes.Replace(stored, []byte(`,"aside":"for its writer"`), nil, 1), nil
					}
				})
				served.keep = form.keep
				var written keptRemark
				if first := served.text(t.Context(), "first"); json.Unmarshal(first.Body.Bytes(), &written) != nil || first.Code != http.StatusCreated {
					t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
				}
				served.exec(t, `update scratch_remarks set text = 'edited'`)
				repeatAnswered(t, "the repeat", served.text(t.Context(), "first"), http.StatusCreated, keptRemark{ID: written.ID, Text: form.text, Advice: form.advice}, true)
				served.wroteOnce(t, "after the repeat")
				if judges, replays := judged.Load(), served.replayed.Load(); judges != form.judged || replays != form.replayed {
					t.Errorf("the judge ran %d times and the replay %d, want %d and %d", judges, replays, form.judged, form.replayed)
				}
			})
		}
	}
}

// TestARepeatOfAnotherAgentOfThePerson has a private project, since without one every agent reads every
// row. A lost answer no longer names the agent that wrote, so the person alone gets that answer again.
func TestARepeatOfAnotherAgentOfThePerson(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{byTheDecoder, byHuma} {
		for _, judges := range []bool{true, false} {
			for _, lost := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, judged: %t, its answer lost: %t", reader, judges, lost), func(t *testing.T) {
					t.Parallel()
					served := newKeptRemarks(t, reader, routing.ReplaysEach, func(policy *routing.Policy, hooks *routing.Hooks) {
						policy.KeptAnswer = routing.KeptNoProject
						if judges {
							judgesRemarks(policy, hooks)
						}
					})
					served.exec(t, `insert into projects (key, name, default_assignee, visibility, owner) values ('HIDDEN', 'Hidden', 'bob', 'private', 'bob')`)
					writer := apitest.MintListingToken(t, served.server.Mux, "alice", "the writer", []string{"ACME"})
					another := apitest.MintListingToken(t, served.server.Mux, "alice", "another agent", []string{"ACME"})
					sendAs := func(token string) *httptest.ResponseRecorder {
						return served.sendWith(t.Context(), "Authorization", "Bearer "+token, strings.NewReader(`{"text":"first"}`))
					}
					var written keptRemark
					if first := sendAs(writer); json.Unmarshal(first.Body.Bytes(), &written) != nil || first.Code != http.StatusCreated {
						t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
					}
					code, status := apicode.AnswerNotKept, http.StatusCreated
					if lost {
						apitest.LoseAnswer(t, served.database, remarkKey)
						code, status = apicode.KeyCommitted, http.StatusConflict
					}
					refused := sendAs(another)
					if body := refused.Body.String(); refused.Code != status || !strings.Contains(body, `"code":"`+code.Name()+`"`) || strings.Contains(body, written.ID) {
						t.Errorf("the repeat of another agent: answered %d %s, want %d %s without the remark", refused.Code, body, status, code.Name())
					}
					if replays := served.replayed.Load(); replays != 0 {
						t.Errorf("the replay ran %d times for another agent, want none", replays)
					}
					want := keptRemark{ID: written.ID, Text: "first"}
					if lost {
						refusedAs(t, "the repeat of the writer", sendAs(writer), code)
					} else {
						repeatAnswered(t, "the repeat of the writer", sendAs(writer), http.StatusCreated, want, true)
					}
					repeatAnswered(t, "the repeat of the person", served.text(t.Context(), "first"), http.StatusCreated, want, !lost)
					served.wroteOnce(t, "after the repeats")
				})
			}
		}
	}
}

// TestTheJudgeRefusesAKeptAnswerWithNoPoint once the caller no longer sees the remark that it names. An
// operation that gives no judge refuses each such repeat.
func TestTheJudgeRefusesAKeptAnswerWithNoPoint(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{byTheDecoder, byHuma} {
		for _, judges := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, judged: %t", reader, judges), func(t *testing.T) {
				t.Parallel()
				var served *keptRemarks
				served = newKeptRemarks(t, reader, routing.ReplaysEach, func(_ *routing.Policy, hooks *routing.Hooks) {
					if !judges {
						return
					}
					hooks.AuthorizeStoredSuccess = func(ctx context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
						var names keptRemark
						if err := json.Unmarshal(stored, &names); err != nil {
							return nil, err
						}
						var hidden bool
						if err := served.database.Pool.QueryRow(ctx, `select text = 'hidden' from scratch_remarks where id = $1::uuid`, names.ID).Scan(&hidden); err != nil {
							return nil, err
						}
						if hidden {
							return nil, apicode.Refuse(apicode.NotFound, "no such remark")
						}
						return stored, nil
					}
				})
				served.keep = noPoint
				var written keptRemark
				if first := served.text(t.Context(), "first"); json.Unmarshal(first.Body.Bytes(), &written) != nil || first.Code != http.StatusCreated {
					t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
				}
				code := apicode.KeyCommitted
				if judges {
					code = apicode.NotFound
					repeatAnswered(t, "the repeat of a caller who sees the remark", served.text(t.Context(), "first"), http.StatusCreated,
						keptRemark{ID: written.ID, Text: "first", Advice: "say why", Aside: "for its writer"}, true)
				}
				served.exec(t, `update scratch_remarks set text = 'hidden'`)
				repeat := served.text(t.Context(), "first")
				refusedAs(t, "the repeat of a caller who no longer sees the remark", repeat, code)
				if body := repeat.Body.String(); strings.Contains(body, written.ID) || strings.Contains(body, "for its writer") {
					t.Errorf("the refusal of the repeat holds the remark: %s", body)
				}
				served.wroteOnce(t, "after the repeats")
			})
		}
	}
}

// TestAWriteThatResumesRunsAgainUntilItAnswers: the first request stopped after its point, so its repeat
// runs the handler, and a repeat after that is answered by the Recovery. A write whose point says that it
// finished does not run again.
func TestAWriteThatResumesRunsAgainUntilItAnswers(t *testing.T) {
	t.Parallel()
	resumes := func(policy *routing.Policy, _ *routing.Hooks) { policy.Resumes = true }
	for _, reader := range []string{byTheDecoder, byHuma} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			served := newKeptRemarks(t, reader, routing.ReplaysEach, resumes)
			served.keep = func(_ context.Context, bind func() error) error {
				if served.handled.Load() > 1 {
					return nil
				}
				return bind()
			}
			var written keptRemark
			if first := served.text(t.Context(), "first"); json.Unmarshal(first.Body.Bytes(), &written) != nil || first.Code != http.StatusCreated {
				t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
			}
			apitest.LoseAnswer(t, served.database, remarkKey)
			again := served.text(t.Context(), "first")
			if runs, replays := served.handled.Load(), served.replayed.Load(); again.Code != http.StatusCreated || runs != 2 || replays != 0 {
				t.Errorf("the repeat of the stopped write answered %d %s after %d runs and %d replays, want 201 after two runs and no replay", again.Code, again.Body, runs, replays)
			}
			repeatAnswered(t, "the repeat of the finished write", served.text(t.Context(), "first"), http.StatusCreated, keptRemark{ID: written.ID, Text: "first"}, true)
			if runs, replays := served.handled.Load(), served.replayed.Load(); runs != 2 || replays != 1 {
				t.Errorf("the handler ran %d times and the replay %d, want two and one", runs, replays)
			}
		})
	}
	t.Run("a finished write whose answer was lost", func(t *testing.T) {
		t.Parallel()
		for _, reader := range []string{byTheDecoder, byHuma} {
			served := newKeptRemarks(t, reader, routing.ReplaysEach, resumes)
			var written keptRemark
			if first := served.text(t.Context(), "first"); json.Unmarshal(first.Body.Bytes(), &written) != nil || first.Code != http.StatusCreated {
				t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
			}
			served.exec(t, `update request_keys set recovery = recovery || '{"finished": true}'`)
			apitest.LoseAnswer(t, served.database, remarkKey)
			repeatAnswered(t, reader+", the repeat", served.text(t.Context(), "first"), http.StatusCreated, keptRemark{ID: written.ID, Text: "first"}, false)
			served.wroteOnce(t, "after the repeat of a finished write")
			if replays := served.replayed.Load(); replays != 1 {
				t.Errorf("%s: the replay ran %d times, want once", reader, replays)
			}
		}
	})
	t.Run("a success with no point", func(t *testing.T) {
		t.Parallel()
		served := newKeptRemarks(t, byTheDecoder, routing.ReplaysEach, resumes)
		served.keep = noPoint
		served.text(t.Context(), "first")
		refusedAs(t, "the repeat", served.text(t.Context(), "first"), apicode.KeyCommitted)
		served.wroteOnce(t, "after the repeat")
	})
}

// TestARecoveryThatRefusesGetsThePointOfTheWrite, where the server read one.
func TestARecoveryThatRefusesGetsThePointOfTheWrite(t *testing.T) {
	t.Parallel()
	type refusedRemark struct {
		Code  string          `json:"code"`
		Error string          `json:"error"`
		Point json.RawMessage `json:"point"`
	}
	for _, reader := range []string{byTheDecoder, byHuma} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			served := newKeptRemarks(t, reader, routing.ReplaysEach, func(_ *routing.Policy, hooks *routing.Hooks) {
				hooks.Recovery.Refuse = func(w http.ResponseWriter, r *http.Request, refusal error, point json.RawMessage) {
					refused, ok := errors.AsType[*apicode.Refused](refusal)
					if !ok {
						t.Errorf("the key was refused with %v, want a refusal with a code", refusal)
						return
					}
					core.WriteBody(w, r, refused.Code, 0, func(name string) any {
						return refusedRemark{Code: name, Error: refusal.Error(), Point: point}
					})
				}
			})
			served.later = []string{"advice"}
			var during *httptest.ResponseRecorder
			served.committed = func() { during = served.text(t.Context(), "first") }
			var written keptRemark
			if first := served.text(t.Context(), "first"); json.Unmarshal(first.Body.Bytes(), &written) != nil || first.Code != http.StatusCreated {
				t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
			}
			another := served.text(t.Context(), "another")
			served.exec(t, `delete from scratch_remarks`)
			for _, refused := range []struct {
				name     string
				response *httptest.ResponseRecorder
				code     apicode.Code
				pointed  bool
			}{
				{"a repeat while the first request runs", during, apicode.KeyInFlight, true},
				{"another remark under the key", another, apicode.KeyReused, false},
				{"a repeat that the Recovery refuses", served.text(t.Context(), "first"), apicode.NotFound, true},
			} {
				refusedAs(t, refused.name, refused.response, refused.code)
				var point core.DefinitionRecovery
				var got refusedRemark
				if err := json.Unmarshal(refused.response.Body.Bytes(), &got); err != nil {
					t.Errorf("%s: read %s: %v", refused.name, refused.response.Body, err)
				} else if err := json.Unmarshal(got.Point, &point); err != nil || (point.DefinitionID == written.ID) != refused.pointed {
					t.Errorf("%s: refused with the point %s (%v), want the point of %s: %t", refused.name, got.Point, err, written.ID, refused.pointed)
				}
			}
		})
	}
}

// TestARequestThatHumaRefusesReachesNoReplay: it wrote nothing, so a repeat of it finds no point.
func TestARequestThatHumaRefusesReachesNoReplay(t *testing.T) {
	t.Parallel()
	served := newKeptRemarks(t, byHuma, routing.ReplaysEach)
	refused := context.WithValue(t.Context(), refusedByHuma{}, true)
	for range 2 {
		refusedAs(t, "a request that Huma refuses", served.text(refused, "first"), apicode.CapExceeded)
	}
	if handled, replayed := served.handled.Load(), served.replayed.Load(); handled != 0 || replayed != 0 {
		t.Errorf("the refused requests ran the handler %d times and the replay %d times, want none", handled, replayed)
	}
}

// TestACommittedWriteIsNotReadAgain: a build that refuses what an earlier one accepted still answers the
// repeat of a write that stands, since Huma does not read the repeat.
func TestACommittedWriteIsNotReadAgain(t *testing.T) {
	t.Parallel()
	served := newKeptRemarks(t, byHuma, routing.ReplaysLost)
	served.text(t.Context(), "first")
	apitest.LoseAnswer(t, served.database, remarkKey)
	if repeat := served.text(context.WithValue(t.Context(), refusedByHuma{}, true), "first"); repeat.Code != http.StatusCreated || served.replayed.Load() != 1 {
		t.Errorf("the repeat answered %d %s after %d replays, want the remark after one", repeat.Code, repeat.Body, served.replayed.Load())
	}
	served.wroteOnce(t, "after the repeat")
}

// TestAPointThatCannotBeReadRunsNothing: the repeat is a fault of the server, and not a write of its own.
func TestAPointThatCannotBeReadRunsNothing(t *testing.T) {
	t.Parallel()
	served := newKeptRemarks(t, byTheDecoder, routing.ReplaysLost)
	served.text(t.Context(), "first")
	apitest.LoseAnswer(t, served.database, remarkKey)
	served.exec(t, `update request_keys set recovery = '{"definition_id": 7}'`)
	refusedAs(t, "the repeat", served.text(t.Context(), "first"), apicode.InternalError)
	if runs := served.replayed.Load(); runs != 0 {
		t.Errorf("the replay ran %d times, want none", runs)
	}
	served.wroteOnce(t, "after the repeat")
}

type heldBody struct {
	io.Reader
	reading, goOn chan struct{}
}

func (body *heldBody) Read(into []byte) (int, error) {
	if body.reading != nil {
		close(body.reading)
		<-body.goOn
		body.reading = nil
	}
	return body.Reader.Read(into)
}

// TestARepeatSentDuringTheFirstRequestReachesTheReplay: the first request answers between the start of the
// repeat's body and its end.
func TestARepeatSentDuringTheFirstRequestReachesTheReplay(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{byTheDecoder, byHuma} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			served := newKeptRemarks(t, reader, routing.ReplaysEach)
			written, finish := make(chan struct{}), make(chan struct{})
			served.committed = func() { close(written); <-finish }
			first, repeat := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
			go func() { first <- served.text(t.Context(), "first") }()
			select {
			case <-written:
			case early := <-first:
				t.Fatalf("the first request answered %d %s before it wrote", early.Code, early.Body)
			}
			body := &heldBody{Reader: strings.NewReader(`{"text":"first"}`), reading: make(chan struct{}), goOn: make(chan struct{})}
			reading := body.reading
			go func() { repeat <- served.send(t.Context(), body) }()
			select {
			case <-reading:
			case early := <-repeat:
				close(finish)
				t.Fatalf("the repeat answered %d %s before its body was read", early.Code, early.Body)
			}
			close(finish)
			answered := <-first
			close(body.goOn)
			var remark keptRemark
			if err := json.Unmarshal(answered.Body.Bytes(), &remark); err != nil || answered.Code != http.StatusCreated {
				t.Fatalf("the first request answered %d %s, want 201", answered.Code, answered.Body)
			}
			repeatAnswered(t, "the repeat", <-repeat, http.StatusCreated, keptRemark{ID: remark.ID, Text: "first"}, true)
			served.wroteOnce(t, "after the repeat")
		})
	}
}
