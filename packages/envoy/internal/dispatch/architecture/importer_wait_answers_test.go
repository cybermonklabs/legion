package architecture

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestASyncThatWaitedReadsTheHeadThatAnotherSyncStored(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, head string
		files      map[string]string
	}{
		{"an import", commitOne, validFiles()},
		{"the record of a failure", commitBroken, map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			branch := newMovingBranch(t, test.head, map[string]map[string]string{test.head: test.files, commitTwo: infraFiles()})
			waiting, _, database := twoProcesses(t, branch)
			client := newGitHubClient(t, branch.handler())
			answer := storetest.AnswerAfterWait(t, database, func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.ProjectOwner("CORE"))
			}, func() syncAnswer {
				source, err := waiting.Sync(context.Background(), "CORE", archRepo)
				return syncAnswer{source: source, err: err}
			}, func(other *store.Store) error {
				branch.moveHead(commitTwo)
				process := NewImporter(other, client, events.NewBroker())
				defer process.Close()
				_, err := process.Sync(context.Background(), "CORE", archRepo)
				return err
			})
			requireSettledAtTheNewerHead(t, database, answer, commitTwo, infraComponents, []string{"architecture.synced " + commitTwo})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestASyncThatWaitedStoresNothingOnceItsSourceNamesAnotherBranch(t *testing.T) {
	t.Parallel()
	waiting, _, database := twoProcesses(t, newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()}))
	answer := storetest.AnswerAfterWait(t, database, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner("CORE"))
	}, func() syncAnswer {
		source, err := waiting.Sync(context.Background(), "CORE", archRepo)
		return syncAnswer{source: source, err: err}
	}, func(other *store.Store) error {
		_, err := other.Pool.Exec(context.Background(), `update architecture_sources set branch = 'release' where project_key = 'CORE'`)
		return err
	})
	if stored := projectEvents(t, database); !errors.Is(answer.err, errSourceMoved) || answer.source.LastCommit != nil || len(stored) != 0 {
		t.Errorf("the sync that waited answered %v with its commit stored=%t, and the project has the events %q; want %v, false and none",
			answer.err, answer.source.LastCommit != nil, stored, errSourceMoved)
	}
}
