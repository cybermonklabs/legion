//go:build testhooks

package documents_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func askPartText(t *testing.T, database *store.Store, askID, blockID string, revision int) *string {
	t.Helper()
	var text *string
	if err := database.Pool.QueryRow(context.Background(), `
		select text from ask_block_texts where ask_id = $1::uuid and block_id = $2 and revision <= $3
		order by revision desc limit 1
	`, askID, blockID, revision).Scan(&text); err != nil {
		t.Fatalf("read the text of %s of ask %s at revision %d: %v", blockID, askID, revision, err)
	}
	return text
}

func askPartChangedAt(t *testing.T, database *store.Store, askID, blockID string) time.Time {
	t.Helper()
	var changed time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_at from ask_blocks where ask_id = $1::uuid and block_id = $2
	`, askID, blockID).Scan(&changed); err != nil {
		t.Fatalf("read the change time of %s of ask %s: %v", blockID, askID, err)
	}
	return changed.UTC()
}
