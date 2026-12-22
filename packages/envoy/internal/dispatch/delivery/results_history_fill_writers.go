package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type historyEvidenceWriter struct {
	pool        *store.Pool
	client      *githubapp.Client
	broker      *events.Broker
	attributor  *Attributor
	branches    Branches
	readBound   time.Duration
	checkPhases map[historyCheck]pmdoc.CheckWhen
}

type historyCheck struct {
	Artifact string `json:"artifact"`
	Block    string `json:"block"`
	Version  int    `json:"version"`
}

func (w *historyEvidenceWriter) checkPhase(ctx context.Context, check historyCheck) (pmdoc.CheckWhen, error) {
	if phase, ok := w.checkPhases[check]; ok {
		return phase, nil
	}
	var text string
	if err := w.pool.QueryRow(ctx, `
		select text from document_block_texts
		where artifact_id = $1::uuid and block_id = $2 and version = $3 and text is not null
	`, check.Artifact, check.Block, check.Version).Scan(&text); err != nil {
		return "", fmt.Errorf("read check %s in %s at version %d: %w", check.Block, check.Artifact, check.Version, err)
	}
	tree, err := pmdoc.Parse(text)
	if err != nil {
		return "", fmt.Errorf("parse stored check %s in %s at version %d: %w", check.Block, check.Artifact, check.Version, err)
	}
	node := historyCheckNode(tree, check.Block)
	if node == nil {
		return "", fmt.Errorf("check %s in %s at version %d is not present in its stored text", check.Block, check.Artifact, check.Version)
	}
	phase, _ := pmdoc.CheckOf(node).When()
	if w.checkPhases == nil {
		w.checkPhases = make(map[historyCheck]pmdoc.CheckWhen)
	}
	w.checkPhases[check] = phase
	return phase, nil
}

func historyCheckNode(node *pmdoc.Node, block string) *pmdoc.Node {
	if node.Type == "check" && node.ID() == block {
		return node
	}
	for _, child := range node.Children {
		if found := historyCheckNode(child, block); found != nil {
			return found
		}
	}
	return nil
}

func (w *historyEvidenceWriter) readContext(ctx context.Context) (context.Context, context.CancelFunc) {
	stop, cancel := context.WithTimeoutCause(ctx, w.readBound, errors.New("results history fill GitHub deadline"))
	return WithGitHubDeadline(WithHistoryDeadline(ctx, stop, nil), stop), cancel
}

func (w *historyEvidenceWriter) primeDiscovery(ctx context.Context, repo string) error {
	read, cancel := w.readContext(ctx)
	defer cancel()
	_, _, _, err := repositoryRead(read, w.client, repo)
	return err
}

func (w *historyEvidenceWriter) pull(ctx context.Context, repo string, number int) error {
	complete, merge, base, cause, err := w.pullEvidence(ctx, repo, number)
	if err != nil {
		return err
	}
	if !complete {
		read, cancel := w.readContext(ctx)
		err := w.attributor.RefreshPullRequestHead(read, w.pool, w.client, w.broker, nil, repo, number, time.Now())
		cancel()
		if err != nil {
			return err
		}
		complete, merge, base, cause, err = w.pullEvidence(ctx, repo, number)
		if err != nil {
			return err
		}
		if !complete {
			return historyFillUnread("pull request attribution or merge", cause)
		}
	}
	if merge == "" {
		return nil
	}
	return w.prepareMerge(ctx, repo, number, merge, base)
}

func (w *historyEvidenceWriter) pullEvidence(ctx context.Context, repo string, number int) (complete bool, merge, base, cause string, err error) {
	err = w.pool.QueryRow(ctx, `
		select h.state = 'closed' or (h.checked_at is not null and h.attribution_rule = $3
			and h.attribution_complete and (h.attribution_whole_read_at is not null or h.attribution_source in `+safeSources+`)
			and (h.state <> 'merged' or (h.merged_at is not null and h.base_ref <> '' and nullif(h.merge_commit_sha, '') is not null))),
			case when h.state = 'merged' then coalesce(h.merge_commit_sha, '') else '' end,
			h.base_ref, coalesce(h.attribution_incomplete_cause, '')
		from pull_request_heads h where lower(h.repo) = $1 and h.number = $2
		order by h.event_at desc nulls last, h.checked_at desc nulls last, h.repo limit 1
	`, repo, number, AttributionRuleVersion).Scan(&complete, &merge, &base, &cause)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return complete, merge, base, cause, err
}

func (w *historyEvidenceWriter) discover(ctx context.Context, commit historyCommit) error {
	now := time.Now()
	covered, err := w.hasDurableDiscovery(ctx, commit)
	if err != nil || covered {
		return err
	}
	read, cancel := w.readContext(ctx)
	_, _, err = w.attributor.ReadThroughCommitPulls(read, w.pool, w.client, w.broker, commit.repo, commit.sha, now)
	cancel()
	if err != nil {
		return err
	}
	covered, err = w.hasDurableDiscovery(ctx, commit)
	if err != nil || covered {
		return err
	}
	failure, _, err := ResultsCommitPullFailure(ctx, w.pool, commit.repo, commit.sha)
	if err != nil {
		return err
	}
	return historyFillUnread("commit-to-pull-request discovery", failure.Cause)
}

func (w *historyEvidenceWriter) hasDurableDiscovery(ctx context.Context, commit historyCommit) (bool, error) {
	var covered bool
	err := w.pool.QueryRow(ctx, `
		select exists (select 1 from commit_pull_reads d where (d.repo, d.sha) = ($1, $2)
			and `+historyFillDurableDiscovery+`)
	`, commit.repo, commit.sha).Scan(&covered)
	return covered, err
}

func historyFillUnread(subject, cause string) error {
	if cause == "" {
		return fmt.Errorf("the writer did not store complete %s evidence", subject)
	}
	return fmt.Errorf("the writer did not store complete %s evidence: %s", subject, cause)
}

func (w *historyEvidenceWriter) prepareCommit(ctx context.Context, commit historyCommit) error {
	if !commit.defaultBranch {
		for _, check := range commit.legacyChecks {
			phase, err := w.checkPhase(ctx, check)
			if err != nil {
				return err
			}
			if phase == pmdoc.CheckWhenDefaultBranch {
				commit.defaultBranch = true
				break
			}
		}
	}
	if !commit.defaultBranch {
		return nil
	}
	return w.prepareBranch(ctx, commit.repo, "", commit.sha)
}

func (w *historyEvidenceWriter) prepareBranch(ctx context.Context, repo, branch, sha string) error {
	ctx, cancel := context.WithTimeout(ctx, w.readBound)
	defer cancel()
	if branch == "" {
		var err error
		branch, err = w.defaultBranch(ctx, repo)
		if err != nil {
			return err
		}
	}
	return PrepareResultsBranchAnswer(ctx, w.pool, w.client, repo, branch, sha)
}

func (w *historyEvidenceWriter) defaultBranch(ctx context.Context, repo string) (string, error) {
	branch, _, err := ResultsDefaultBranch(ctx, w.pool, repo)
	if !errors.Is(err, errDefaultBranchNotRecorded) {
		return branch, err
	}
	now := time.Now()
	branch, state, err := w.branches.DefaultBranchOf(ctx, w.client, repo, now)
	if err != nil {
		return "", err
	}
	if state != RepositoryReadable || branch == "" {
		return "", errDefaultBranchNotRecorded
	}
	if err := RecordResultsDefaultBranch(ctx, w.pool, repo, branch, now); err != nil {
		return "", err
	}
	branch, _, err = ResultsDefaultBranch(ctx, w.pool, repo)
	return branch, err
}

// Prepare the latest merge on each applicable base. Page over distinct commits
// without holding rows or a transaction open during the comparisons. The
// writers reuse proved pairs and current branch answers after an interruption.
func (w *historyEvidenceWriter) prepareMerge(ctx context.Context, repo string, number int, merge, base string) error {
	if !commitid.Valid(merge) || commitid.Zero(merge) {
		return errors.New("the writer did not record a full merge commit")
	}
	const pageSize = 64
	for after := ""; ; {
		rows, err := w.pool.Query(ctx, `
			with linked as (
				select l.issue_key, p.part[3]::int as number,
					lower(p.part[1] || '/' || p.part[2]) as repo
				from issue_external_links l
				cross join lateral (select regexp_match(l.url, '`+pullRequestURLPattern+`') as part) p
				where p.part is not null and p.part[2] not in ('.', '..')
			), relevant as (
				select h.issue_key, false as external from pull_request_heads h
				where lower(h.repo) = $1 and h.number = $2 and h.issue_key is not null
				union
				select issue_key, true from linked where repo = $1 and number = $2
			)
			select lower(r.commit_sha),
				coalesce(bool_or(r.comparison_phase = 'after_merge'), false),
				coalesce(bool_or(r.comparison_phase = 'default_branch'), false),
				`+historyFillLegacyChecks+`
			from relevant s join check_results r on r.check_issue_key = s.issue_key
			where (r.comparison_phase is null or r.comparison_phase in ('after_merge', 'default_branch'))
				and lower(r.commit_sha) > $3
				and ((not s.external and r.commit_repo is null) or lower(r.commit_repo) = $1)
				and $2 = (
					select number from pull_request_heads
					where lower(repo) = $1 and state = 'merged' and base_ref = $5
						and (not s.external and issue_key = s.issue_key or s.external and exists (
							select 1 from linked l where l.issue_key = s.issue_key
								and l.repo = $1 and l.number = pull_request_heads.number
						))
					order by `+NewestMergeFirst+` limit 1
				)
			group by 1 order by 1 limit $4
		`, repo, number, after, pageSize, base)
		if err != nil {
			return err
		}
		type mergeResult struct {
			sha                  string
			after, defaultBranch bool
			legacyChecks         []historyCheck
		}
		results, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeResult, error) {
			var result mergeResult
			err := row.Scan(&result.sha, &result.after, &result.defaultBranch, &result.legacyChecks)
			return result, err
		})
		if err != nil {
			return err
		}
		for _, result := range results {
			for _, check := range result.legacyChecks {
				phase, err := w.checkPhase(ctx, check)
				if err != nil {
					return err
				}
				result.after = result.after || phase == pmdoc.CheckWhenAfterMerge
				result.defaultBranch = result.defaultBranch || phase == pmdoc.CheckWhenDefaultBranch
			}
			if !result.after && !result.defaultBranch {
				continue
			}
			sha := result.sha
			if err := w.prepareBranch(ctx, repo, "", sha); err != nil {
				return err
			}
			if result.after {
				if err := w.prepareBranch(ctx, repo, base, sha); err != nil {
					return err
				}
			}
			if sha != merge {
				answer, err := w.branches.CommitHolds(ctx, w.pool, w.client, repo, sha, merge, time.Now())
				if err != nil {
					return err
				}
				if answer == HoldUnknown {
					return errors.New("the writer did not store a complete merge comparison")
				}
			}
		}
		if len(results) < pageSize {
			return nil
		}
		after = results[len(results)-1].sha
	}
}
