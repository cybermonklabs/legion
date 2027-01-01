//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
		requests = append(requests, waitedRequest{version + ": a page of history", http.MethodGet, agent + "/stream/history?before=cursor", "", vaultWords, nil})
		for turn, content := range map[string]string{"refused": vaultWords, "stopped": message, "unreadable": `"unreadable"`, "unanswered": `"timeout"`} {
			requests = append(requests, waitedRequest{version + ": a stop, " + turn, http.MethodPost, agent + "/interrupts", turn, content, nil})
		}
	}
	for value, content := range map[string]string{"refused": vaultWords, "unanswered": `"timeout"`} {
		requests = append(requests, waitedRequest{what: "a change of the model, " + value, method: http.MethodPatch, path: "/api/v2/agents/%s", content: content, body: map[string]any{"model": value}})
	}
	for turn, content := range map[string]string{"refused": vaultWords, "unanswered": `"timeout"`} {
		requests = append(requests, waitedRequest{what: "a take back, " + turn, method: http.MethodPatch, path: "/api/v2/agents/%s", content: content, body: map[string]any{"take_back_turn": turn, "seq": 1}})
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
		}
		return agentstream.Frame(fmt.Sprintf(`{"v":1,"outcome":"cannot_stop","reason":%q}`, vaultWords)), nil
	}
	rig.source.set = func(value string) error {
		wait()
		if value == "unanswered" {
			return agentstream.ErrNoAnswer
		}
		return &agentstream.Refused{Reason: vaultWords}
	}
	rig.source.takeBack = func(turn string) ([]string, error) {
		wait()
		if turn == "unanswered" {
			return nil, agentstream.ErrNoAnswer
		}
		return nil, &agentstream.Refused{Reason: vaultWords}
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
	rig.source.history, rig.source.interrupt, rig.source.set, rig.source.takeBack = history, nil, nil, nil
	return answers
}

func (rig *privacyRig) seedWithdrawable(t *testing.T, agent, login string) string {
	t.Helper()
	message := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a message to the agent", `
		insert into messages (id, author, body, target)
		values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'hello', 'session:' || $3::text)`, message, login, agent)
	apitest.SeedExec(t, rig.Database, "a taken attempt of the message", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', $2, 'sent')`, message, agent)
	return message
}

func TestAnAgentsAnswerReachesOnlyACallerWhoStillSeesTheAgent(t *testing.T) {
	t.Parallel()
	hideAgent := func(t *testing.T, rig *privacyRig) { apitest.SeedSession(t, rig.Database, openAgent, "VAULT") }
	hideVault := func(t *testing.T, rig *privacyRig) {
		rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.hideVault(t) })
	}
	for _, tc := range []struct {
		name, login, agent string
		public, keeps      bool
		change             func(*testing.T, *privacyRig)
	}{
		{name: "the caller is taken off the project", login: bob, agent: vaultAgent,
			change: func(t *testing.T, rig *privacyRig) { rig.unlist(t, access.PrincipalPerson, bob) }},
		{name: "the agent begins to work on a hidden project", login: carol, agent: openAgent, change: hideAgent},
		{name: "the agent begins to work on a project of the caller", login: bob, agent: openAgent, keeps: true, change: hideAgent},
		{name: "the agent's project becomes the first private one", login: carol, agent: vaultAgent, public: true, change: hideVault},
		{name: "the agent's project becomes the first private one and lists the caller", login: bob, agent: vaultAgent, public: true, keeps: true, change: hideVault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPublicRigAt(t, nil, false, clocktest.New(time.Now()))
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
				select count(*) from message_deliveries where message_id = $1 and withdrawn_at is not null`, message).Scan(&withdrawn); err != nil || withdrawn != 1 {
				t.Errorf("%d attempts are recorded as withdrawn, %v, want the one that the stop took back", withdrawn, err)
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
