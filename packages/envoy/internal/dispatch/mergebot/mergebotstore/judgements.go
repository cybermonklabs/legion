package mergebotstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func (s *Store) LatestJudgement(ctx context.Context, repo string) (int64, error) {
	var latest int64
	err := s.pool.QueryRow(ctx, `select coalesce((select judgement from merge_bot_marks where repo = $1 and kind = 'judgement'), 0)`, repo).Scan(&latest)
	return latest, err
}

func (s *Store) StagingWindowInput(ctx context.Context, repo string) (string, error) {
	var input string
	err := s.pool.QueryRow(ctx, `select coalesce((select coalesce(nullif(pending,''),completed) from merge_window_passes where repo=$1),'')`, repo).Scan(&input)
	return input, err
}

// WindowDecisions is, by number, what the merge window's decision journal records now of each of
// numbers, from the last pass of either replica; a number it holds no decision of is absent.
func (s *Store) WindowDecisions(ctx context.Context, repo string, numbers []int) (map[int]mergewindow.JournalDecision, error) {
	rows, err := s.pool.Query(ctx, `select d.number, d.head, d.verdict, d.mergeable,
			case when i.admission_decided_at is not distinct from i.decided_at then d.admission else '' end, d.conflict_read_pending
		from merge_window_decisions d left join merge_window_decision_inputs i on i.repo=d.repo
		where d.repo=$1 and d.number=any($2::int[])`, repo, numbers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]mergewindow.JournalDecision{}
	for rows.Next() {
		var number int
		var d mergewindow.JournalDecision
		if err := rows.Scan(&number, &d.Head, &d.Verdict, &d.Mergeable, &d.Admission, &d.ConflictReadPending); err != nil {
			return nil, err
		}
		out[number] = d
	}
	return out, rows.Err()
}

func (s *Store) LandingObservations(ctx context.Context, repo string, numbers []int) (map[int]mergebot.LandingObservation, error) {
	rows, err := s.pool.Query(ctx, `select f.number, f.github_readiness, claim.issue_key, h.head_ref
		from pull_request_window_facts f
		join pull_request_heads h on lower(h.repo)=lower(f.repo) and h.number=f.number and h.head_sha=f.head_sha
		cross join lateral (select merge_bot_claimed_issue(h) as issue_key) claim
		where f.repo=$1 and f.number=any($2::int[]) and f.github_readiness is not null
			and h.state='open' and h.checked_at is not null and claim.issue_key is not null
			and not exists (select from pull_request_link_reads l where l.repo=lower(h.repo) and l.number=h.number)
			and f.github_readiness->>'head'=f.head_sha and f.github_readiness->>'base_ref'=h.base_ref
			and f.closed_head is distinct from f.head_sha and f.draft is not true
			and not exists (select 1 from merge_window_repositories w where w.repo=f.repo
				and w.default_branch=f.github_readiness->>'base_ref'
				and w.base_sha is distinct from f.github_readiness->>'base')`, repo, numbers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]mergebot.LandingObservation, len(numbers))
	for rows.Next() {
		var number int
		var o mergebot.LandingObservation
		if err := rows.Scan(&number, &o.GitHub, &o.IssueKey, &o.HeadRef); err != nil {
			return nil, err
		}
		out[number] = o
	}
	return out, rows.Err()
}

// CIRecordRevisions is, by head, a digest of what the issue gate can read of Dispatch's CI record
// at that head (mergebot.LandStore). The gate reads, for each pull request of the issue at the
// head, the record and CI checks map of the repository delivery.CIRecordRepo names (the one the
// pull request was read through, a fork's for a row moved to its parent), and whether that pull
// request is open, so the digest takes repo and every repository delivery.CIRecordRepo names for
// a stored pull request head at it: for each, each such pull request's row and state, the
// version of the repository's CI checks map, and what the check selection reads of the record
// (cievents.SelectionRevision, the facts cievents.SelectionInput reads).
func (s *Store) CIRecordRevisions(ctx context.Context, repo string, heads []string) (map[string]string, error) {
	type repositoryRecord struct {
		Repo, Heads, Map, Selection string
	}
	revisions := make(map[string]string, len(heads))
	for _, head := range heads {
		rows, err := s.pool.Query(ctx, `select r.repo,
			coalesce((select string_agg(h.repo || ' ' || h.number || ' ' || h.state, ';' order by h.repo, h.number) from pull_request_heads h
				where lower(`+delivery.CIRecordRepo+`)=r.repo and h.head_sha=$2),''),
			coalesce((select coalesce(m.map_id::text,'retired') from ci_check_map_heads m where m.repo=r.repo),'')
			from (select lower($1) as repo union select lower(`+delivery.CIRecordRepo+`) from pull_request_heads h where h.head_sha=$2) r
			order by r.repo`, repo, head)
		if err != nil {
			return nil, err
		}
		records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (repositoryRecord, error) {
			var r repositoryRecord
			err := row.Scan(&r.Repo, &r.Heads, &r.Map)
			return r, err
		})
		if err != nil {
			return nil, err
		}
		for i := range records {
			record, err := cievents.Read(ctx, s.pool, records[i].Repo, head)
			if err != nil {
				return nil, err
			}
			if records[i].Selection, err = cievents.SelectionRevision(record); err != nil {
				return nil, err
			}
		}
		encoded, err := json.Marshal(records)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(encoded)
		revisions[head] = hex.EncodeToString(sum[:])
	}
	return revisions, nil
}
