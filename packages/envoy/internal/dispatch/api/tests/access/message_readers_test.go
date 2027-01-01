//go:build testhooks

package access_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheOriginsLayerAsksByTheReaderOfEachStatementOfAMessagesThread(t *testing.T) {
	t.Parallel()
	hook := &apitest.StatementHook{Request: "the read of the threads"}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Settle: time.Hour})
	apitest.SeedSnapshotReader(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	seedTheAgentOfTwoProjects(t, rig)
	issue, direct := seedTheAgentsMessages(t, rig), seedTheAgentInAnotherConversation(t, rig)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	rig.Handler = hook.On(rig.Handler)

	read := func(t *testing.T, when, path string) string {
		t.Helper()
		response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
		apitest.RequireTaken(t, when, response, http.StatusOK)
		body := response.Body.String()
		if !strings.Contains(body, "The quay is dry.") {
			t.Fatalf("%s: the answer does not hold what the agent wrote: %.1500s", when, body)
		}
		return body
	}
	const blocks = "quoted_visibility as materialized"
	for _, statement := range []struct {
		name, path, sql string
		blockLeftOut    bool
	}{
		{"the attempts of the messages", issue, "from message_deliveries where message_id = any($1::uuid[]) order by", false},
		{"the replies", issue, conversations.MessageReplyChainsQueryForTest, false},
		{"the blocks that the replies name", issue, blocks, false},
		{"the block of a message that the reader may not read", direct, blocks, true},
	} {
		t.Run(statement.name, func(t *testing.T) {
			const namedBlock = `"reply_block":{`
			if whole := read(t, "while the reader sees both projects", statement.path); !strings.Contains(whole, readersPlace) || !strings.Contains(whole, namedBlock) {
				t.Fatalf("the answer to a reader who sees both projects does not hold %q and the block: %.1500s", readersPlace, whole)
			}
			sent := 0
			hook.SQL = statement.sql
			hook.Before = func() {
				sent++
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
			}
			hook.After = func() {
				apitest.AccessWrite(t, rig.Database, "open the project again", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPublic,
						model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
					return err
				})
			}
			cut := read(t, "with the project private for the length of the statement", statement.path)
			hook.Before, hook.After = nil, nil
			if sent == 0 {
				t.Fatal("the read sent no such statement")
			}
			if strings.Contains(cut, readersPlace) {
				t.Errorf("the answer holds %q: %.1500s", readersPlace, cut)
			}
			if leftOut := !strings.Contains(cut, namedBlock); leftOut != statement.blockLeftOut {
				t.Errorf("the answer leaves the block out: %t, want %t: %.1500s", leftOut, statement.blockLeftOut, cut)
			}
		})
	}
}

func TestTheReasonOfAFailedRetryGoesByTheReaderWhoAsksForTheAttempts(t *testing.T) {
	t.Parallel()
	hook := &apitest.StatementHook{Request: "the retry of the message"}
	var message, toRole string
	w := newReasonWorld(t, hook, func(w *reasonWorld) {
		message, toRole = w.addressed(t, apitest.SightHiddenSession), w.failedRoleMessage(t)
		apitest.SeedExec(t, w.Rig.Database, "fail the message to retry", `update message_deliveries set state = 'failed' where message_id = $1::uuid`, message)
	})
	become := func(project, visibility string) func() {
		return func() {
			apitest.AccessWrite(t, w.Rig.Database, "make the project "+project+" "+visibility, func(tx pgx.Tx) error {
				_, _, err := access.SetVisibility(t.Context(), tx, w.Rig.Deps.Events, project, visibility,
					model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
				return err
			})
		}
	}
	open := become(apitest.SightHidden, model.ProjectPublic)
	open()
	become(testserver.SeedProject(t, w.Rig, "SHUT", "Shut").Key, model.ProjectPrivate)()
	w.Rig.Handler = hook.On(w.Rig.Handler)
	rows := &reasonRows{reasonWorld: w}
	rows.retry("POST /api/v2/messages/{id}/deliveries", message, apitest.SightHiddenSession, reasonsOnRetriedMessage, w.outsider)
	rows.retry("POST /api/v2/messages/{id}/deliveries", toRole, "", reasonsOnRetriedRoleMessage, w.outsider)
	for index, to := range []string{"the project's agent", "the project's role"} {
		retry := rows.rows[index]
		requireReasons(t, "the retry to "+to+" while the reader sees the project", retry.answer(t, w.outsider), retry.reasons(true))

		sent := 0
		hook.SQL = "from message_deliveries where message_id = any($1::uuid[]) and attempt = $3"
		hook.Before = func() {
			sent++
			become(apitest.SightHidden, model.ProjectPrivate)()
		}
		hook.After = open
		requireReasons(t, "the retry to "+to+" with the project private for the length of the statement", retry.answer(t, w.outsider), retry.reasons(false))
		if sent == 0 {
			t.Fatalf("the retry to %s sent no such statement", to)
		}
		hook.Before, hook.After = nil, nil
	}
}

func seedTheAgentsMessages(t *testing.T, rig *testserver.PrivateProjectRig) string {
	t.Helper()
	agent := map[string]any{"kind": "session", "id": agentOfBoth,
		"origin": map[string]any{"session_title": originTitles[agentOfBoth], "cwd": readersPlace, "machine": "foundry-machine"}}
	messages := "/api/v1/issues/" + rig.Issue(t, apitest.BrokerTestProject, "Open the quay", nil) + "/messages"
	root := testserver.CreatedID(t, rig.Send(t, agentOfBoth, http.MethodPost, messages, map[string]any{"body": "The quay is dry.", "actor": agent}))
	reply := testserver.CreatedID(t, rig.Send(t, agentOfBoth, http.MethodPost, messages,
		map[string]any{"body": "The left one is shorter.", "in_reply_to": root, "in_reply_to_block": "b1", "actor": agent}))
	apitest.SeedExec(t, rig.Database, "an attempt of each message", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		select unnest($1::uuid[]), 1, 'btw', $2, 'sent'`, []string{root, reply}, agentOfBoth)
	return strings.Replace(messages, "/api/v1/", "/api/v2/", 1)
}

func seedTheAgentInAnotherConversation(t *testing.T, rig *testserver.PrivateProjectRig) string {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "the project that the other agent worked in",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, agentOfOpen, apitest.BrokerTestProject)
	token, answerer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt), "the answer of "+agentOfBoth
	token.Session, token.Person = agentOfBoth, apitest.ListedPerson
	rig.Broker.Says(answerer, token)
	messages := "/api/v1/agents/" + agentOfOpen + "/messages"
	post := func(request *http.Request) string {
		t.Helper()
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return testserver.CreatedID(t, rig.Serve(request))
	}
	asReader := func(body map[string]any) string {
		t.Helper()
		return post(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, messages, body, "", ""), apitest.SnapshotReader))
	}
	root := asReader(map[string]any{"body": "Is it dry?", "delivery": "btw"})
	answer := post(rig.Caller.Presenting(t, http.MethodPost, messages, answerer,
		map[string]any{"body": "The quay is dry.", "delivery": "btw", "in_reply_to": root}))
	asReader(map[string]any{"body": "Since when?", "delivery": "btw", "in_reply_to": answer, "in_reply_to_block": "b1"})
	apitest.SeedExec(t, rig.Database, "where the agent of both projects wrote", `
		update messages set author = jsonb_set(author, '{origin}', jsonb_build_object('session_title', $2::text, 'cwd', $3::text)) where id = $1::uuid`,
		answer, originTitles[agentOfBoth], readersPlace)
	return "/api/v2/messages/" + root
}
