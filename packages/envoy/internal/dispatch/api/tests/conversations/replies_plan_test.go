//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestMyRepliesQueriesReadTheirStatesIndex(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var everyRow *int
	oneIssuesPage := 200
	dismissedPage := inbox.MyRepliesDismissedPageForTest
	cursorAt := "2026-11-05T09:00:00Z"
	cursorThread := "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	viewer := access.VisibilityArgument(model.Viewer{Open: true, Sees: []string{"TEST"}})
	replyArgs := func(extra ...any) []any {
		return append([]any{"alice", "", nil, viewer}, extra...)
	}
	var reader any
	agentArgs := func(extra ...any) []any {
		return append([]any{"alice", "alice", nil}, extra...)
	}
	for _, query := range []struct {
		name     string
		sql      string
		args     []any
		index    string
		relation string
		noSortOn string
	}{
		{"the unread count", inbox.MyRepliesCountQueryForTest, replyArgs(), "user_threads_unread_covering", "user_threads", ""},
		{"every unread row", inbox.MyRepliesPageQueryForTest, replyArgs(everyRow, reader), "user_threads_unread_covering", "user_threads", ""},
		{"one issue's unread set", inbox.MyRepliesPageQueryForTest, []any{"alice", "TEST-1", nil, viewer, &oneIssuesPage, reader}, "user_threads_unread_covering", "user_threads", ""},
		{"the inbox count", inbox.MyRepliesInboxCountQueryForTest, replyArgs(), "user_threads_inbox", "user_threads", ""},
		{"every row under state=inbox", inbox.MyRepliesInboxPageQueryForTest, replyArgs(everyRow, reader), "user_threads_inbox", "user_threads", ""},
		{"the first page under state=dismissed", inbox.MyRepliesDismissedPageQueryForTest, replyArgs(&dismissedPage, reader), "user_threads_dismissed_covering", "user_threads", ""},
		{
			"a page under state=dismissed from its cursor", inbox.MyRepliesDismissedFromQueryForTest,
			replyArgs(&dismissedPage, cursorAt, cursorThread, reader), "user_threads_dismissed_covering", "user_threads", "",
		},
		{
			"the agent rows under state=inbox", inbox.MyAgentInboxRowsQueryForTest, agentArgs(everyRow),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		{
			"the agent rows and total under state=inbox", inbox.MyAgentCountedInboxRowsQueryForTest, agentArgs(everyRow),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		{
			"the agent rows under state=dismissed", inbox.MyAgentDismissedRowsQueryForTest, agentArgs(&dismissedPage),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		{
			"an agent page under state=dismissed from its cursor", inbox.MyAgentDismissedFromQueryForTest,
			agentArgs(&dismissedPage, cursorAt, cursorThread),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		{
			"the clear trigger's delete",
			`delete from user_agent_comment_thread_dismissed
				where comment_id = $1::text::uuid`,
			[]any{cursorThread},
			"user_agent_comment_thread_dismissed_pkey", "user_agent_comment_thread_dismissed", "",
		},
	} {
		t.Run(query.name, func(t *testing.T) {
			var planJSON []byte
			if err := tx.QueryRow(ctx, "explain (format json) "+query.sql, query.args...).Scan(&planJSON); err != nil {
				t.Fatalf("explain: %v", err)
			}
			plan := explaintest.OnePlan(t, planJSON)
			if explaintest.SeqScansRelation(t, plan, query.relation) {
				t.Fatalf("plan scans %s:\n%s", query.relation, planJSON)
			}
			if !apitest.PlanReadsIndex(t, plan, query.index) {
				t.Fatalf("plan does not read %s:\n%s", query.index, planJSON)
			}
			for _, key := range planSortKeys(t, plan) {
				if query.noSortOn == "" {
					t.Fatalf("plan sorts on %s, which its index already answers in:\n%s", key, planJSON)
				}
				if strings.Contains(key, query.noSortOn) {
					t.Fatalf("plan sorts on %s, which %s already answers in:\n%s", key, query.index, planJSON)
				}
			}
		})
	}
	t.Run("the generic unread count reads only the index", func(t *testing.T) {
		results, err := store.ConnForTest(tx).PgConn().Exec(ctx, "explain (generic_plan, format json) "+inbox.MyRepliesCountQueryForTest).ReadAll()
		if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
			t.Fatalf("explain the generic unread count: %d results, error %v", len(results), err)
		}
		planJSON := results[0].Rows[0][0]
		found := false
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, planJSON)) {
			if node.Relation != "user_threads" {
				continue
			}
			if node.Type != "Index Only Scan" || node.Index != "user_threads_unread_covering" {
				t.Fatalf("generic unread count reads user_threads outside its covering index:\n%s", planJSON)
			}
			found = true
		}
		if !found {
			t.Fatalf("generic unread count did not read user_threads:\n%s", planJSON)
		}
	})

	t.Run("forward Dismissed pages and filtered Inbox actions", func(t *testing.T) {
		after := inbox.NewMyRepliesCursorForTest(inbox.MyRepliesCursorFieldsForTest{At: cursorAt, Thread: cursorThread})
		credential, err := access.CredentialArgument(model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: model.Scopes}})
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at)
				select case n % 50 when 0 then 'alice' else 'person-' || n % 50 end, gen_random_uuid(),
				       timestamptz '2026-10-01' + n * interval '1 hour'
				from generate_series(1, 2000) n`,
			`analyze user_agent_comment_thread_dismissed`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("seed the dismissal marks: %v", err)
			}
		}
		const replyIndex = "user_threads_dismissed_covering"
		const agentIndex = "user_agent_comment_thread_dismissed_login_dismissed_at"
		type read struct {
			name, sql, relation, cursorID, index string
			args                                 []any
		}
		filteredReplyArgs := []any{"alice", "", nil, cursorAt, nil, true, []string{"TEST"}, []string{"comment"}, credential}
		reads := []read{
			{"Reply page after its cursor", inbox.MyRepliesDismissedForwardQueryForTest(nil), "user_threads", "thread_id",
				replyIndex, append(inbox.WithAfterForTest(replyArgs(&dismissedPage), after), reader)},
			{"Agent page after its cursor", inbox.MyAgentDismissedForwardQueryForTest(nil), "user_agent_comment_thread_dismissed", "comment_id",
				agentIndex, inbox.WithAfterForTest(agentArgs(&dismissedPage), after)},
			{"filtered Reply restore", inbox.InboxRestoreReplyThreadsForTest, "user_threads", "", replyIndex, filteredReplyArgs},
			{"filtered Agent restore", inbox.InboxRestoreAgentThreadsForTest, "user_agent_comment_thread_dismissed", "", agentIndex,
				append(agentArgs(cursorAt), credential)},
			{"Mark all read", inbox.InboxReadReplyThreadsForTest, "user_threads", "", "user_threads_unread_covering", filteredReplyArgs},
		}
		explain := func(t *testing.T, conn core.QueryerForTest, read read) json.RawMessage {
			t.Helper()
			var raw []byte
			if err := conn.QueryRow(ctx, "explain (format json) "+read.sql, read.args...).Scan(&raw); err != nil {
				t.Fatalf("explain %s: %v", read.name, err)
			}
			return explaintest.OnePlan(t, raw)
		}
		check := func(t testing.TB, read read, plan json.RawMessage) {
			t.Helper()
			if explaintest.SeqScansRelation(t, plan, read.relation) {
				t.Errorf("%s scans %s:\n%s", read.name, read.relation, plan)
			}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Index != read.index || !strings.Contains(node.IndexCond, "login") {
					continue
				}
				if read.cursorID == "" ||
					strings.Contains(node.IndexCond, "dismissed_at") &&
						strings.Contains(node.IndexCond, read.cursorID) && strings.Contains(node.IndexCond, " > ") {
					return
				}
			}
			t.Errorf("%s does not seek through %s:\n%s", read.name, read.index, plan)
		}

		withoutIndexes, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer withoutIndexes.Rollback(ctx)
		if _, err := withoutIndexes.Exec(ctx, `drop index user_threads_unread_covering, user_threads_dismissed_covering,
			user_agent_comment_thread_dismissed_login_dismissed_at`); err != nil {
			t.Fatalf("drop the Inbox indexes for the plan control: %v", err)
		}
		for _, read := range reads {
			plan := explain(t, withoutIndexes, read)
			explaintest.RequireControlFails(t, read.name, "without its index", "an indexed read from its fallback", plan,
				func(t testing.TB) { check(t, read, plan) })
		}
		if err := withoutIndexes.Rollback(ctx); err != nil {
			t.Fatalf("restore the Inbox indexes after the plan control: %v", err)
		}
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				check(t, read, explain(t, tx, read))
			})
		}
	})
}

func TestAPersonsDirectRootsAreReadThroughTheirIndex(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	for _, seed := range []string{
		`insert into comments (id, direct_session_id, author, body, created_at)
		 select gen_random_uuid(), 'session-' || (n % 50), jsonb_build_object('kind', 'user', 'id', 'Person-' || (n % 200)),
		        'A direct post.', now() - n * interval '1 minute'
		 from generate_series(1, 4000) n`,
		`insert into comments (id, direct_session_id, reply_to, author, body, created_at)
		 select gen_random_uuid(), root.direct_session_id, root.id,
		        jsonb_build_object('kind', 'session', 'id', root.direct_session_id), 'A reply.', root.created_at + interval '1 second'
		 from comments root where root.direct_session_id is not null and root.reply_to is null`,
		`analyze comments`,
	} {
		if _, err := database.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed the direct conversations: %v", err)
		}
	}
	person := core.UnreadDirectRepliesArgsForTest("Person-7", nil)
	for _, read := range []struct {
		name, sql string
		args      []any
	}{
		{"the Inbox's Agent rows", inbox.MyAgentInboxRowsQueryForTest, append(slices.Clone(person), nil)},
		{"the unread count of the Agents badge", inbox.UserAgentStatesQueryForTest, person},
	} {
		t.Run(read.name, func(t *testing.T) {
			var planJSON []byte
			if err := database.Pool.QueryRow(ctx, "explain (format json) "+read.sql, read.args...).Scan(&planJSON); err != nil {
				t.Fatalf("explain: %v", err)
			}
			if !slices.ContainsFunc(explaintest.Nodes(t, explaintest.OnePlan(t, planJSON)), func(node explaintest.Node) bool {
				return node.FunctionName == "dispatch_direct_message_keys"
			}) {
				t.Fatalf("plan does not take the roots from dispatch_direct_message_keys:\n%s", planJSON)
			}
			if explaintest.SeqScansRelation(t, explaintest.OnePlan(t, planJSON), "comments") {
				t.Fatalf("plan reads comments whole:\n%s", planJSON)
			}
			t.Logf("the plan of %s:\n%s", read.name, planJSON)
		})
	}
	roots := func(ctx context.Context, pool *store.Pool) []string {
		t.Helper()
		var all []string
		for _, state := range []string{
			inboxsql.MyAgentInboxRoots + ` select array(select root_id::text from roots order by root_id)`,
			inboxsql.MyAgentUnreadRoots("") + ` select array(select root_id::text from roots order by root_id)`,
			`with` + core.UnreadDirectRepliesCTEForTest + ` select array(select root_id::text from unread_direct_replies order by root_id)`,
		} {
			var found []string
			if err := pool.QueryRow(ctx, state, person...).Scan(&found); err != nil {
				t.Fatalf("read the roots of the person: %v", err)
			}
			if len(found) != 20 {
				t.Errorf("the person has %d roots, want the 20 conversations they began", len(found))
			}
			all = append(all, found...)
		}
		return all
	}
	storetest.RequireSameReadByIndex(t, database, store.Viewer{Person: "person-7", Open: true}, roots)
}

func planSortKeys(t *testing.T, planJSON json.RawMessage) []string {
	t.Helper()
	var node struct {
		NodeType string            `json:"Node Type"`
		SortKey  []string          `json:"Sort Key"`
		Plans    []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	keys := []string{}
	if node.NodeType == "Sort" {
		keys = append(keys, strings.Join(node.SortKey, ", "))
	}
	for _, child := range node.Plans {
		keys = append(keys, planSortKeys(t, child)...)
	}
	return keys
}
