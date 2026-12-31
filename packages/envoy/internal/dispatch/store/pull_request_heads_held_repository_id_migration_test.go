package store

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
)

const pullRequestHeadsHeldRepositoryIDVersion = 20261228115931

// TestEveryStoredHeadHoldsNoHeadRepositoryID shows the migration that adds
// pull_request_heads.held_repository_id leaving every row stored before it, and every row the
// release before writes, with no held id and every other column as it was, and refusing an id
// GitHub never gives (0) while it stores a real one.
func TestEveryStoredHeadHoldsNoHeadRepositoryID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, pullRequestHeadsHeldRepositoryIDVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, state, event_at, read_via, pull_repository_id, pull_request_id)
		values ('upstream/widgets', 1, 'aaaa', 'open', now(), 'acme/widgets', 7001, 700100001)
	`); err != nil {
		t.Fatalf("store a head before the migration: %v", err)
	}
	row := func(number int) map[string]any {
		t.Helper()
		var raw []byte
		if err := store.Pool.QueryRow(ctx, `
			select to_jsonb(h) from pull_request_heads h where repo = 'upstream/widgets' and number = $1
		`, number).Scan(&raw); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		var columns map[string]any
		if err := json.Unmarshal(raw, &columns); err != nil {
			t.Fatalf("decode #%d: %v", number, err)
		}
		return columns
	}
	before := row(1)
	if _, held := before["held_repository_id"]; held {
		t.Fatalf("control: #1 holds held_repository_id before the migration: %v", before)
	}
	if err := store.migrate(ctx, migrationsThrough(t, pullRequestHeadsHeldRepositoryIDVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", pullRequestHeadsHeldRepositoryIDVersion, err)
	}
	after := row(1)
	held, added := after["held_repository_id"]
	if !added || held != nil {
		t.Fatalf("#1 after the migration holds held_repository_id %v (column read %v), want null", held, added)
	}
	delete(after, "held_repository_id")
	if !maps.EqualFunc(before, after, func(a, b any) bool {
		left, _ := json.Marshal(a)
		right, _ := json.Marshal(b)
		return string(left) == string(right)
	}) {
		t.Fatalf("#1 after the migration = %v, want every column it held before, %v", after, before)
	}

	if _, err := store.Pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, state, event_at, read_via, pull_repository_id, pull_request_id)
		values ('upstream/widgets', 2, 'bbbb', 'open', now(), 'acme/widgets', 7001, 700100002)
	`); err != nil {
		t.Fatalf("store a head as the release before stores one: %v", err)
	}
	if held, added := row(2)["held_repository_id"]; !added || held != nil {
		t.Fatalf("#2, stored as the release before stores one, holds held_repository_id %v (column read %v), want null", held, added)
	}
	if _, err := store.Pool.Exec(ctx, `update pull_request_heads set held_repository_id = 31 where repo = 'upstream/widgets' and number = 2`); err != nil {
		t.Fatalf("store a head repository id: %v", err)
	}
	if held := row(2)["held_repository_id"]; held != float64(31) {
		t.Fatalf("#2 holds held_repository_id %v after a write of 31, want 31", held)
	}
	if _, err := store.Pool.Exec(ctx, `update pull_request_heads set held_repository_id = 0 where repo = 'upstream/widgets' and number = 2`); err == nil {
		t.Fatal("a write of held_repository_id 0 was stored, want the column's check to refuse it")
	}
}
