package cievents

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadWholeChecks uses request-role content and complete server integrity metadata in one snapshot.
// Its anonymous gaps preserve whole-head admission, not name-specific evidence selection.
func ReadWholeChecks(ctx context.Context, q store.Queryer, repo, sha string) (Head, error) {
	heads, err := readRecords(ctx, q, []HeadRef{{Repo: repo, SHA: sha}}, true)
	if err != nil {
		return Head{}, err
	}
	return heads[0].Checks(), nil
}

func recordLanes(ctx context.Context, q store.Queryer, asked askedHeads, checksOnly bool) ([]laneState, error) {
	if !checksOnly {
		return lanesOf(ctx, q, asked)
	}
	var lanes []laneState
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGitHubFactIntegrity, func(metadata store.Queryer) error {
		var err error
		lanes, err = lanesOf(ctx, metadata, asked)
		return err
	})
	return lanes, err
}

func readChecksIntegrity(ctx context.Context, q store.Queryer, asked askedHeads, records []headRecord) error {
	var gaveUp []bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGitHubFactIntegrity, func(metadata store.Queryer) error {
		var err error
		gaveUp, err = collect(ctx, metadata, `select
				exists (select from ci_repair_needs
					where lower(repo) = lower(asked.repo) and head_sha = asked.sha and gave_up_at <= now() and kind <> 'status')
			from `+eachAsked+` order by asked.place`, func(one *bool) []any { return []any{one} }, asked.repos, asked.shas)
		return err
	})
	if err != nil {
		return err
	}
	for i := range records {
		if gaveUp[i] {
			records[i].Missing = append(records[i].Missing, Gap{Reason: GapRepairGaveUp})
		}
		if slices.Contains(records[i].lane.receiptFromStatus, false) {
			records[i].Missing = append(records[i].Missing, Gap{Reason: GapCICopyNotApplied})
		}
	}
	return nil
}
