package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// openWordChanges makes search_word_changes as migration 20270102060000 does, where the server's own migrations do not hold it.
func openWordChanges(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `create table if not exists public.search_word_changes (
		id bigint generated always as identity primary key,
		project_key text not null,
		items integer not null,
		removed integer not null check (removed >= 0),
		words text[] not null,
		changes integer[] not null,
		added_at timestamptz not null default now(),
		check (cardinality(words) = cardinality(changes)))`); err != nil {
		t.Fatal(err)
	}
}
