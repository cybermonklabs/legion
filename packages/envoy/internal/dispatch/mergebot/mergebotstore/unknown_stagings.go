package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type stagingQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

const stagingHoldMatch = `select base_sha from merge_bot_stagings
 where repo=$1 and verdict='unknown'
 and jsonb_path_query_array(members,'$[*].number')=to_jsonb($2::int[])
 and jsonb_path_query_array(members,'$[*].head')=to_jsonb($3::text[])`
const stagingHoldOrder = ` order by ended_at desc,id desc limit 3`
const stagingHoldQuery = stagingHoldMatch + stagingHoldOrder
const stagingUnitHoldQuery = stagingHoldMatch + ` and unit_count=1` + stagingHoldOrder

func readStagingHold(ctx context.Context, q stagingQuerier, repo string, numbers []int, heads []string, unitOnly bool) (mergebot.StagingHold, error) {
	query := stagingHoldQuery
	if unitOnly {
		query = stagingUnitHoldQuery
	}
	rows, err := q.Query(ctx, query, repo, numbers, heads)
	if err != nil {
		return mergebot.StagingHold{}, err
	}
	bases, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return mergebot.StagingHold{}, err
	}
	h := mergebot.StagingHold{Count: len(bases)}
	if len(bases) > 0 {
		h.BaseSHA = bases[0]
	}
	return h, nil
}
func stagingHeadKeys(members []mergebot.Member) ([]int, []string) {
	numbers := make([]int, len(members))
	heads := make([]string, len(members))
	for i, m := range members {
		numbers[i], heads[i] = m.Number, m.Head
	}
	return numbers, heads
}

func storedStagingHeadKeys(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID) ([]int, []string, error) {
	var numbers []int
	var heads []string
	err := tx.QueryRow(ctx, `select jsonb_path_query_array(members,'$[*].number'),jsonb_path_query_array(members,'$[*].head') from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&numbers, &heads)
	return numbers, heads, err
}

type holdReader struct{ q stagingQuerier }

func (r holdReader) StagingHold(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingHold, error) {
	numbers, heads := stagingHeadKeys(members)
	return readStagingHold(ctx, r.q, repo, numbers, heads, false)
}
func (r holdReader) StagingUnitHold(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingHold, error) {
	numbers, heads := stagingHeadKeys(members)
	return readStagingHold(ctx, r.q, repo, numbers, heads, true)
}
func (s *Store) StagingHold(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingHold, error) {
	return (holdReader{s.pool}).StagingHold(ctx, repo, members)
}
func (s *Store) StagingUnitHold(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingHold, error) {
	return (holdReader{s.pool}).StagingUnitHold(ctx, repo, members)
}

// EndUnknownStaging records the unit's outcome and notice context, never blame. namesOnlyMembers is
// mergebot.Cause.UnknownNamesOnlyMembers of reason. Where it is false, as in a row stored without
// it, UntoldLeft says that the pull requests the unit's notices name are not known. issues holds the
// recipient of each member whose notice tells another issue than its staged claim; an empty
// recipient tells none. The reason comes from push n's run, so a push with stored lost work does
// not end.
func (s *Store) EndUnknownStaging(ctx context.Context, repo string, id uuid.UUID, n int, run int64, reason string, namesOnlyMembers bool, mode string, issues map[int]string) (bool, error) {
	return s.endUnclassifiedStaging(ctx, repo, id, n, run, mergebot.StagingUnknown, reason, &namesOnlyMembers, mode, nil, issues)
}

// EndStalledStaging ends staging id stalled while its progress is still expected. It writes
// cooldown_count for the release before, as EndStaging does.
func (s *Store) EndStalledStaging(ctx context.Context, repo string, id uuid.UUID, expected mergebot.StagingProgress, reason, mode string, issues map[int]string) (bool, error) {
	return s.endUnclassifiedStaging(ctx, repo, id, expected.Push, expected.Run, mergebot.StagingStalled, reason, nil, mode, &expected, issues)
}

// EndWorkflowsRefusedStaging ends staging id workflows_refused while its progress is still expected
// and it is either not built or its last push is intended and unsent, so a refusal read before
// another pod built the staging, or recorded its send of the same push, ends nothing. reason is
// what GitHub or the broker answered. Its members then wait out the infrastructure cooldown, and it
// writes cooldown_count for the release before, as EndStalledStaging does.
func (s *Store) EndWorkflowsRefusedStaging(ctx context.Context, repo string, id uuid.UUID, expected mergebot.StagingProgress, reason, mode string) (bool, error) {
	builtWithNoPush := expected.SHA != "" && expected.Push <= 0
	if builtWithNoPush || !expected.SentAt.IsZero() {
		return false, nil
	}
	return s.endUnclassifiedStaging(ctx, repo, id, expected.Push, expected.Run, mergebot.StagingWorkflowsRefused, reason, nil, mode, &expected, nil)
}

func (s *Store) endUnclassifiedStaging(ctx context.Context, repo string, id uuid.UUID, n int, run int64, verdict mergebot.StagingVerdict, reason string, namesOnlyMembers *bool, mode string, expected *mergebot.StagingProgress, issues map[int]string) (bool, error) {
	if reason == "" {
		return false, errors.New("unclassified staging needs a reason")
	}
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		if lost, err := runVerdictAfterLostWork(ctx, tx, repo, id, n, verdict); err != nil || lost {
			return false, err
		}
		if expected != nil {
			matches, err := stagingProgressMatches(ctx, tx, repo, id, *expected)
			if err != nil || !matches {
				return false, err
			}
		}
		holdCount, cooldownCount := 0, 0
		var err error
		if verdict == mergebot.StagingUnknown {
			holdCount, err = nextStagingHoldCount(ctx, tx, repo, id)
		} else {
			cooldownCount, err = nextStagingCooldownCount(ctx, tx, repo, id)
		}
		if err != nil {
			return false, err
		}
		tag, err := tx.Exec(ctx, `update merge_bot_stagings
			set verdict=$3,unknown_reason=$4,hold_count=$5,cooldown_count=$6,ended_at=now(),ended_mode=$7,
			    unknown_names_only_members=$8,departure_issues=coalesce($9::jsonb,'{}'::jsonb)
			where repo=$1 and id=$2 and verdict is null`, repo, id, verdict, reason, holdCount, cooldownCount, mode, namesOnlyMembers, issues)
		return tag.RowsAffected() == 1, err
	})
}

func nextStagingHoldCount(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID) (int, error) {
	numbers, heads, err := storedStagingHeadKeys(ctx, tx, repo, id)
	if err != nil {
		return 0, err
	}
	hold, err := readStagingHold(ctx, tx, repo, numbers, heads, false)
	return min(3, hold.Count+1), err
}
