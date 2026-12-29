package cievents

import (
	"context"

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

type checksIntegrity struct{ gaveUp, uncovered bool }

func (c *checksIntegrity) scanTargets() []any { return []any{&c.gaveUp, &c.uncovered} }

func readChecksIntegrity(ctx context.Context, q store.Queryer, asked askedHeads, records []headRecord) error {
	var integrity []checksIntegrity
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGitHubFactIntegrity, func(metadata store.Queryer) error {
		var err error
		integrity, err = collect(ctx, metadata, `select
				exists (select from ci_repair_needs
					where lower(repo) = lower(asked.repo) and head_sha = asked.sha and gave_up_at <= now() and kind <> 'status'),
				exists (select from ci_receipt_uncovered
					where repo = lower(asked.repo) and head_sha = asked.sha group by context having not bool_and(kind = 'status'))
			from `+eachAsked+` order by asked.place`, (*checksIntegrity).scanTargets, asked.repos, asked.shas)
		return err
	})
	if err != nil {
		return err
	}
	for i := range records {
		if integrity[i].gaveUp {
			records[i].Missing = append(records[i].Missing, Gap{Reason: GapRepairGaveUp})
		}
		if integrity[i].uncovered {
			records[i].Missing = append(records[i].Missing, Gap{Reason: GapCICopyNotApplied})
		}
	}
	return nil
}
