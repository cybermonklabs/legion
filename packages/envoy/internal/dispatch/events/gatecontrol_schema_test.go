package events

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// openControlSchema is a migrated database taken back to the schema the write-cost gate's control
// arm serves on: no issue_last_event and none of the triggers on events that keep it, none of
// issue_resolved's ancestors and copies of the issue's list fields and none of the triggers on
// issues that write them, and issue_resolved_recompute as 20261205103100 defines it, since the
// recompute that stores ancestors would write a column the schema no longer has. events.issue_list
// stays, as the control's copy keeps it. It holds seedIssueListOwners' project and issues.
func openControlSchema(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	migration, err := store.MigrationText(20261205103100)
	if err != nil {
		t.Fatal(err)
	}
	const opening, closing = "create or replace function issue_resolved_recompute(", "end $$;"
	start := strings.Index(migration, opening)
	length := strings.Index(migration[max(start, 0):], closing)
	if start < 0 || length < 0 {
		t.Fatalf("20261205103100 holds no %q ... %q", opening, closing)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		drop trigger events_issue_last_event_insert on events;
		drop trigger events_issue_last_event_delete on events;
		drop trigger events_issue_last_event_truncate on events;
		drop trigger issues_issue_resolved_values_insert on issues;
		drop trigger issues_issue_resolved_values_update on issues;
		drop table issue_last_event cascade;
		alter table issue_resolved
			drop column ancestors,
			drop column rank,
			drop column created_at,
			drop column project_key,
			drop column status,
			drop column last_event_id;
	`+migration[start:start+length+len(closing)]); err != nil {
		t.Fatalf("take the database back to the control's schema: %v", err)
	}
	seedIssueListOwners(t, database)
	return database
}

// controlAppendPaths is everyAppendPath with logins that name carol beside what their query reads,
// so the logins take two parameters after the append's own.
func controlAppendPaths() []plannedEvent {
	paths := everyAppendPath()
	for index := range paths {
		if paths[index].logins != nil {
			paths[index].logins = IssueLoginsOf("PP-2", "carol")
		}
	}
	return paths
}

// appendInOneTransaction queues planned's appends on one batch, marked pending where markPending
// is, and commits them, answering the events as appended or the first error.
func appendInOneTransaction(t *testing.T, database *store.Store, broker *Broker, markPending bool, planned []plannedEvent) ([]model.Event, error) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	appended := make([]model.Event, len(planned))
	if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
		if markPending {
			batch.MarkResolvedPriorityPending()
		}
		for index, step := range planned {
			if err := broker.QueueAppendWithLogins(batch, step.event, step.logins, func(written model.Event) { appended[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return appended, tx.Commit(t.Context())
}
