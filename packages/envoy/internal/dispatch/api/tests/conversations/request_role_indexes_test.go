//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheReadsOfAConversationKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "KEEP", "Keep the indexes", "before")
	first := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The first post."}, "alice")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A reply.", "reply_to": first.ID}, "bob")
	suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Say after.", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "suggestion": map[string]string{"replace_with": "after"},
	}, "bob")
	accepted := apitest.PutCommentState(t, handler, suggestion.ID, "accepted", "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept the suggestion: %d %s", accepted.Code, accepted.Body)
	}
	decided := apitest.DecodeBody[model.Comment](t, accepted)
	ask := apitest.CreateEditableAsk(t, handler, issue.Key)
	if edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"question": "Which transport?", "options": []map[string]string{{"label": "REST"}, {"label": "gRPC"}}, "actor": apitest.SessionActor(),
	}); edited.Code != http.StatusOK {
		t.Fatalf("edit the ask: %d %s", edited.Code, edited.Body)
	}
	apitest.SeedExec(t, database, "address the first post", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, queues_unknown_session)
		values ($1, 'session:planner', 1, 'steer', 'queued', true)`, first.ID)
	apitest.SeedExec(t, database, "tell of the first post as a message", `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, 100000, 'message.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $2::text), false)`, issue.Key, first.ID)

	direct := first
	direct.IssueKey, direct.ArtifactID = nil, nil
	delivery := func(recipient func(post string) string) apitest.RoleRead {
		return func(ctx context.Context, q *store.Pool) (any, error) {
			target, delivery, err := conversationkit.ThreadDelivery(ctx, q, issue.Key, first.ID, recipient)
			if err != nil || target == nil {
				return "", err
			}
			return *target + " by " + delivery, nil
		}
	}
	createdEvent := func(comment model.Comment) apitest.RoleRead {
		return func(ctx context.Context, q *store.Pool) (any, error) {
			return conversations.ServerLoadCommentCreatedEventForTest(served.Server, ctx, q, comment)
		}
	}
	siblings := func(kind, id string) apitest.RoleRead {
		return func(ctx context.Context, q *store.Pool) (any, error) { return graphstore.Siblings(ctx, q, kind, id) }
	}
	apitest.RequireIndexesUnderRowPolicies(t, database, "alice", []string{"KEEP"}, map[string]apitest.RoleRead{
		"the project of a comment": func(ctx context.Context, q *store.Pool) (any, error) {
			project, _, err := conversations.CommentProject(ctx, q, first.ID)
			return project, err
		},
		"the project of an ask": func(ctx context.Context, q *store.Pool) (any, error) {
			project, _, err := requestkit.AskProject(ctx, q, ask.ID)
			return project, err
		},
		"the recipient of a message's thread": delivery(core.MessageMentionSQL),
		"the recipient of a comment's thread": delivery(func(post string) string {
			return `(select ` + core.AddressedToSQL("first.id") + ` from comments first where first.id = ` + post + `)`
		}),
		"the event of a comment":     createdEvent(first),
		"the event of a direct post": createdEvent(direct),
		"the first event of a message": func(ctx context.Context, q *store.Pool) (any, error) {
			_, seq, err := conversations.LoadMessageFirstEventForTest(ctx, q, first.ID)
			return seq, err
		},
		"the decision of a suggestion": func(ctx context.Context, q *store.Pool) (any, error) {
			return conversations.ReadSuggestionDecisionForTest(ctx, q, decided)
		},
		"the nodes under an issue":  siblings(graphstore.KindIssue, issue.Key),
		"the nodes under a comment": siblings(graphstore.KindComment, first.ID),
		"the history of an ask": func(ctx context.Context, q *store.Pool) (any, error) {
			batch := &pgx.Batch{}
			histories := api.ServerAskReadsForTest(served).QueueHistoriesUnchecked(ctx, batch, []string{ask.ID}, true)
			if err := q.SendBatch(ctx, batch).Close(); err != nil {
				return nil, err
			}
			return histories()[ask.ID], nil
		},
	})
}
