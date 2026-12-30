package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var copySchemas = []struct {
	name string
	open func(testing.TB) *store.Store
}{
	{"this branch's schema", func(t testing.TB) *store.Store { return storetest.Open(t) }},
	{"a newer schema", func(t testing.TB) *store.Store {
		database := storetest.Open(t)
		addNewerSchema(t, database)
		return database
	}},
}

func addNewerSchema(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		alter table public.priority_members add column loadtest_newer_hour timestamptz;
		create function public.priority_members_loadtest_newer_hour() returns trigger language plpgsql as $$
		begin
			new.loadtest_newer_hour := pg_catalog.date_trunc('hour', new.last_event_at);
			return new;
		end $$;
		create trigger priority_members_loadtest_newer_hour
			before insert or update of last_event_at on public.priority_members
			for each row execute function public.priority_members_loadtest_newer_hour()`); err != nil {
		t.Fatal(err)
	}
}
