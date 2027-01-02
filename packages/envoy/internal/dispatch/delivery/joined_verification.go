package delivery

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// The reads below are the stored facts a joined delivery's settlement checks a joined approval's
// Verification against. Each reads in the caller's transaction, which already holds the lock of
// the issue's owner (store.IssueOwner), and takes no lock of its own.

// JoinedPass is a pass that a joined approval names: the check block it passed, and the version
// and text digest of the check it was recorded against.
type JoinedPass struct {
	Block   string
	Version int
	Digest  string
}

// JoinedVerificationPasses reads the passes among results that issue recorded against the
// Verification document artifact at or before its event sequence through. A result that is not
// such a pass is absent.
func JoinedVerificationPasses(ctx context.Context, tx pgx.Tx, issue, artifact string, through int64, results []string) ([]JoinedPass, error) {
	rows, err := tx.Query(ctx, `
		select check_block_id, check_version, check_sha256
		from check_results
		where id = any($1::text[]::uuid[]) and check_issue_key = $2 and check_artifact_id = $3
		  and verdict = 'pass' and event_seq <= $4`, results, issue, artifact, through)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[JoinedPass])
}

// JoinedVersion is a version of a Verification document that issue published after a joined
// approval: its number, and whether it was published at or after the merge's time bound.
type JoinedVersion struct {
	Number     int
	AfterWrite bool
}

// JoinedVerificationVersionsAfter reads, in event order, the versions of the Verification document
// artifact that issue published after its event sequence after, each marked by whether it was
// published at or after mergeUpper.
func JoinedVerificationVersionsAfter(ctx context.Context, tx pgx.Tx, issue, artifact string, after int64, mergeUpper time.Time) ([]JoinedVersion, error) {
	rows, err := tx.Query(ctx, `
		select (payload->'version'->>'number')::int, created_at >= $4
		from events
		where issue_key = $1 and seq > $2 and type = 'artifact.version' and payload->>'artifact_id' = $3
		order by seq`, issue, after, artifact, mergeUpper)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[JoinedVersion])
}

// JoinedVerificationVersions reads the approved versions of the Verification document artifact
// that stood over a joined approval, in the order they first stood, 0 where none stood. It cuts
// issue's events at the approval's sequence from and at each later review of artifact, take-back of
// an answer (which can end a review's standing) or change of issue's parent before the final
// sequence final and before the first such change recorded at or after mergeUpper, and reads the
// standing approval at each cut under the parent issue held then.
func JoinedVerificationVersions(ctx context.Context, tx pgx.Tx, issue, artifact string, from, final int64, mergeUpper time.Time) ([]int, error) {
	rows, err := tx.Query(ctx, `
		with parents as materialized (
			select e.seq, e.created_at, e.payload->>'parent' as parent
			from events e
			where e.issue_key = $2 and (e.type = 'issue.created' or e.payload->'changed' ? 'parent')
		), changes as materialized (
			select r.event_seq as seq, coalesce(r.recorded_at, e.created_at) as created_at
			from artifact_reviews r
			join events e on e.issue_key = $2 and e.seq = r.event_seq
			where r.artifact_id = $1 and r.event_seq > $3
			union all
			select w.seq, w.created_at from events w
			where w.issue_key = $2 and w.type = 'ask.opened' and w.payload ? 'withdrawn_answer' and w.seq > $3
			union all
			select seq, created_at from parents where seq > $3
		), cuts as (
			select $3::bigint as seq
			union
			select seq from changes
			where seq < $4 and seq < coalesce((select min(seq) from changes where created_at >= $5), $4)
		)
		select coalesce(approved.version, 0), min(cuts.seq) from cuts
		join issues i on i.key = $2
		left join parents held on held.seq = (select max(seq) from parents where seq <= cuts.seq)
		left join lateral (`+docs.StandingDesignVersionAtSQL("$1", "cuts.seq", "(case when held.seq is null then i.parent_key else held.parent end)")+`) approved on true
		group by coalesce(approved.version, 0)`,
		artifact, issue, from, final, mergeUpper)
	if err != nil {
		return nil, err
	}
	type firstCut struct {
		version int
		seq     int64
	}
	selected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (firstCut, error) {
		var cut firstCut
		err := row.Scan(&cut.version, &cut.seq)
		return cut, err
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(selected, func(a, b firstCut) int { return cmp.Compare(a.seq, b.seq) })
	versions := make([]int, len(selected))
	for i, cut := range selected {
		versions[i] = cut.version
	}
	return versions, nil
}
