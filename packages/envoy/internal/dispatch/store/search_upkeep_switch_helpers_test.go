package store

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	activateUpkeep           = `update search_upkeep_state set marking = true, activated_at = now() where id`
	upkeepSwitched           = `select public.search_upkeep_has_switched()::text`
	windowPreparationVersion = 20261230225000
	switchWindowOwner        = "53cc19b4-269c-44a7-8bdf-5a21908c1db5"
)

type switchQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func switchExec(t *testing.T, q switchQuerier, sql string, arguments ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), sql, arguments...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func requireSwitchText(t *testing.T, q switchQuerier, what, want, sql string, arguments ...any) {
	t.Helper()
	var got string
	if err := q.QueryRow(context.Background(), sql, arguments...).Scan(&got); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	if got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func beginSwitchTx(t *testing.T, store *Store) pgx.Tx {
	t.Helper()
	tx, err := store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func seedSwitchProject(t *testing.T, store *Store) {
	t.Helper()
	switchExec(t, store.Pool, `insert into projects (key, name, default_assignee, next_number) values ('SWIT', 'Switch', 'alice', 9)`)
}

func insertSwitchIssue(t *testing.T, q switchQuerier, number int, title string) {
	t.Helper()
	switchExec(t, q, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('SWIT-' || $1::int, 'SWIT', $1::int, $2, '{"kind":"user","id":"alice"}', 'U' || $1::int)`, number, title)
}

type switchWindow struct {
	Suffix string   `json:"suffix"`
	Text   string   `json:"text"`
	Covers []string `json:"covers"`
}

func enqueueSwitchWindows(t *testing.T, q switchQuerier, windows ...switchWindow) {
	t.Helper()
	encoded, err := json.Marshal(windows)
	if err != nil {
		t.Fatal(err)
	}
	switchExec(t, q, `select public.embedding_windows_enqueue('document_block', $1, $2::jsonb)`, switchWindowOwner, string(encoded))
}
