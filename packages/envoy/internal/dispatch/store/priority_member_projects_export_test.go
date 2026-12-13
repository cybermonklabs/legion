package store

import (
	"context"
	"testing"
)

type PriorityMemberProjectsAttemptForTest = priorityMemberProjectsAttempt

func PriorityMemberProjectsBatchForTest(ctx context.Context, s *Store, drain bool, attempt *PriorityMemberProjectsAttemptForTest) (examined int, rewritten int64, skipped int, err error) {
	if drain {
		attempt.kind = "drain"
		rewritten, err = s.drainPriorityMemberProjectsBatch(ctx, attempt)
	} else {
		attempt.kind = "pass"
		var page priorityMemberProjectPage
		var keys []priorityMemberProjectKey
		page, keys, rewritten, err = s.fillPriorityMemberProjectsBatch(ctx, nil, nil, false, attempt)
		examined, skipped = len(page.keys), len(keys)
	}
	if err != nil {
		attempt.refused(err)
	} else {
		attempt.tries = 0
	}
	return
}

func OpenBeforePriorityMemberProjectsForTest(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, 20261212195309)
}
