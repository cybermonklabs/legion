package storetest

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MovedPostsBaseMigration is the newest migration of the base this release stands on: a database
// migrated through it holds the message tables as the base's writers leave them, and every
// migration of this release sorts above it, so a merge of main or a restamp moves this one constant.
const MovedPostsBaseMigration = 20261230194436

const movedPostsNewestMigration = 20261230200120

// MigrateToMovedPostsBase brings database, which holds no content, to the schema on which the release before the copy of
// the posts serves: every migration before the removal of the older search upkeep except the copy's own, which sort between
// MovedPostsBaseMigration and movedPostsNewestMigration, and then that removal, as that release's server does it
// (FinishOlderUpkeepRemoval). One of the copy's own stands all the same: 20270101182000, which sorts after them and gives
// comments the column note with a default that no writer of that release has to know.
func MigrateToMovedPostsBase(ctx context.Context, database *store.Store) error {
	if _, err := database.MigrateLoaded(ctx, store.EmbeddedMigrations, func(version int) bool {
		return version <= MovedPostsBaseMigration || version > movedPostsNewestMigration && version < olderUpkeepRemovalMigration
	}); err != nil {
		return err
	}
	return removeOlderUpkeep(ctx, database.Pool.Config().ConnString())
}
