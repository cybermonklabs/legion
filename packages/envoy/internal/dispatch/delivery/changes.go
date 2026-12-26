package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ChangeKindPullRequest  = "pull_request"
	ChangeKindRun          = "run"
	ChangeKindRunJob       = "run_job"
	ChangeKindSessionGroup = "session_group"
	ChangeKindSettings     = "settings"
	ChangeKindIssueFacts   = "issue_facts"
	ChangeKindIssueFilings = "issue_filings"
)

var ChangeKinds = []string{ChangeKindPullRequest, ChangeKindRun, ChangeKindRunJob, ChangeKindSessionGroup, ChangeKindSettings, ChangeKindIssueFacts, ChangeKindIssueFilings}
var PendingChangeKinds = []string{ChangeKindIssueFacts, ChangeKindIssueFilings}

const ChangesChannel = "delivery_changes"
const drainBatch = 250

func DrainPending(ctx context.Context, pool *store.Pool) (int64, error) {
	var total int64
	for {
		moved, more, err := DrainPendingBatch(ctx, pool)
		total += moved
		if err != nil || !more {
			return total, err
		}
	}
}
func DrainPendingBatch(ctx context.Context, pool *store.Pool) (int64, bool, error) {
	moved, err := deliverystore.DrainChanges(ctx, pool, drainBatch)
	return moved, err == nil && moved == drainBatch, err
}
