//go:build testhooks

package requests_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type handedRun struct {
	t    *testing.T
	rig  *testserver.KeyedRig
	run  int32
	w    http.ResponseWriter
	r    *http.Request
	sent map[string]int32
}

func newHandingRig(t *testing.T, handle func(handedRun)) *testserver.KeyedRig {
	t.Helper()
	var rig *testserver.KeyedRig
	rig = testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, _ testserver.RigWrite) {
		handle(handedRun{t: t, rig: rig, run: run, w: w, r: r, sent: map[string]int32{"run": run}})
	})
	return rig
}

func (h handedRun) written(ctx context.Context) pgx.Tx {
	h.t.Helper()
	tx, err := h.rig.Database.Pool.Begin(ctx)
	if err == nil {
		_, err = tx.Exec(ctx, `insert into keyed_rig_writes (run) values ($1)`, h.run)
	}
	if err != nil {
		h.t.Errorf("run %d writes: %v", h.run, err)
	}
	return tx
}

func (h handedRun) handOver(tx pgx.Tx) {
	h.t.Helper()
	if err := core.HandOver(h.w, h.r, tx, core.WriteAnswer{Status: http.StatusCreated, Body: h.sent}); err != nil {
		h.t.Errorf("run %d hands its answer over: %v", h.run, err)
	}
}

func (h handedRun) commit(tx pgx.Tx) {
	h.t.Helper()
	if err := tx.Commit(h.r.Context()); err != nil {
		h.t.Errorf("run %d commits: %v", h.run, err)
	}
}

func (h handedRun) answer() { core.WriteJSON(h.w, http.StatusCreated, h.sent) }

func (h handedRun) fail(err error) { api.ServerWriteHandlerErrorForTest(h.rig.Server, h.w, h.r, err) }

func reportTo(problems *[]string) func(string) bool {
	return func(problem string) bool {
		*problems = append(*problems, problem)
		return false
	}
}

func heldStatus(t *testing.T, rig *testserver.KeyedRig, key string) (status *int, committed bool) {
	t.Helper()
	err := rig.Database.Pool.QueryRow(context.Background(),
		`select status, committed_at is not null from request_keys where idempotency_key = $1`, key).Scan(&status, &committed)
	if err != nil {
		t.Fatalf("read the key %s: %v", key, err)
	}
	return status, committed
}

func requireFirstAnswer(t *testing.T, rig *testserver.KeyedRig, key, want string) {
	t.Helper()
	repeat := rig.Send(t, "a", nil, "alice", key)
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) || repeat.Body.String() != want ||
		repeat.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("the repeat answers %d %s replayed=%v %v, want the first answer %s", repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), repeat.Header(), want)
	}
}

func requireWrites(t *testing.T, rig *testserver.KeyedRig, want ...int32) {
	t.Helper()
	if writes := rig.Writes(t); !slices.Equal(writes, want) {
		t.Fatalf("the runs that stored a write are %v, want %v", writes, want)
	}
}

func TestARepeatGetsTheFirstAnswerOfAServerThatDiedAfterTheCommit(t *testing.T) {
	t.Parallel()
	died := make(chan struct{})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	rig := newHandingRig(t, func(h handedRun) {
		h.w.Header().Set("Location", "/item/1")
		tx := h.written(h.r.Context())
		h.handOver(tx)
		h.commit(tx)
		close(died)
		<-release
		h.answer()
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", nil, "alice", "died") }()
	testwait.Receive(t, "the handler to commit", died)

	requireFirstAnswer(t, rig, "died", "{\"run\":1}\n")
	if repeat := rig.Send(t, "a", nil, "alice", "died"); repeat.Header().Get("Location") != "/item/1" {
		t.Fatalf("the repeat's headers are %v, want the first answer's Location", repeat.Header())
	}
	requireWrites(t, rig, 1)
	releaseOnce()
	if first := apitest.AwaitResponse(t, answered); first.Code != http.StatusCreated || apitest.Replayed(first) || first.Body.String() != "{\"run\":1}\n" {
		t.Fatalf("the first request answers %d %s", first.Code, first.Body.String())
	}
	requireFirstAnswer(t, rig, "died", "{\"run\":1}\n")
}

func TestARollbackAfterTheHandOverLeavesNoAnswerUnderTheKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		after  func(handedRun)
		kept   bool
		writes []int32
	}{
		{"and nothing commits", func(h handedRun) {}, false, []int32{2}},
		{"and another transaction commits with nothing handed over", func(h handedRun) { h.commit(h.written(h.r.Context())) }, true, []int32{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newHandingRig(t, func(h handedRun) {
				tx := h.written(h.r.Context())
				h.handOver(tx)
				if h.run > 1 {
					h.commit(tx)
					h.answer()
					return
				}
				if err := tx.Rollback(h.r.Context()); err != nil {
					h.t.Errorf("roll back: %v", err)
				}
				tc.after(h)
				h.fail(errors.New("the write was given up"))
			})
			if first := rig.Send(t, "a", nil, "alice", "rolled-back"); first.Code != http.StatusInternalServerError {
				t.Fatalf("the first answer is %d %s, want the handler's 500", first.Code, first.Body.String())
			}
			if tc.kept {
				if status, committed := heldStatus(t, rig, "rolled-back"); status != nil || !committed {
					t.Fatalf("the key holds the answer %v, committed %v, want the mark alone", status, committed)
				}
			} else if again := rig.Send(t, "a", nil, "alice", "rolled-back"); again.Code != http.StatusCreated || apitest.Replayed(again) {
				t.Fatalf("the repeat answers %d %s replayed=%v, want a run of its own", again.Code, again.Body.String(), apitest.Replayed(again))
			}
			requireWrites(t, rig, tc.writes...)
		})
	}
}

func TestOnlyTheAttemptThatCommitsStoresItsAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		handsIn bool
		want    *int
	}{
		{"and the second attempt hands its own over", true, new(http.StatusCreated)},
		{"and the second attempt hands nothing over", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var atCommit *int
			rig := newHandingRig(t, func(h handedRun) {
				tx := h.written(h.r.Context())
				if h.run == 1 {
					if err := store.AttemptFrom(h.r.Context()).ArmConflict(store.ConflictFault{SQLState: "40001", Place: store.CommitConflict}); err != nil {
						h.t.Error(err)
					}
				}
				if h.run == 1 || tc.handsIn {
					h.handOver(tx)
				}
				if err := tx.Commit(h.r.Context()); err != nil {
					h.fail(err)
					return
				}
				atCommit, _ = heldStatus(h.t, h.rig, "conflicts")
				h.answer()
			})
			if first := rig.Send(t, "a", nil, "alice", "conflicts"); first.Code != http.StatusCreated || first.Body.String() != "{\"run\":2}\n" {
				t.Fatalf("the first answer is %d %s, want the second attempt's", first.Code, first.Body.String())
			}
			if (atCommit == nil) != (tc.want == nil) || atCommit != nil && *atCommit != *tc.want {
				t.Fatalf("the commit left the status %v under the key, want %v", atCommit, tc.want)
			}
			requireFirstAnswer(t, rig, "conflicts", "{\"run\":2}\n")
			requireWrites(t, rig, 2)
		})
	}
}

func TestAWriteAfterTheHandOverIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		write func(h handedRun, handed pgx.Tx) error
		want  error
		runs  []int32
	}{
		{"once the handed-over write committed", func(h handedRun, handed pgx.Tx) error {
			h.commit(handed)
			return h.written(h.r.Context()).Commit(h.r.Context())
		}, core.ErrWriteAfterAnswer, []int32{1}},
		{"while the handed-over write is open", func(h handedRun, handed pgx.Tx) error {
			beside := poolguard.ForConcurrentWorker(h.r.Context())
			err := h.written(beside).Commit(beside)
			h.commit(handed)
			return err
		}, core.ErrWriteAfterAnswer, []int32{1}},
		{"but not a record beside the request", func(h handedRun, handed pgx.Tx) error {
			h.commit(handed)
			aside := store.AsideFromRequest(h.r.Context())
			return h.written(aside).Commit(aside)
		}, nil, []int32{1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var problems []string
			rig := newHandingRig(t, func(h handedRun) {
				core.ReportBrokenHandOverForTest(h.r, reportTo(&problems))
				tx := h.written(h.r.Context())
				h.handOver(tx)
				if err := tc.write(h, tx); !errors.Is(err, tc.want) {
					h.t.Errorf("the later write ends with %v, want %v", err, tc.want)
				} else if err != nil {
					h.fail(err)
					return
				}
				h.answer()
			})
			if first := rig.Send(t, "a", nil, "alice", "writes-again"); first.Code != http.StatusCreated || first.Body.String() != "{\"run\":1}\n" {
				t.Fatalf("the first answer is %d %s, want the one handed over", first.Code, first.Body.String())
			}
			if refused := tc.want != nil; refused != (len(problems) == 1) {
				t.Fatalf("the broken rules of the request are %q, want one: %v", problems, refused)
			}
			requireFirstAnswer(t, rig, "writes-again", "{\"run\":1}\n")
			requireWrites(t, rig, tc.runs...)
		})
	}
}

func TestAHandlerThatFailsAfterItsCommitAnswersWhatItHandedOver(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(handedRun){
		"an error": func(h handedRun) { h.fail(errors.New("the work after the commit failed")) },
		"a panic":  func(handedRun) { panic("the work after the commit failed") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newHandingRig(t, func(h handedRun) {
				tx := h.written(h.r.Context())
				h.handOver(tx)
				h.commit(tx)
				fail(h)
			})
			if first := rig.Send(t, "a", nil, "alice", "failed-after"); first.Code != http.StatusCreated || first.Body.String() != "{\"run\":1}\n" || apitest.Replayed(first) {
				t.Fatalf("the first answer is %d %s, want the one the key holds", first.Code, first.Body.String())
			}
			requireFirstAnswer(t, rig, "failed-after", "{\"run\":1}\n")
			requireWrites(t, rig, 1)
		})
	}
}

func TestAnAnswerThatTheKeyMayNotKeepIsNotStoredInTheCommit(t *testing.T) {
	t.Parallel()
	rig := newHandingRig(t, func(h handedRun) {
		core.DropKeyedAnswer(h.r.Context())
		tx := h.written(h.r.Context())
		h.handOver(tx)
		h.commit(tx)
		if status, committed := heldStatus(h.t, h.rig, "dropped"); status != nil || !committed {
			h.t.Errorf("the commit left the answer %v, committed %v, want the mark alone", status, committed)
		}
		h.answer()
	})
	if first := rig.Send(t, "a", nil, "alice", "dropped"); first.Code != http.StatusCreated {
		t.Fatalf("the first answer is %d %s", first.Code, first.Body.String())
	}
}

type laterStep struct {
	name         string
	handed, live core.WriteAnswer
}

func laterSteps() []laterStep {
	return []laterStep{
		{
			"a member of its body",
			core.WriteAnswer{Status: http.StatusCreated, Body: map[string]any{"run": 1, "found": nil}, Later: []string{"found"}},
			core.WriteAnswer{Status: http.StatusCreated, Body: map[string]any{"run": 1, "found": []string{"a"}}},
		},
		{
			"how the write ended",
			core.WriteAnswer{Status: http.StatusConflict, Body: map[string]any{"error": "not confirmed", "code": "NOT_CONFIRMED"}, Later: []string{core.LaterAnswer}},
			core.WriteAnswer{Status: http.StatusCreated, Body: map[string]any{"run": 1}},
		},
	}
}

func encodedAnswer(t *testing.T, answer core.WriteAnswer) string {
	t.Helper()
	encoded, err := json.Marshal(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded) + "\n"
}

func TestARepeatDuringTheLastStepWaitsForTheFullAnswer(t *testing.T) {
	t.Parallel()
	for _, step := range laterSteps() {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			committed := make(chan struct{})
			release, releaseOnce := apitest.HeldUntilReleased(t)
			rig := newHandingRig(t, func(h handedRun) {
				tx := h.written(h.r.Context())
				if err := core.HandOver(h.w, h.r, tx, step.handed); err != nil {
					h.t.Errorf("hand over: %v", err)
				}
				h.commit(tx)
				close(committed)
				<-release
				core.WriteJSON(h.w, step.live.Status, step.live.Body)
			})
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.Send(t, "a", nil, "alice", "later") }()
			testwait.Receive(t, "the handler to commit", committed)

			if repeat := rig.Send(t, "a", nil, "alice", "later"); repeat.Code != http.StatusConflict ||
				apitest.DecodeBody[apitest.RefusedWrite](t, repeat).Code != contracts.IdempotencyKeyInFlight {
				t.Fatalf("a repeat during the last step answers %d %s, want that the key is in flight", repeat.Code, repeat.Body.String())
			}
			releaseOnce()
			want := encodedAnswer(t, step.live)
			if first := apitest.AwaitResponse(t, answered); first.Code != step.live.Status || first.Body.String() != want {
				t.Fatalf("the first answer is %d %s, want %s", first.Code, first.Body.String(), want)
			}
			requireFirstAnswer(t, rig, "later", want)
			requireWrites(t, rig, 1)
		})
	}
}

func TestARepeatGetsWhatTheCommitKnewOnceALastStepDied(t *testing.T) {
	t.Parallel()
	for _, step := range laterSteps() {
		for name, fail := range map[string]func(handedRun){
			"and its server died": func(h handedRun) { expireLease(h.t, h.rig, "lost-step") },
			"and it failed":       func(h handedRun) { h.fail(errors.New("the last step failed")) },
		} {
			t.Run(step.name+" "+name, func(t *testing.T) {
				t.Parallel()
				committed := make(chan struct{})
				release, releaseOnce := apitest.HeldUntilReleased(t)
				rig := newHandingRig(t, func(h handedRun) {
					tx := h.written(h.r.Context())
					if err := core.HandOver(h.w, h.r, tx, step.handed); err != nil {
						h.t.Errorf("hand over: %v", err)
					}
					h.commit(tx)
					fail(h)
					close(committed)
					if name == "and its server died" {
						<-release
						h.fail(errors.New("the server is gone"))
					}
				})
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- rig.Send(t, "a", nil, "alice", "lost-step") }()
				testwait.Receive(t, "the handler to commit", committed)
				want := encodedAnswer(t, step.handed)
				if name == "and it failed" {
					if first := apitest.AwaitResponse(t, answered); first.Code != step.handed.Status || first.Body.String() != want {
						t.Fatalf("the first answer is %d %s, want what the commit knew %s", first.Code, first.Body.String(), want)
					}
				}
				repeat := rig.Send(t, "a", nil, "alice", "lost-step")
				if repeat.Code != step.handed.Status || !apitest.Replayed(repeat) || repeat.Body.String() != want {
					t.Fatalf("the repeat answers %d %s replayed=%v, want what the commit knew %s", repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), want)
				}
				releaseOnce()
				requireWrites(t, rig, 1)
			})
		}
	}
}

func expireLease(t *testing.T, rig *testserver.KeyedRig, key string) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`update request_keys set leased_at = now() - interval '1 day' where idempotency_key = $1`, key); err != nil {
		t.Errorf("expire the lease of %s: %v", key, err)
	}
}

func TestACommitWithoutItsAnswerIsReported(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(handedRun, pgx.Tx) error{
		"with nothing under its key": func(handedRun, pgx.Tx) error { return nil },
		"with a recovery point of its route": func(h handedRun, tx pgx.Tx) error {
			return core.RecoveryHandle[core.CommentRecovery]{}.Bind(h.r.Context(), tx, core.CommentRecovery{CommentID: "1"})
		},
	} {
		for _, reported := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, reported %v", name, reported), func(t *testing.T) {
				t.Parallel()
				var problems []string
				rig := newHandingRig(t, func(h handedRun) {
					core.ReportBrokenHandOverForTest(h.r, func(problem string) bool {
						problems = append(problems, problem)
						return !reported
					})
					tx := h.written(h.r.Context())
					if err := leave(h, tx); err != nil {
						h.t.Error(err)
					}
					h.commit(tx)
					h.answer()
				})
				first := rig.Send(t, "a", nil, "alice", "no-answer")
				if !slices.Equal(problems, []string{core.CommitWithoutAnswer}) {
					t.Fatalf("the broken rules of the request are %q, want %q", problems, core.CommitWithoutAnswer)
				}
				if !reported {
					if first.Code != http.StatusInternalServerError {
						t.Fatalf("a test build answers %d %s, want a 500 that says what the commit left", first.Code, first.Body.String())
					}
					return
				}
				if first.Code != http.StatusCreated {
					t.Fatalf("the first answer is %d %s, want the handler's", first.Code, first.Body.String())
				}
				requireFirstAnswer(t, rig, "no-answer", "{\"run\":1}\n")
			})
		}
	}
}

func TestAnAnswerThatDiffersFromTheHandedOverOneIsNotGiven(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(handedRun){
		"in its status": func(h handedRun) { core.WriteJSON(h.w, http.StatusOK, h.sent) },
		"in its body":   func(h handedRun) { core.WriteJSON(h.w, http.StatusCreated, map[string]int{"run": 7}) },
		"in a header": func(h handedRun) {
			h.w.Header().Set("Location", "/item/7")
			h.answer()
		},
	} {
		for _, reported := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, reported %v", name, reported), func(t *testing.T) {
				t.Parallel()
				var problems []string
				rig := newHandingRig(t, func(h handedRun) {
					if reported {
						core.ReportBrokenHandOverForTest(h.r, reportTo(&problems))
					}
					tx := h.written(h.r.Context())
					h.handOver(tx)
					h.commit(tx)
					answer(h)
				})
				first := rig.Send(t, "a", nil, "alice", "differs")
				switch {
				case !reported && first.Code != http.StatusInternalServerError:
					t.Fatalf("a test build answers %d %s, want a 500 that names the difference", first.Code, first.Body.String())
				case reported && (first.Code != http.StatusCreated || first.Body.String() != "{\"run\":1}\n" || len(problems) != 1):
					t.Fatalf("the first answer is %d %s, problems %q, want the one that the key holds", first.Code, first.Body.String(), problems)
				}
				requireFirstAnswer(t, rig, "differs", "{\"run\":1}\n")
				requireWrites(t, rig, 1)
			})
		}
	}
}
