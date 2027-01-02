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
// cooldown_count for the release before, as EndStaging does. Under the staging's row it refuses
// where the first result of the expected push says that the build service was full and no lost
// work of the push is stored: that push ends full (EndFullStaging), which owes the page.
func (s *Store) EndStalledStaging(ctx context.Context, repo string, id uuid.UUID, expected mergebot.StagingProgress, reason, mode string, issues map[int]string) (bool, error) {
	return s.endUnclassifiedStaging(ctx, repo, id, expected.Push, expected.Run, mergebot.StagingStalled, reason, nil, mode, &expected, issues)
}

// EndFullStaging ends staging id stalled at push n of run, with the cooldown of EndStalledStaging,
// where the first result of the push's build journal is a result of none that says that the build
// service was full (mergebot.BuildEvent.ServiceFull) and no lost work of the push is stored. The
// staging's reason is that result's. The end checks the push, as EndStaging does, and not the push's
// progress, which a read of the build stamps (RecordBuildRead). Under the staging's row the end and
// each loss of the push (ObserveCancels, ObserveUnendedTest) read the same first result, so the push
// either ends full or runs again. In the same transaction the end records that it owes the ERROR line
// mergebot.BuildServiceFullMessage, which PageFullStagings gives.
func (s *Store) EndFullStaging(ctx context.Context, repo string, id uuid.UUID, n int, run int64, mode string, issues map[int]string) (bool, error) {
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		var full, lost bool
		var reason string
		if err := tx.QueryRow(ctx, `select `+firstResultFull+`, exists(select from merge_bot_staging_cancels where repo=$1 and staging=$2 and n=$3),
			coalesce((select r.payload->>'Reason' from merge_bot_build_journal r where r.repo=$1 and r.staging=$2 and r.push=$3 and r.kind='result' order by r.id limit 1),'')`,
			repo, id, n).Scan(&full, &lost, &reason); err != nil || !full || lost {
			return false, err
		}
		return endUnclassified(ctx, tx, repo, id, mergebot.StagingStalled, reason, nil, mode, issues, true)
	})
}

// PageFullStagings calls page for each staging of repo that ended full (EndFullStaging) and whose
// ERROR line no call gave yet, and records each as given in a transaction that commits after the
// calls: a call whose transaction does not commit leaves each staging owed, so a later call, from
// any process, gives it again. The transaction holds the row of each staging it gives, and a
// concurrent call skips those rows, so two calls do not give one staging together.
func (s *Store) PageFullStagings(ctx context.Context, repo string, page func(mergebot.FullStagingPage)) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select s.id, coalesce(s.unknown_reason,''),
			coalesce((select max(p.n) from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id),0)
			from merge_bot_stagings s where s.repo=$1 and s.verdict='stalled' and s.full_page_owed_at is not null and s.full_paged_at is null
			order by s.full_page_owed_at, s.id limit 20 for update of s skip locked`, repo)
		if err != nil {
			return err
		}
		pages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.FullStagingPage, error) {
			var p mergebot.FullStagingPage
			return p, row.Scan(&p.Staging, &p.Reason, &p.Push)
		})
		if err != nil || len(pages) == 0 {
			return err
		}
		ids := make([]uuid.UUID, 0, len(pages))
		for _, p := range pages {
			ids = append(ids, p.Staging)
		}
		if _, err := tx.Exec(ctx, `update merge_bot_stagings set full_paged_at=now() where repo=$1 and id=any($2)`, repo, ids); err != nil {
			return err
		}
		for _, p := range pages {
			page(p)
		}
		return nil
	})
}

func (s *Store) endUnclassifiedStaging(ctx context.Context, repo string, id uuid.UUID, n int, run int64, verdict mergebot.StagingVerdict, reason string, namesOnlyMembers *bool, mode string, expected *mergebot.StagingProgress, issues map[int]string) (bool, error) {
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		if refused, err := runVerdictRefused(ctx, tx, repo, id, n, verdict); err != nil || refused {
			return false, err
		}
		if expected != nil {
			matches, err := stagingProgressMatches(ctx, tx, repo, id, *expected)
			if err != nil || !matches {
				return false, err
			}
		}
		return endUnclassified(ctx, tx, repo, id, verdict, reason, namesOnlyMembers, mode, issues, false)
	})
}

func endUnclassified(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, verdict mergebot.StagingVerdict, reason string, namesOnlyMembers *bool, mode string, issues map[int]string, full bool) (bool, error) {
	if reason == "" {
		return false, errors.New("unclassified staging needs a reason")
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
		    unknown_names_only_members=$8,departure_issues=coalesce($9::jsonb,'{}'::jsonb),
		    full_page_owed_at=case when $10::boolean then now() end
		where repo=$1 and id=$2 and verdict is null`, repo, id, verdict, reason, holdCount, cooldownCount, mode, namesOnlyMembers, issues, full)
	return tag.RowsAffected() == 1, err
}

func nextStagingHoldCount(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID) (int, error) {
	numbers, heads, err := storedStagingHeadKeys(ctx, tx, repo, id)
	if err != nil {
		return 0, err
	}
	hold, err := readStagingHold(ctx, tx, repo, numbers, heads, false)
	return min(3, hold.Count+1), err
}
