//go:build testhooks

package rest_test

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type sideQuestionRig struct {
	*testserver.RewriteRig
	clock     *clocktest.Fake
	start     time.Time
	publisher *apitest.EnvoyPublisher
	logs      *logtest.Recorder
	tries     atomic.Int64
}

func newSideQuestionRig(t *testing.T, resolve func(try int64, request listenerwire.SendsResolveRequest) (string, error)) *sideQuestionRig {
	t.Helper()
	start := time.Now().Truncate(time.Second)
	rig := &sideQuestionRig{clock: clocktest.New(start), start: start, publisher: &apitest.EnvoyPublisher{}, logs: &logtest.Recorder{}}
	sessions := &apitest.EnvoySessions{
		Found: func(session string) (listenerwire.ResolvedSession, error) {
			return listenerwire.ResolvedSession{SessionID: session, State: listenerwire.ResolvedLive, Capabilities: []string{"btw"}}, nil
		},
		Resolved: func(request listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error) {
			outcome, err := resolve(rig.tries.Add(1), request)
			return listenerwire.SendsResolveAnswer{Outcome: outcome}, err
		},
	}
	rig.RewriteRig = testserver.NewRewriteRigWith(t, []string{"btw"}, apitest.RewriteRigOptions{
		Clock: rig.clock, Logger: slog.New(rig.logs), EnvoyDirectory: testserver.Direct(sessions, rig.publisher, nil),
	})
	return rig
}

func (rig *sideQuestionRig) ask() string {
	return rig.Ask(apitest.RewriteQuestion + " The store holds it.")
}

func (rig *sideQuestionRig) define(t *testing.T, ask string) string {
	t.Helper()
	defined := rig.Define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	if defined.State != graphkit.DefinitionDefinedForTest {
		t.Fatalf("the definition ended %+v, want it defined whatever its question came to", defined)
	}
	return defined.ID
}

func (rig *sideQuestionRig) moveTo(t *testing.T, after time.Duration) {
	t.Helper()
	rig.clock.AwaitArmedAt(t, "the wait before the question's next try", rig.start.Add(after))
	rig.clock.Set(rig.start.Add(after))
}

func (rig *sideQuestionRig) firstTry() string { return slog.TimeValue(rig.start).String() }

func (rig *sideQuestionRig) ends() [][2]string {
	var ends [][2]string
	for _, record := range rig.logs.Records() {
		if record.Message != "dispatch: a definition's side question was never sent" {
			continue
		}
		var end [2]string
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "reason":
				end[0] = attr.Value.String()
			case "first_try":
				end[1] = attr.Value.String()
			}
			return true
		})
		ends = append(ends, end)
	}
	return ends
}

func (rig *sideQuestionRig) requireEnd(t *testing.T, id string, want ...[2]string) {
	t.Helper()
	testwait.Until(t, "the question to be cleared", func() (apitest.StoredSideQuestion, bool) {
		stored := rig.StoredSideQuestion(id)
		return stored, stored.Cleared() && !stored.Owed
	})
	testwait.Until(t, "the line of its end", func() ([][2]string, bool) { return rig.ends(), len(rig.ends()) >= len(want) })
	if ends := rig.ends(); !slices.Equal(ends, want) {
		t.Errorf("the question's end was told as %v, want %v", ends, want)
	}
	if stored := rig.publisher.Stored(); len(stored) != 0 {
		t.Errorf("the stream stored %+v, want no question", stored)
	}
}

var errEnvoyAway = &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}

func TestAWaitingSideQuestionIsSentAgain(t *testing.T) {
	t.Parallel()
	rig := newSideQuestionRig(t, func(try int64, _ listenerwire.SendsResolveRequest) (string, error) {
		if try < 3 {
			return "", errEnvoyAway
		}
		return listenerwire.DispatchOutcomeConnected, nil
	})
	id := rig.define(t, rig.ask())
	if agent := rig.AgentOf(id); agent.State != graphkit.DefinitionAgentWaitingForTest || rig.tries.Load() != 1 {
		t.Fatalf("after %d tries the finished definition's agent is %+v, want it to wait after one", rig.tries.Load(), agent)
	}

	rig.moveTo(t, time.Second)
	testwait.Until(t, "the second try to give the question back", func() (apitest.StoredSideQuestion, bool) {
		stored := rig.StoredSideQuestion(id)
		return stored, stored.Owed && rig.tries.Load() == 2
	})
	if _, err := rig.Database.Pool.Exec(t.Context(), `update definitions set question_owed = false, side_question_claimed_at = now() where id = $1::uuid`, id); err != nil {
		t.Fatalf("have another process hold the question: %v", err)
	}
	rig.moveTo(t, 3*time.Second)
	rig.clock.AwaitArmedAt(t, "the wait after the try that another process held", rig.start.Add(7*time.Second))
	if tries := rig.tries.Load(); tries != 2 {
		t.Fatalf("the question was sent %d times while another process held it, want 2", tries)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update definitions set question_owed = true, side_question_claimed_at = null where id = $1::uuid`, id); err != nil {
		t.Fatalf("have the other process give the question back: %v", err)
	}
	rig.moveTo(t, 7*time.Second)
	testwait.Until(t, "the question to be stored", func() (int, bool) { return len(rig.publisher.Stored()), len(rig.publisher.Stored()) == 1 })
	if stored := rig.publisher.Stored()[0]; stored.Subject != "notifications.dispatch.agent.RWD."+apitest.AskWriter {
		t.Errorf("the question is stored on %s, want the writer's subject for the definition's project", stored.Subject)
	}
	if agent, ends := rig.AgentOf(id), rig.ends(); agent.State != graphkit.DefinitionAgentWaitingForTest || len(ends) != 0 {
		t.Errorf("the sent question's agent is %+v and its end was told as %v, want it to wait for the answer", agent, ends)
	}
}

func TestASideQuestionThatNobodyTakesEndsOnceWithItsWait(t *testing.T) {
	t.Parallel()
	rig := newSideQuestionRig(t, func(int64, listenerwire.SendsResolveRequest) (string, error) { return "", errEnvoyAway })
	id := rig.define(t, rig.ask())
	rig.clock.AwaitArmedAt(t, "the wait before the second try", rig.start.Add(time.Second))
	rig.clock.Set(rig.start.Add(core.SideQuestionWaitForTest - time.Second))
	rig.clock.AwaitArmedAt(t, "the wait that outlives the question's", rig.start.Add(core.SideQuestionWaitForTest+time.Second))
	rig.clock.Set(rig.start.Add(core.SideQuestionWaitForTest))
	rig.requireEnd(t, id, [2]string{"its wait ended", rig.firstTry()})

	left := rig.define(t, rig.ask())
	rig.EndSideQuestionWait(left)
	rig.EndLifetime()
	if err := api.ServerSettleLapsedSideQuestionsForTest(rig.Served, t.Context()); err != nil {
		t.Fatalf("settle the question that a dead process left: %v", err)
	}
	rig.requireEnd(t, left, [2]string{"its wait ended", rig.firstTry()}, [2]string{"its wait ended", "not known"})
}

func TestASideQuestionWhoseWaitEndsDuringAClaimEndsWithIt(t *testing.T) {
	t.Parallel()
	rig := newSideQuestionRig(t, func(int64, listenerwire.SendsResolveRequest) (string, error) { return "", errEnvoyAway })
	id := rig.define(t, rig.ask())
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of the question: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	apitest.HoldRow(t, t.Context(), holder, `select from definitions where id = $1::uuid for update`, id)
	rig.moveTo(t, time.Second)
	storetest.WaitForLockWaiters(t, holder, 1)
	rig.clock.Set(rig.start.Add(core.SideQuestionWaitForTest))
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("let go of the question: %v", err)
	}
	rig.requireEnd(t, id, [2]string{"its wait ended", rig.firstTry()})
}

func TestAPrivateSideQuestionEndsForASessionWithoutTheProject(t *testing.T) {
	t.Parallel()
	rig := newSideQuestionRig(t, func(_ int64, request listenerwire.SendsResolveRequest) (string, error) {
		if request.Project == nil || *request.Project != "RWD" {
			return listenerwire.DispatchOutcomeConnected, nil
		}
		return listenerwire.DispatchOutcomeOutsideProjects, nil
	})
	ask := rig.ask()
	if _, err := rig.Database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'RWD'`); err != nil {
		t.Fatalf("make the project private: %v", err)
	}
	rig.requireEnd(t, rig.define(t, ask), [2]string{"outside_projects", rig.firstTry()})
	if tries := rig.tries.Load(); tries != 1 {
		t.Errorf("the refused question was tried %d times, want once", tries)
	}
}
