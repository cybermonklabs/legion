package events

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	issueOwnerPrefix    = "issue:"
	artifactOwnerPrefix = "artifact:"
)

type OwnerRows map[string]struct{}

func (o OwnerRows) Add(issue, artifact string) {
	key := issueOwnerPrefix + issue
	if issue == "" {
		if artifact == "" {
			return
		}
		key = artifactOwnerPrefix + artifact
	}
	o[key] = struct{}{}
}

func LockOwnerRows(ctx context.Context, tx pgx.Tx, owners OwnerRows) error {
	locks := make([]store.Owner, 0, len(owners))
	for _, key := range slices.Sorted(maps.Keys(owners)) {
		if issue, ok := strings.CutPrefix(key, issueOwnerPrefix); ok {
			locks = append(locks, store.IssueOwner(issue))
			continue
		}
		locks = append(locks, store.ArtifactOwner(strings.TrimPrefix(key, artifactOwnerPrefix)))
	}
	if err := store.LockOwners(ctx, tx, locks...); err != nil {
		return fmt.Errorf("lock the owners of %d rows: %w", len(locks), err)
	}
	return nil
}
