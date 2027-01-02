//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func baseIssueMessage(t *testing.T, database *store.Store, issueKey, login, body string) string {
	t.Helper()
	ctx := context.Background()
	author := model.Actor{Kind: "user", ID: login}
	actor, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode the base message's author: %v", err)
	}
	message := model.Message{IssueKey: &issueKey, Author: author, Body: body, Deliveries: []model.MessageDelivery{}}
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, $2::jsonb, $3) returning id::text, created_at`,
		issueKey, string(actor), body).Scan(&message.ID, &message.CreatedAt); err != nil {
		t.Fatalf("write the base's message on %s: %v", issueKey, err)
	}
	payload, err := json.Marshal(model.MessageEventPayload{Message: message})
	if err != nil {
		t.Fatalf("encode the base's message.created: %v", err)
	}
	apitest.SeedExec(t, database, "the base's message.created", `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq from issues where key = $1) + 1, 'message.created', $2::jsonb, $3::jsonb, false)
			returning seq, created_at
		)
		update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
		from appended where issues.key = $1`, issueKey, string(actor), string(payload))
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's block index of message %s: %v", message.ID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := storetest.IndexBaseMessage(ctx, tx, message.ID, time.Now(), apitest.TestOrigins); err != nil {
		t.Fatal(err)
	}
	if err := storetest.WindowBaseMessage(ctx, tx, message.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's block index of message %s: %v", message.ID, err)
	}
	if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool.Begin, nil, refs.OwedItemBlock{Kind: refs.ItemComment, ID: message.ID}, apitest.TestOrigins); err != nil || !indexed {
		t.Fatalf("index the comment of base message %s: indexed=%t err=%v", message.ID, indexed, err)
	}
	var moved bool
	if err := database.Pool.QueryRow(ctx, `select moved from comments where id = $1::uuid`, message.ID).Scan(&moved); err != nil || !moved {
		t.Fatalf("the comment of base message %s: moved=%t err=%v, want the bridge's moved post", message.ID, moved, err)
	}
	return message.ID
}

func (w *searchAtCutWorld) MovedPost(t *testing.T, body string) string {
	t.Helper()
	return baseIssueMessage(t, w.database, w.issue, "alice", body)
}
