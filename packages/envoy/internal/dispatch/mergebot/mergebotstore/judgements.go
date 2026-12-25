package mergebotstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func (s *Store) LatestJudgement(ctx context.Context, repo string) (int64, error) {
	var latest int64
	err := s.pool.QueryRow(ctx, `select coalesce((select judgement from merge_bot_judgements where repo = $1), 0)`, repo).Scan(&latest)
	return latest, err
}

func (s *Store) StagingWindowInput(ctx context.Context, repo string) (string, error) {
	var input string
	err := s.pool.QueryRow(ctx, `select coalesce((select coalesce(nullif(pending,''),completed) from merge_window_passes where repo=$1),'')`, repo).Scan(&input)
	return input, err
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
// at that head (mergebot.LandStore). The gate reads the record of each repository where a pull
// request the issue holds is at the head, so the digest takes repo and every repository a stored
// pull request head is at it. For each, it takes what the check selection reads
// (cievents.SelectionInput): the runs and suites less the merge window's and the merge bot's own
// runs, which prove no check and which the landing itself writes, and less run output; the gaps
// that touch a check the selection can choose; whether the record holds the head; and the version
// of the repository's CI checks map that names the checks of its runs.
func (s *Store) CIRecordRevisions(ctx context.Context, repo string, heads []string) (map[string]string, error) {
	type repositoryRecord struct {
		Repo, Map          string
		Known, StatusOnly  bool
		Runs, Suites, Gaps any
	}
	revisions := make(map[string]string, len(heads))
	for _, head := range heads {
		rows, err := s.pool.Query(ctx, `select r.repo, coalesce((select coalesce(m.map_id::text,'retired') from ci_check_map_heads m where m.repo=r.repo),'')
			from (select lower($1) as repo union select lower(h.repo) from pull_request_heads h where h.head_sha=$2) r order by r.repo`, repo, head)
		if err != nil {
			return nil, err
		}
		records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (repositoryRecord, error) {
			var r repositoryRecord
			err := row.Scan(&r.Repo, &r.Map)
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
			read := record.Checks()
			input, _ := cievents.SelectionInput(record, cievents.DispatchChecks{})
			own, kept := map[int64]bool{}, map[int64]bool{}
			for _, run := range record.Runs {
				if mergewindow.IsMergeOutputCheck(run.Name) {
					own[run.CheckSuiteID] = true
				} else {
					kept[run.CheckSuiteID] = true
				}
			}
			records[i].Known, records[i].StatusOnly = read.Known, read.StatusOnly
			records[i].Runs, records[i].Suites = input.Runs, input.Suites
			records[i].Gaps = slices.DeleteFunc(read.Missing, func(gap cievents.Gap) bool {
				return mergewindow.IsMergeOutputCheck(gap.Name) || gap.SuiteID != 0 && own[gap.SuiteID] && !kept[gap.SuiteID]
			})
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
