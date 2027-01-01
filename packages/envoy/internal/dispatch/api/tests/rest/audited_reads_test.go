//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

type auditedRead struct {
	name       string
	query      string
	relation   string
	index      string
	parameters []string
	literals   []string
}

var auditedReads = []auditedRead{
	{
		name:       "an issue's asks, every state",
		query:      testserver.AskStatement(asks.OfIssue("TEST-1", asks.StateAll, nil)),
		relation:   "asks",
		index:      "asks_issue_key",
		parameters: []string{"text", "jsonb"},
		literals:   []string{"'TEST-1'", "null"},
	},
	{
		name:       "an issue's root messages",
		query:      conversations.ListIssueRootMessagesQueryForTest,
		relation:   "messages",
		index:      "messages_issue_roots",
		parameters: []string{"text"},
		literals:   []string{"'TEST-1'"},
	},
	{
		name:       "a document's open asks",
		query:      testserver.AskStatement(asks.OfDocument("00000000-0000-4000-8000-00000000000a", asks.StateOpen, nil)),
		relation:   "asks",
		index:      "asks_artifact_id",
		parameters: []string{"uuid", "text", "jsonb"},
		literals:   []string{"'00000000-0000-4000-8000-00000000000a'", "'open'", "null"},
	},
	{
		name:       "an issue's comment thread page",
		query:      conversationkit.CommentThreadPageQueryForTest,
		relation:   "comments",
		index:      "comments_issue_created",
		parameters: []string{"text", "text", "timestamptz", "uuid", "integer", "timestamptz", "uuid", "integer", "text", "text", "text"},
		literals:   []string{"'TEST-1'", "''", "null", "null", "20", "null", "null", "0", "''", "'in'", "'legion-daemon:TEST'"},
	},
	{
		name:       "an issue's message thread page",
		query:      conversations.MessageThreadPageQueryForTest,
		relation:   "messages",
		index:      "messages_issue_roots",
		parameters: []string{"text", "text", "timestamptz", "uuid", "integer", "timestamptz", "uuid", "integer", "text", "text"},
		literals:   []string{"'TEST-1'", "''", "null", "null", "20", "null", "null", "0", "'in'", "'legion-daemon:TEST'"},
	},
	{
		name:       "an issue's ask thread page, every state",
		query:      asks.ThreadPageStatements[asks.StateAll],
		relation:   "asks",
		index:      "asks_issue_key",
		parameters: []string{"text", "text", "timestamptz", "uuid", "integer", "timestamptz", "uuid", "integer"},
		literals:   []string{"'TEST-1'", "''", "null", "null", "20", "null", "null", "0"},
	},
	{
		name:       "an issue's open ask thread page",
		query:      asks.ThreadPageStatements[asks.StateOpen],
		relation:   "asks",
		index:      "asks_issue_key",
		parameters: []string{"text", "text", "timestamptz", "uuid", "integer", "timestamptz", "uuid", "integer"},
		literals:   []string{"'TEST-1'", "''", "null", "null", "20", "null", "null", "0"},
	},
}

// If this test fails because it is brittle, delete it.
func TestTheAuditedReadsSearchTheirIndex(t *testing.T) {
	t.Parallel()
	database := newAuditedReadFixture(t)
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	firstKeys := explaintest.NewIndexKeys(database.Pool)
	for number, read := range auditedReads {
		t.Run(read.name, func(t *testing.T) {
			plan := explaintest.GenericPlan(t, ctx, connection, fmt.Sprintf("audited_read_%d", number),
				read.query, read.parameters, read.literals,
				"set local enable_seqscan = off")
			if explaintest.SeqScansRelation(t, plan, read.relation) {
				t.Fatalf("%s scans %s sequentially; want %s:\n%s", read.name, read.relation, read.index, plan)
			}
			firstKeys.RequireIndexKeyed(t, plan, read.index, read.name, explaintest.CondRequired)
		})
	}
}

func createAuditedAsk(t *testing.T, handler http.Handler, target, question string, answered bool) {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodPost, target, map[string]any{
		"question": question,
		"actor":    apitest.SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, response.Code, response.Body.String())
	}
	if !answered {
		return
	}
	ask := apitest.DecodeBody[model.Ask](t, response)
	if answer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"text": "Yes.",
	}, "alice"); answer.Code != http.StatusOK {
		t.Fatalf("answer ask %q: status=%d body=%s", question, answer.Code, answer.Body.String())
	}
}

func newAuditedReadFixture(t *testing.T) *store.Store {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Audited reads", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n")
	createAuditedAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Open issue question", false)
	createAuditedAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Answered issue question", true)
	createAuditedAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Open document question", false)
	createAuditedAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Second open document question", false)
	createAuditedAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Answered document question", true)
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Ship the build tonight"}, "alice")
	apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Sounds good", "in_reply_to": root.ID}, "bob")
	apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A second thread"}, "alice")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A comment thread"}, "alice")

	ctx := context.Background()
	for _, bulk := range []struct {
		what      string
		statement string
	}{
		{"the other issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'TEST-' || n, 'TEST', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
			from generate_series(2, 40) n
			where $1 <> ''
		`},
		{"their root messages", `
			insert into messages (issue_key, author, body)
			select 'TEST-' || (n % 39 + 2), '{"kind":"user","id":"alice"}', 'Root message ' || n
			from generate_series(1, 400) n
			where $1 <> ''
		`},
		{"their replies", `
			insert into messages (issue_key, author, body, in_reply_to)
			select m.issue_key, '{"kind":"user","id":"bob"}', 'Reply to ' || m.body, m.id
			from messages m where m.in_reply_to is null and m.issue_key <> $1
		`},
		{"their comments", `
			insert into comments (issue_key, author, body)
			select 'TEST-' || (n % 39 + 2), '{"kind":"user","id":"alice"}', 'Comment ' || n
			from generate_series(1, 400) n
			where $1 <> ''
		`},
		{"their asks", `
			insert into asks (issue_key, author, question)
			select 'TEST-' || (n % 39 + 2), '{"kind":"user","id":"alice"}', 'Question ' || n
			from generate_series(1, 400) n
			where $1 <> ''
		`},
	} {
		if _, err := database.Pool.Exec(ctx, bulk.statement, issue.Key); err != nil {
			t.Fatalf("seed %s: %v", bulk.what, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze"); err != nil {
		t.Fatalf("analyze the seeded fixture: %v", err)
	}
	return database
}
