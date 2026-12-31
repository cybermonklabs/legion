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
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type waitedRequest struct {
	what, method, path, turn string
	content                  string
	body                     map[string]any
}

func (asked waitedRequest) of(t *testing.T, agent, login string) *http.Request {
	t.Helper()
	path := fmt.Sprintf(asked.path, agent)
	if asked.body != nil {
		request := apitest.NewDispatchRequest(t, asked.method, path, asked.body, login)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return request
	}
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
		requests = append(requests, waitedRequest{version + ": a page of history", http.MethodGet, agent + "/stream/history?before=cursor", "", vaultWords, nil},
			waitedRequest{version + ": a page of history that gets no answer", http.MethodGet, agent + "/stream/history?before=unanswered", "", `"AGENT_HISTORY_NO_ANSWER"`, nil})
		for turn, content := range map[string]string{"refused": vaultWords, "stopped": message, "unreadable": `"unreadable"`, "unanswered": `"timeout"`,
			"unheard": `"no_responder"`, "unsent": `"STREAM_UNAVAILABLE"`} {
			requests = append(requests, waitedRequest{version + ": a stop, " + turn, http.MethodPost, agent + "/interrupts", turn, content, nil})
		}
	}
	for value, content := range map[string]string{"refused": vaultWords, "unanswered": `"timeout"`, "unheard": `"no_responder"`, "unsent": `"STREAM_UNAVAILABLE"`} {
		requests = append(requests, waitedRequest{what: "a change of the model, " + value, method: http.MethodPatch, path: "/api/v2/agents/%s", content: content, body: map[string]any{"model": value}})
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
	rig.source.set = func(value string) error {
		wait()
		switch value {
		case "unanswered":
			return agentstream.ErrNoAnswer
		case "unheard":
			return agentstream.ErrNoResponder
		case "unsent":
			return errors.New("test transport is down")
		}
		return &agentstream.Refused{Reason: vaultWords}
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
	rig.source.history, rig.source.interrupt, rig.source.set = history, nil, nil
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
					if asked.body != nil {
						path += "/settings"
					}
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
