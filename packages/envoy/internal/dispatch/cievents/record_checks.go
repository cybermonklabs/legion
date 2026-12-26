package cievents

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadWholeChecks uses request-role content and complete server integrity metadata in one snapshot.
// Its anonymous gaps preserve whole-head admission, not name-specific evidence selection.
func ReadWholeChecks(ctx context.Context, q store.Queryer, repo, sha string) (Head, error) {
	head, err := readRecord(ctx, q, repo, sha, true)
	return head.Checks(), err
}

func recordLane(ctx context.Context, q store.Queryer, repo, sha string, checksOnly bool) (laneState, error) {
	if !checksOnly {
		return laneOf(ctx, q, repo, sha)
	}
	var lane laneState
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGitHubFactIntegrity, func(metadata store.Queryer) error {
		var err error
		lane, err = laneOf(ctx, metadata, repo, sha)
		return err
	})
	return lane, err
}

func (h *Head) readChecksIntegrity(ctx context.Context, q store.Queryer, repo, sha string) error {
	var gaveUp, uncovered bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGitHubFactIntegrity, func(metadata store.Queryer) error {
		return metadata.QueryRow(ctx, `select
			exists (select from ci_repair_needs
				where lower(repo) = lower($1) and head_sha = $2 and gave_up_at <= now() and kind <> 'status'),
			exists (select from ci_receipt_uncovered
				where repo = lower($1) and head_sha = $2 group by context having not bool_and(kind = 'status'))`, repo, sha).
			Scan(&gaveUp, &uncovered)
	})
	if err != nil {
		return err
	}
	if gaveUp {
		h.Missing = append(h.Missing, Gap{Reason: GapRepairGaveUp})
	}
	if uncovered {
		h.Missing = append(h.Missing, Gap{Reason: GapCICopyNotApplied})
	}
	return nil
}
