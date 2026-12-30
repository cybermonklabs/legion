package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPublicRecordedSessionAddsNoStatementWithoutATupleMark(t *testing.T) {
	t.Parallel()
	trace := &listReadStatements{}
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{tracer: trace})
	if response := rig.send(rig.whoami(t, "placed"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("record the busy session: %d %s", response.Code, response.Body.String())
	}
	read := func() []listReadStatement {
		t.Helper()
		request := rig.whoami(t, "placed")
		request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
		if response := rig.send(request, goOnStepping); response.Code != http.StatusOK {
			t.Fatalf("read the recorded session: %d %s", response.Code, response.Body.String())
		}
		return slices.DeleteFunc(trace.take(), func(statement listReadStatement) bool {
			return statement.sql == storetest.PoolPing || statement.sql == store.RecordDefaultStatementTimeoutQuery
		})
	}
	open := read()
	drainBusySession(t, rig.database, goOnStepping)
	closed := read()
	viewers, additional := 0, 0
	for _, statement := range closed {
		if statement.sql == access.VisibleProjectsSQL {
			viewers++
		}
		if strings.Contains(statement.sql, "session_tuple_marks") && statement.sql != access.VisibleProjectsSQL ||
			strings.Contains(statement.sql, accessrule.PrivacyRequiredSQL) {
			additional++
		}
	}
	if viewers != 1 || additional != 0 {
		t.Fatalf("the closed-mark public request made %d viewer reads and %d additional mark/privacy statements, want one and zero: %+v", viewers, additional, closed)
	}
	if len(open) != len(closed)+1 {
		t.Fatalf("the open-mark public request sent %d statements and the closed-mark request %d, want exactly one extra", len(open), len(closed))
	}
}

func TestARestrictedSessionSnapshotRestartsAfterItsTuplesFollow(t *testing.T) {
	t.Parallel()
	trace := &listReadStatements{}
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{tracer: trace})
	if response := rig.send(rig.whoami(t, "placed"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("record the busy session: %d %s", response.Code, response.Body.String())
	}
	rig.makePrivate(t, busySealedProject)
	caller := model.Actor{
		Kind: "session", ID: busySession, Owner: new(brokerTestPerson),
		Credential: &model.Credential{Session: busySession, Projects: []string{brokerTestProject}},
	}
	ctx := rig.served.requestContext(withRequestViewer(context.WithValue(t.Context(), countedRead{}, true), caller))
	steps := 0
	ctx = withBusySessionSteps(ctx, func(store.SessionTuplesState) error {
		steps++
		return nil
	})
	var tx pgx.Tx
	for {
		opened, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err == nil {
			tx = opened
			break
		}
		var refusal *apiError
		if !errors.As(err, &refusal) || refusal.code != apicode.TransactionTimeout {
			t.Fatal(err)
		}
	}
	defer tx.Rollback(context.Background())
	if steps == 0 {
		t.Fatal("the snapshot admitted a marked session without a committed step")
	}
	boundary := store.TransactionContext(tx)
	if boundary == nil || boundary.Err() != nil {
		t.Fatalf("the admitted snapshot's caller context ended with its gate: %v", boundary)
	}
	var old int
	if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select count(*) from graph_tuples
			where to_kind = 'session' and to_id = $1 and target_project_keys <> array[$2::text]`,
			busySession, brokerTestProject).Scan(&old)
	}); err != nil {
		t.Fatal(err)
	}
	if old != 0 {
		t.Fatalf("the admitted snapshot still reads %d tuples with old session keys, want none", old)
	}
	viewers, begins, rollbacks := 0, 0, 0
	for _, statement := range trace.take() {
		switch {
		case statement.sql == access.VisibleProjectsSQL:
			viewers++
		case strings.HasPrefix(statement.sql, "begin isolation level repeatable read"):
			begins++
		case statement.sql == "rollback":
			rollbacks++
		}
	}
	if viewers < 2 || begins != viewers || rollbacks == 0 {
		t.Fatalf("the gate made %d viewer reads, %d snapshot begins and %d rollbacks, want a resolve per snapshot and at least one restart", viewers, begins, rollbacks)
	}
	rig.wantMarked(t, busySession, false, "after the restarted snapshot")
}

func TestANamedBusySessionRetriesItsUnrememberedMarkBeforeContent(t *testing.T) {
	t.Parallel()
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{})
	token := mintPersonalToken(t, rig.handler, "alice", "named busy session", nil).Token
	if _, err := store.RecordSessionUse(t.Context(), storetest.SecondProcess(t, rig.database).Pool, store.SessionUse{
		Session: busySession, Person: "alice", Project: brokerTestProject, Projects: []string{brokerTestProject}, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t, busySealedProject)
	request := func() *http.Request {
		return brokerRequest(t, http.MethodPost, "/api/v1/issues/"+busyPlacedNotes+"/comments",
			map[string]any{"body": busyNote, "actor": model.Actor{Kind: "session", ID: busySession}}, "Bearer "+token, "")
	}
	var stopped store.SessionTuplesState
	refused := rig.send(request(), func(state store.SessionTuplesState) error {
		stopped = state
		return errBusySessionStepStopped
	})
	if refused.Code != http.StatusServiceUnavailable || gateRefusalOf(refused).Code != "TRANSACTION_TIMEOUT" || stopped.Done <= 0 {
		t.Fatalf("the named session stopped at %+v with %d %s, want committed progress and 503 TRANSACTION_TIMEOUT", stopped, refused.Code, refused.Body.String())
	}
	if rig.served.sessionRecords.recorded(store.SessionUse{Session: busySession, Person: "alice"}, nil) {
		t.Fatal("the refused named use was remembered while its mark remained")
	}
	if notes := rig.notesOn(t, busyPlacedNotes); notes != 0 {
		t.Fatalf("the refused named use wrote %d comments, want none", notes)
	}
	resumed := rig.sendUntilApplied(request, goOnStepping)
	if resumed.Code != http.StatusCreated {
		t.Fatalf("the resumed named use answered %d %s, want 201", resumed.Code, resumed.Body.String())
	}
	rig.wantMarked(t, busySession, false, "after the resumed named use")
	if !rig.served.sessionRecords.recorded(store.SessionUse{Session: busySession, Person: "alice"}, nil) {
		t.Fatal("the completed named use was not remembered")
	}
}

func TestAListenerReportOfABusySessionSettlesOnlyOnceItsTuplesFollow(t *testing.T) {
	t.Parallel()
	for _, restricted := range []bool{false, true} {
		t.Run(map[bool]string{false: "public", true: "restricted"}[restricted], func(t *testing.T) {
			t.Parallel()
			rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{})
			if restricted {
				rig.makePrivate(t, busySealedProject)
			}
			steps := 0
			report := func(ctx context.Context, observe func(store.SessionTuplesState) error) envoybus.SessionAccessAnswer {
				t.Helper()
				steps = 0
				answer, err := listenerSessionAccess(withBusySessionSteps(ctx, func(state store.SessionTuplesState) error {
					steps++
					return observe(state)
				}), rig.database, nil, envoybus.SessionAccessRequest{
					Session: busySession,
					Credential: &envoybus.SessionCredential{
						Person: brokerTestPerson, Projects: []string{brokerTestProject}, Broker: true, HeldTo: brokerTestProject,
						SessionUse: edgeFixtureSessionUse(busySession, envoybus.SessionCredential{Person: brokerTestPerson, Projects: []string{brokerTestProject}, Broker: true, HeldTo: brokerTestProject}),
					},
				}, nil)
				if err != nil || !answer.Allowed {
					t.Fatalf("report the busy session: %+v, %v", answer, err)
				}
				return answer
			}
			ended, end := context.WithCancel(testwait.Context(t))
			defer end()
			first := report(ended, func(store.SessionTuplesState) error {
				end()
				return nil
			})
			wantSessionUse(t, rig.database, busySession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
			if first.Settled || (steps != 0) != restricted {
				t.Fatalf("the first report settled=%t after %d steps, want false and a step only while restricted", first.Settled, steps)
			}
			rig.wantMarked(t, busySession, true, "after a report whose time ended")
			if !restricted {
				drainBusySession(t, rig.database, goOnStepping)
			}
			if later := report(testwait.Context(t), goOnStepping); !later.Settled || (steps != 0) != restricted {
				t.Fatalf("the later report settled=%t after %d steps, want true and steps only while restricted", later.Settled, steps)
			}
			rig.wantMarked(t, busySession, false, "after the settled report")
		})
	}
}
