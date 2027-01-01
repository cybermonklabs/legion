//go:build testhooks

package deliveryrank

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAProjectThatTheTransactionsReaderDoesNotSeeIsNotFound(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`)
	requests := storetest.Request(t, db).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true})
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	readable := ReadableBy([]string{"PUB", "PRIV"})
	if seen, err := Load(ctx, tx, "PUB", nil, nil, nil, readable); err != nil || seen.Unread != nil {
		t.Fatalf("load of a project that the reader sees: %+v, %v", seen.Unread, err)
	}
	hidden, err := Load(ctx, tx, "PRIV", nil, nil, nil, readable)
	if err != nil || hidden.Unread == nil || hidden.Unread.Code != RankInputMissing {
		t.Fatalf("load of a project that the reader does not see: %+v, %v, want %s", hidden.Unread, err, RankInputMissing)
	}
}
