package mergebotstore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestAGroupThatWaitedIsNotRecordedAfterALaterJudgement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "acme/widgets"
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', $1)`, repo); err != nil {
		t.Fatal(err)
	}
	waited, later := group(t, database.Pool, repo, day.Add(9*time.Hour)), group(t, database.Pool, repo, day.Add(10*time.Hour))
	type answer struct {
		recorded bool
		err      error
	}
	got := storetest.AnswerAfterWait(t, database, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner("ACME"))
	}, func() answer {
		recorded, err := mergebotstore.New(database.Pool).RecordGroup(t.Context(), waited)
		return answer{recorded, err}
	}, func(other *store.Store) error {
		_, err := mergebotstore.New(other.Pool).RecordGroup(t.Context(), later)
		return err
	})
	var groups string
	var told int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select string_agg(id::text, ' ' order by judgement) from merge_bot_groups),
		       (select count(*) from events where project_key = 'ACME' and type = $1)
	`, model.GroupRecordedEventType).Scan(&groups, &told); err != nil {
		t.Fatal(err)
	}
	if got.err != nil || got.recorded || groups != later.ID.String() || told != 1 {
		t.Errorf("the group that waited is recorded=%t (%v), the groups %s are stored and the project has %d events of them; want false, %s and 1",
			got.recorded, got.err, groups, told, later.ID)
	}
}
