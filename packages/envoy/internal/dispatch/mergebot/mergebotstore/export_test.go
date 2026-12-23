package mergebotstore

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// SaveHalfCursorForTest moves repo's half cursor from none to the cursor at at, id and ordinal
// (saveHalfCursor), which only a staging step's paging reaches, for the external tests of its wait.
func (s *Store) SaveHalfCursorForTest(ctx context.Context, repo string, at time.Time, id uuid.UUID, ordinal int) error {
	return s.saveHalfCursor(ctx, repo, halfCursor{}, halfCursor{at: &at, id: &id, ordinal: &ordinal})
}
