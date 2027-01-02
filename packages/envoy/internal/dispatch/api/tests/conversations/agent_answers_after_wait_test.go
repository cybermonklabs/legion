//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type waitedRequest struct {
	what, method, path, turn string
	content                  string
}

func (asked waitedRequest) of(t *testing.T, agent, login string) *http.Request {
	t.Helper()
	path := fmt.Sprintf(asked.path, agent)
	if asked.turn == "" {
		return apitest.NewDispatchRequest(t, asked.method, path, nil, login)
	}
	request := apitest.NewDispatchRequest(t, asked.method, path, map[string]any{"turn_id": asked.turn}, login)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return request
}

func waitedRequests(message string) []waitedRequest {
	var requests []waitedRequest
	for _, version := range []string{"/api/v1", "/api/v2"} {
		agent := version + "/agents/%s"
		requests = append(requests, waitedRequest{version + ": a page of history", http.MethodGet, agent + "/stream/history?before=cursor", "", vaultWords},
			waitedRequest{version + ": a page of history that gets no answer", http.MethodGet, agent + "/stream/history?before=unanswered", "", `"AGENT_HISTORY_NO_ANSWER"`})
		for turn, content := range map[string]string{"refused": vaultWords, "stopped": message, "unreadable": `"unreadable"`, "unanswered": `"timeout"`,
			"unheard": `"no_responder"`, "unsent": `"STREAM_UNAVAILABLE"`} {
			requests = append(requests, waitedRequest{version + ": a stop, " + turn, http.MethodPost, agent + "/interrupts", turn, content})
		}
	}
	return requests
}

func (rig *privacyRig) changeWhileTheAgentAnswers(t *testing.T, requests []waitedRequest, agent, login, message string, change func()) []*httptest.ResponseRecorder {
	t.Helper()
	arrived, changed := make(chan struct{}, len(requests)), make(chan struct{})
	release := sync.OnceFunc(func() { close(changed) })
	defer release()
	wait := func() {
		arrived <- struct{}{}
		<-changed
	}
	history := rig.source.history
	rig.source.history = func(ctx context.Context, session, before string) (agentstream.Frame, error) {
		wait()
		if before == "unanswered" {
			return nil, agentstream.ErrNoResponder
		}
		return history(ctx, session, before)
	}
	rig.source.interrupt = func(turn string) (agentstream.Frame, error) {
		wait()
		switch turn {
		case "stopped":
			return agentstream.Frame(fmt.Sprintf(`{"v":1,"outcome":"stopped","withdrawn":[%q]}`, message)), nil
		case "unreadable":
			return agentstream.Frame(`{}`), nil
		case "unanswered":
			return nil, agentstream.ErrNoAnswer
		case "unheard":
			return nil, agentstream.ErrNoResponder
		case "unsent":
			return nil, errors.New("the relay took no request")
		}
		return agentstream.Frame(fmt.Sprintf(`{"v":1,"outcome":"cannot_stop","reason":%q}`, vaultWords)), nil
	}
	answers := make([]*httptest.ResponseRecorder, len(requests))
	var served sync.WaitGroup
	for index, asked := range requests {
		request := asked.of(t, agent, login)
		answers[index] = httptest.NewRecorder()
		served.Go(func() { rig.Handler.ServeHTTP(answers[index], request) })
	}
	for range requests {
		testwait.Receive(t, "the next request that waits for the agent", arrived)
	}
	change()
	release()
	served.Wait()
	rig.source.history, rig.source.interrupt = history, nil
	return answers
}

func (rig *privacyRig) seedWithdrawable(t *testing.T, agent, login string) string {
	t.Helper()
	message := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a message to the agent", `
		insert into comments (id, direct_session_id, author, body)
		values ($1, $3, jsonb_build_object('kind', 'user', 'id', $2::text), 'hello')`, message, login, agent)
	apitest.SeedExec(t, rig.Database, "a taken attempt of the message", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:' || $2::text, 1, 'btw', $2, 'sent')`, message, agent)
	return message
}

func TestAnAgentsAnswerReachesOnlyACallerWhoStillSeesTheAgent(t *testing.T) {
	t.Parallel()
	hideAgent := func(t *testing.T, rig *privacyRig) { apitest.SeedSession(t, rig.Database, openAgent, "VAULT") }
	hideVault := func(t *testing.T, rig *privacyRig) {
		rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.hideVault(t) })
	}
	hideVaultUnheard := func(t *testing.T, rig *privacyRig) { rig.hideVault(t) }
	for _, tc := range []struct {
		name, login, agent     string
		public, keeps, unheard bool
		change                 func(*testing.T, *privacyRig)
	}{
		{name: "the caller is taken off the project", login: bob, agent: vaultAgent,
			change: func(t *testing.T, rig *privacyRig) { rig.unlist(t, access.PrincipalPerson, bob) }},
		{name: "the agent begins to work on a hidden project", login: carol, agent: openAgent, change: hideAgent},
		{name: "the agent begins to work on a project of the caller", login: bob, agent: openAgent, keeps: true, change: hideAgent},
		{name: "the agent's project becomes the first private one", login: carol, agent: vaultAgent, public: true, change: hideVault},
		{name: "the agent's project becomes the first private one and lists the caller", login: bob, agent: vaultAgent, public: true, keeps: true, change: hideVault},
		{name: "the same, before the server hears of it", login: carol, agent: vaultAgent, public: true, unheard: true, change: hideVaultUnheard},
		{name: "the same with the caller listed, before the server hears of it", login: bob, agent: vaultAgent, public: true, keeps: true, unheard: true, change: hideVaultUnheard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPublicRigAt(t, nil, tc.unheard, clocktest.New(time.Now()))
			rig.list(t, access.PrincipalPerson, bob)
			if !tc.public {
				rig.hideVault(t)
			}
			message := rig.seedWithdrawable(t, tc.agent, tc.login)
			requests := waitedRequests(message)
			answers := rig.changeWhileTheAgentAnswers(t, requests, tc.agent, tc.login, message, func() { tc.change(t, rig) })
			for index, asked := range requests {
				if tc.keeps {
					if !strings.Contains(answers[index].Body.String(), asked.content) {
						t.Errorf("%s answered %d %s, want one that holds %s", asked.what, answers[index].Code, answers[index].Body, asked.content)
					}
					continue
				}
				absent := httptest.NewRecorder()
				rig.Handler.ServeHTTP(absent, asked.of(t, absentAgent, "alice"))
				requireAnswersAsUnknown(t, asked.what, answers[index], absent)
			}
			var withdrawn int
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select count(*) from comment_deliveries where comment_id = $1 and withdrawn_at is not null`, message).Scan(&withdrawn); err != nil || withdrawn != 1 {
				t.Errorf("%d attempts are recorded as withdrawn, %v, want the one that the stop took back", withdrawn, err)
			}
		})
	}
}

type keyedStop struct {
	*privacyRig
	message, key string
}

func (stop keyedStop) request(t *testing.T) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/agents/"+vaultAgent+"/interrupts", map[string]any{"turn_id": "stopped"}, bob)
	request.Header.Set(contracts.IdempotencyKeyHeader, stop.key)
	return request
}

func (stop keyedStop) send(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	stop.Handler.ServeHTTP(answer, stop.request(t))
	return answer
}

func (stop keyedStop) requireWithdrawn(t *testing.T, want int64) {
	t.Helper()
	if withdrawn := apitest.CountRows(t, stop.Database, `
		select count(*) from comment_deliveries where comment_id = $1 and withdrawn_at is not null`, stop.message); withdrawn != want {
		t.Errorf("%d attempts are recorded as withdrawn, want %d", withdrawn, want)
	}
}

func stopThatWithdraws(t *testing.T, tracer pgx.QueryTracer, answer func(withdrawn agentstream.Frame) (agentstream.Frame, error)) keyedStop {
	t.Helper()
	rig := newPublicRigAt(t, tracer, false, clocktest.New(time.Now()))
	rig.list(t, access.PrincipalPerson, bob)
	stop := keyedStop{privacyRig: rig, message: rig.seedWithdrawable(t, vaultAgent, bob), key: uuid.NewString()}
	rig.source.interrupt = func(string) (agentstream.Frame, error) {
		return answer(agentstream.Frame(fmt.Sprintf(`{"v":1,"outcome":"stopped","withdrawn":[%q]}`, stop.message)))
	}
	return stop
}

func (stop keyedStop) loseTheAgentBehindALock(t *testing.T, arrive func()) {
	t.Helper()
	hold, err := storetest.SecondProcess(t, stop.Database).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(t.Context(), `select 1 from comments where id = $1 for update`, stop.message); err != nil {
		t.Fatal(err)
	}
	arrive()
	storetest.WaitForLockWaiters(t, hold, 1)
	stop.unlist(t, access.PrincipalPerson, bob)
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestAStopWhoseCallerLosesTheAgentKeepsItsRefusal(t *testing.T) {
	t.Parallel()
	for name, behindALock := range map[string]bool{"while the agent answers": false, "while the stop waits for its message": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			arrived, answers := make(chan struct{}, 1), make(chan struct{})
			stop := stopThatWithdraws(t, nil, func(withdrawn agentstream.Frame) (agentstream.Frame, error) {
				arrived <- struct{}{}
				<-answers
				return withdrawn, nil
			})
			stop.hideVault(t)
			first, request := httptest.NewRecorder(), stop.request(t)
			var served sync.WaitGroup
			served.Go(func() { stop.Handler.ServeHTTP(first, request) })
			testwait.Receive(t, "the stop to reach the agent", arrived)
			if behindALock {
				stop.loseTheAgentBehindALock(t, func() { close(answers) })
			} else {
				stop.unlist(t, access.PrincipalPerson, bob)
				close(answers)
			}
			served.Wait()
			if first.Code != http.StatusConflict || apitest.RefusalCode(first.Body.Bytes()) != apicode.AgentNoAnswer.Name() {
				t.Fatalf("the stop answers %d %s, want 409 %s", first.Code, first.Body, apicode.AgentNoAnswer.Name())
			}
			stop.requireWithdrawn(t, 1)
			stop.list(t, access.PrincipalPerson, bob)
			if again := stop.send(t); again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
				t.Errorf("once its caller sees the agent again, the repeat answers %d %s, want the first refusal %s", again.Code, again.Body, first.Body)
			}
		})
	}
}

func TestAStopWhoseSightCannotBeReadRecordsNothingUntilItsRepeat(t *testing.T) {
	t.Parallel()
	database := &brokenDatabase{}
	stop := stopThatWithdraws(t, database, func(withdrawn agentstream.Frame) (agentstream.Frame, error) {
		database.broken.Store(true)
		return withdrawn, nil
	})
	first := stop.send(t)
	database.broken.Store(false)
	if first.Code < http.StatusInternalServerError {
		t.Errorf("the stop answers %d %s, want an error", first.Code, first.Body)
	}
	stop.requireWithdrawn(t, 0)
	testserver.ExpectInterrupt(t, stop.send(t), "stopped", agentstream.Stopped, []string{stop.message}, "")
	stop.requireWithdrawn(t, 1)
}

func TestARepeatOfAStopWhoseCallerLosesTheAgentRecordsNothing(t *testing.T) {
	t.Parallel()
	database := &brokenDatabase{}
	stop := stopThatWithdraws(t, database, func(withdrawn agentstream.Frame) (agentstream.Frame, error) {
		database.broken.Store(true)
		return withdrawn, nil
	})
	stop.hideVault(t)
	first := stop.send(t)
	database.broken.Store(false)
	if first.Code < http.StatusInternalServerError {
		t.Fatalf("UNKNOWN: the stop answers %d %s, want an error that leaves its recovery point", first.Code, first.Body)
	}

	refused, request := httptest.NewRecorder(), stop.request(t)
	var served sync.WaitGroup
	stop.loseTheAgentBehindALock(t, func() { served.Go(func() { stop.Handler.ServeHTTP(refused, request) }) })
	served.Wait()
	if refused.Code != http.StatusConflict || apitest.RefusalCode(refused.Body.Bytes()) != apicode.AgentNoAnswer.Name() {
		t.Errorf("the repeat answers %d %s, want 409 %s", refused.Code, refused.Body, apicode.AgentNoAnswer.Name())
	}
	stop.requireWithdrawn(t, 0)

	stop.list(t, access.PrincipalPerson, bob)
	recorded := stop.send(t)
	testserver.ExpectInterrupt(t, recorded, "stopped", agentstream.Stopped, []string{stop.message}, "")
	stop.requireWithdrawn(t, 1)
	if again := stop.send(t); again.Code != recorded.Code || again.Body.String() != recorded.Body.String() {
		t.Errorf("the repeat after the withdrawals answers %d %s, want %s", again.Code, again.Body, recorded.Body)
	}
	if events := apitest.CountRows(t, stop.Database, `
		select count(*) from events where type = 'comment.withdrawn' and payload->>'comment_id' = $1`, stop.message); events != 1 {
		t.Errorf("the withdrawal has %d events, want 1", events)
	}
}

type lostSettlement struct{}

func (lostSettlement) TraceQueryStart(ctx context.Context, conn *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "update request_keys set charged_session") {
		_ = conn.Close(ctx)
	}
	return ctx
}

func (lostSettlement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestARefusedStopThatWithdrawsNothingIsAskedOnce(t *testing.T) {
	t.Parallel()
	for message, unknown := range map[string]bool{"an unknown message": true, "a message withdrawn before": false} {
		for server, dies := range map[string]bool{"a server that lives": false, "a server that dies before it settles the key": true} {
			t.Run(message+" on "+server, func(t *testing.T) {
				t.Parallel()
				var tracer pgx.QueryTracer
				if dies {
					tracer = lostSettlement{}
				}
				var stop keyedStop
				var asked atomic.Int32
				stop = stopThatWithdraws(t, tracer, func(withdrawn agentstream.Frame) (agentstream.Frame, error) {
					if asked.Add(1) > 1 {
						return agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`), nil
					}
					stop.unlist(t, access.PrincipalPerson, bob)
					if unknown {
						return agentstream.Frame(fmt.Sprintf(`{"v":1,"outcome":"stopped","withdrawn":[%q]}`, uuid.NewString())), nil
					}
					return withdrawn, nil
				})
				stop.hideVault(t)
				if !unknown {
					apitest.SeedExec(t, stop.Database, "an earlier stop withdrew the message",
						`update comment_deliveries set withdrawn_at = now() - interval '1 hour' where comment_id = $1`, stop.message)
				}

				first := stop.send(t)
				if first.Code != http.StatusConflict || apitest.RefusalCode(first.Body.Bytes()) != apicode.AgentNoAnswer.Name() {
					t.Fatalf("the stop answers %d %s, want 409 %s", first.Code, first.Body, apicode.AgentNoAnswer.Name())
				}
				want, body := first.Code, first.Body.String()
				if dies {
					if open := apitest.CountRows(t, stop.Database, `
						select count(*) from request_keys where idempotency_key = $1 and status is null and recovery ? 'withdrawn'`, stop.key); open != 1 {
						t.Fatalf("%d keys hold the stop's withdrawals and no answer, want 1", open)
					}
					apitest.LoseAnswerWithin(t, stop.Database, stop.key, 10*time.Minute)
					want, body = http.StatusOK, ""
				}
				stop.list(t, access.PrincipalPerson, bob)
				for _, repeat := range []string{"the repeat", "one more repeat"} {
					again := stop.send(t)
					if again.Code != want || body != "" && again.Body.String() != body {
						t.Errorf("%s answers %d %s, want %d %s", repeat, again.Code, again.Body, want, body)
					}
				}
				if requests := asked.Load(); requests != 1 {
					t.Errorf("the session got %d stop requests under one key, want 1", requests)
				}
			})
		}
	}
}

func withoutTheKeyNamedBack(answer *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	answer.Header().Del("Idempotency-Key")
	return answer
}

func TestAfterAnAgentsAnswerTheChecksOfTheCallerAreRepeated(t *testing.T) {
	t.Parallel()
	for name, unheard := range map[string]bool{"the server heard of the change": false, "before the server hears of it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPublicRigAt(t, nil, unheard, clocktest.New(time.Now()))
			message := rig.seedWithdrawable(t, openAgent, bob)
			requests := waitedRequests(message)
			change := func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, bob, model.MemberRestricted) }
			answers := rig.changeWhileTheAgentAnswers(t, requests, openAgent, bob, message, func() {
				if unheard {
					change(t, rig)
				} else {
					rig.changeAccess(t, change)
				}
			})
			for index, asked := range requests {
				next := httptest.NewRecorder()
				rig.Handler.ServeHTTP(next, asked.of(t, openAgent, bob))
				want := "RESTRICTED_MEMBER"
				if asked.method == http.MethodGet {
					want = "AGENT_HISTORY_NO_ANSWER"
				}
				if code, _ := testserver.RefusalOf(t, next); code != want {
					t.Fatalf("UNKNOWN: after the change %s answers %d %s, want %s", asked.what, next.Code, next.Body, want)
				}
				for _, difference := range apitest.AnswerDifferences(withoutTheKeyNamedBack(answers[index]), next, strings.NewReplacer()) {
					t.Errorf("%s, after the wait and by the next request: %s", asked.what, difference)
				}
			}
		})
	}
}

func TestAnAgentsAnswerWaitsForTheCallersAccessOnlyWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	for name, private := range map[string]bool{"every project is public": false, "a project is private": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := &brokenDatabase{}
			rig := newPublicRigAt(t, database, true, clocktest.New(time.Now()))
			rig.list(t, access.PrincipalPerson, bob)
			if private {
				rig.hideVault(t)
			}
			requests := slices.DeleteFunc(waitedRequests(""), func(asked waitedRequest) bool { return asked.content != vaultWords })
			answers := rig.changeWhileTheAgentAnswers(t, requests, vaultAgent, bob, "", func() { database.broken.Store(true) })
			database.broken.Store(false)
			for index, asked := range requests {
				answer := answers[index]
				if shows := strings.Contains(answer.Body.String(), vaultWords); shows == private || (answer.Code >= http.StatusInternalServerError) != private {
					t.Errorf("%s answered %d %s while the caller's access could not be read, want an error without the agent's words: %t",
						asked.what, answer.Code, answer.Body, private)
				}
			}
		})
	}
}

// The first read stands only while the server heard of no change, and each answer that stands on it leaves one line in the
// log, which names the route and nobody.
func TestEachAnswerThatStandsOnTheReadBeforeTheWaitIsLoggedOnce(t *testing.T) {
	t.Parallel()
	for name, heard := range map[string]bool{"the server heard of no change": false, "the server heard of a change": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database, logs := &brokenDatabase{}, new(logtest.Recorder)
			rig := newPublicRigWith(t, database, true, testserver.TestServerOptions{Clock: clocktest.New(time.Now()), Logger: slog.New(logs)})
			rig.list(t, access.PrincipalPerson, bob)
			requests := slices.DeleteFunc(waitedRequests(""), func(asked waitedRequest) bool { return asked.content != vaultWords })
			before := len(logs.Records())
			answers := rig.changeWhileTheAgentAnswers(t, requests, vaultAgent, bob, "", func() {
				database.broken.Store(true)
				if heard {
					api.ServerSocketAccessForTest(rig.Served).Invalidate()
				}
			})
			database.broken.Store(false)
			want := map[string]int{}
			for index, asked := range requests {
				if !heard {
					path, _, _ := strings.Cut(fmt.Sprintf(asked.path, "{session_id}"), "?")
					want[asked.method+" "+path] = 1
				}
				if shows := strings.Contains(answers[index].Body.String(), vaultWords); shows == heard || (answers[index].Code >= http.StatusInternalServerError) != heard {
					t.Errorf("%s answered %d %s, want an error: %t", asked.what, answers[index].Code, answers[index].Body, heard)
				}
			}
			stood := map[string]int{}
			for _, record := range logs.Records()[before:] {
				if !strings.Contains(record.Message, "the read before it stands") {
					continue
				}
				fields := apitest.RefusalRecordFields(record)
				stood[fields["operation"]]++
				for _, named := range []string{bob, vaultAgent, "VAULT"} {
					if line := fmt.Sprint(record.Message, fields); strings.Contains(line, named) {
						t.Errorf("the line names %s: %s", named, line)
					}
				}
			}
			if !maps.Equal(stood, want) {
				t.Errorf("the log says of these routes that their first read stands: %v, want %v", stood, want)
			}
		})
	}
}
