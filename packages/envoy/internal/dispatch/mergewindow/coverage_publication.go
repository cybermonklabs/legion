package mergewindow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type coverageRevocation struct {
	RepositoryID int64  `json:"repository_id"`
	CheckRun     int64  `json:"check_run"`
	FailureRun   int64  `json:"failure_run"`
	Input        string `json:"input"`
	Title        string `json:"title"`
	Summary      string `json:"summary"`
}

type coverageWriteIntent struct {
	PreviousRun int64               `json:"previous_run"`
	Conclusion  string              `json:"conclusion"`
	Title       string              `json:"title"`
	Summary     string              `json:"summary"`
	SummaryHash string              `json:"summary_hash"`
	Revocation  *coverageRevocation `json:"revocation,omitempty"`
}

func (c change) coverageWriteIntent() *coverageWriteIntent {
	if c.coverageRevocation == nil {
		return nil
	}
	intent := &coverageWriteIntent{PreviousRun: c.row.id, Conclusion: c.verdict.Conclusion,
		Title: c.verdict.Title, Summary: c.verdict.Summary, SummaryHash: c.summary}
	if c.revokes {
		intent.Revocation = c.coverageRevocation
	}
	return intent
}

func statusCoverageInput(build string, s Snapshot) (map[string]int64, string) {
	if !s.EventCIEvidence || !slices.Contains(s.RequiredChecks, checknames.MergeWindowCheck) {
		return nil, ""
	}
	var lost map[string]int64
	var before []PullRequest
	for i, p := range s.PullRequests {
		prior := p.statusCoverage
		if prior == nil {
			continue
		}
		if before == nil {
			before = slices.Clone(s.PullRequests)
			lost = make(map[string]int64)
		}
		for context, id := range prior.Statuses {
			if slices.Contains(s.RequiredChecks, context) && len(s.Rules.CheckApps[context]) == 0 {
				lost[p.Head] = joinCoverageRepositoryID(lost[p.Head], id)
			}
		}
		old := prior.Pull
		p.ChecksHead, p.RequiredCheckStart = old.ChecksHead, old.RequiredCheckStart
		p.FailedChecks, p.PassedChecks, p.RunningChecks = old.FailedChecks, old.PassedChecks, old.RunningChecks
		p.SuccessfulChecks, p.NotPassedChecks = old.SuccessfulChecks, old.NotPassedChecks
		p.CheckRuns, p.Statuses = old.CheckRuns, old.Statuses
		p.Unread, p.UnreadCauses = old.Unread, old.UnreadCauses
		before[i] = p
	}
	if before == nil {
		return nil, ""
	}
	s.PullRequests = before
	return lost, fingerprintOf(build, s)
}

func joinCoverageRepositoryID(a, b int64) int64 {
	switch {
	case a == 0:
		return b
	case b == 0 || a == b:
		return a
	default:
		return -1
	}
}

func (e *Evaluator) publishStatusCoverage(lease *pgxpool.Conn, m *member) bool {
	completed := m.state.completed
	lossOnly := completed != "" && m.coverageInput == completed
	restored := m.state.coverageRevoked && completed != "" && m.fingerprint == completed
	if (!lossOnly && !restored) || m.state.observe || m.state.pending != "" {
		return false
	}
	rows, err := windowJournal.readVerdicts(m.ctx, lease, m.repo, 0, nil)
	if err != nil {
		m.log.Error("dispatch: merge window: read verdicts for status coverage", "error", err)
		m.wake = sooner(m.wake, m.now.Add(PassInterval))
		return true
	}
	seen := make(map[string]bool)
	p := &publication{member: m, lease: lease, journal: windowJournal, all: true}
	var repositoryID int64
	for _, pr := range m.snapshot.PullRequests {
		if seen[pr.Head] {
			continue
		}
		row := rows[pr.Head]
		id, covered := m.lostStatuses[pr.Head]
		var c change
		switch {
		case lossOnly && covered && row.conclusion == "success" && row.confirmed:
			var priorSummary string
			if summarySHA(row.checkSummary) == row.summary {
				priorSummary = row.checkSummary
			}
			c = change{row: row, create: true, revokes: true, reason: "a confirmed loss covers a required status",
				verdict: HeadVerdict{Head: pr.Head, Conclusion: "failure", Rank: pr.Rank,
					Title: statusCoverageFailureTitle, Summary: statusCoverageFailureSummary},
				coverageRevocation: &coverageRevocation{RepositoryID: id, CheckRun: row.id,
					Input: completed, Title: row.title, Summary: priorSummary}}
		case restored && row.coverageRevocation.matches(row, completed) && pr.ChecksHead == pr.Head:
			prior := row.coverageRevocation
			id = prior.RepositoryID
			summary := prior.Summary
			if summary == "" {
				summary = fmt.Sprintf("Dispatch has restored the CI coverage for the [previous successful judgment](https://github.com/%s/runs/%d).", m.repo, prior.CheckRun)
			}
			c = change{row: row, create: true, reason: "coverage restored for the same input",
				verdict:            HeadVerdict{Head: pr.Head, Conclusion: "success", Rank: pr.Rank, Title: prior.Title, Summary: summary},
				coverageRevocation: prior,
				current: func(ctx context.Context, q store.Queryer) (bool, error) {
					var current bool
					err := q.QueryRow(ctx, `select exists (
						select from pull_request_event_window_checks c join pull_request_heads h
						  on lower(h.repo)=lower(c.repo) and h.number=c.number and h.head_sha=c.head_sha
						cross join ci_lane_serving mode
						where c.repo=$1 and c.number=$2 and c.head_sha=$3 and h.state='open' and mode.serving
						  and not c.unread and ci_window_evidence_current(c.repo,c.head_sha,c.settlement))`,
						m.repo, pr.Number, pr.Head).Scan(&current)
					return current, err
				}}
		default:
			continue
		}
		seen[pr.Head] = true
		repositoryID = joinCoverageRepositoryID(repositoryID, id)
		c.summary = summarySHA(c.verdict.Summary)
		p.creates = append(p.creates, c)
	}
	if !lossOnly && len(p.creates) == 0 {
		return false
	}
	e.coverageBotEvaluation(lease, m)
	if len(p.creates) == 0 || m.now.Before(m.state.mintRetryAt) {
		return true
	}
	if repositoryID < 0 || repositoryID == 0 && m.token == "" {
		m.log.Warn("dispatch: merge window: no proven repository identity for status coverage")
		return true
	}
	if repositoryID > 0 {
		for _, c := range p.creates {
			if c.coverageRevocation != nil {
				c.coverageRevocation.RepositoryID = repositoryID
			}
		}
	}
	p.left = len(p.creates)
	p.cost.heads = p.left
	mint := func(ctx context.Context, owner, repo string) (string, time.Time, error) {
		return e.GitHub.RepositoryChecksTokenForCoverage(ctx, owner, repo, repositoryID)
	}
	m.token, err = e.repoToken(m.ctx, m.owner, m.name, m.repo, &e.checkTokens, mint)
	if err != nil {
		e.logMintFailure(m.log, m.repo, err)
		retry := e.boundMintFailure(m.repo, err, m.now, m.state.failures)
		e.recordMintRetry(lease, m, &retry)
		m.wake = sooner(m.wake, retry)
		return true
	}
	if !m.state.mintRetryAt.IsZero() {
		e.recordMintRetry(lease, m, nil)
	}
	e.publish([]*publication{p})
	m.logIfCalled()
	m.wake = sooner(m.wake, p.due)
	return true
}

func (r *coverageRevocation) matches(row verdictRow, input string) bool {
	return r != nil && r.Input == input && r.matchesFailure(row)
}

func (r *coverageRevocation) matchesFailure(row verdictRow) bool {
	return r != nil && r.FailureRun == row.id && row.conclusion == "failure" &&
		row.confirmed && row.title == statusCoverageFailureTitle && row.summary == summarySHA(statusCoverageFailureSummary)
}

func (m *member) keepsCoverageFailure(c change) bool {
	v := c.verdict
	if _, lost := m.lostStatuses[v.Head]; !lost || !c.row.coverageRevocation.matchesFailure(c.row) ||
		v.Conclusion != unreadConclusion || len(v.PullRequests) == 0 {
		return false
	}
	return !slices.ContainsFunc(v.PullRequests, func(p PullRequestVerdict) bool {
		return !p.onlyOwnChecksUnread
	})
}

const statusCoverageFailureTitle = "Not judged: a required status lost CI coverage"
const statusCoverageFailureSummary = "A confirmed CI delivery loss covers a required status at this head. Dispatch must restore coverage before this check can pass."

func (e *Evaluator) coverageBotEvaluation(lease *pgxpool.Conn, m *member) {
	if !e.needsInputJudgement(m.repo, m.fingerprint) {
		return
	}
	w := newWindow(m.snapshot)
	evaluation := w.evaluate(e.memo(m.repo, m.snapshot.BaseSHA).answers)
	evaluation.InputFingerprint = m.fingerprint
	evaluation.WaitingForStatusCoverage = m.coverageInput == m.state.completed && m.fingerprint != m.state.completed
	if err := lease.QueryRow(m.ctx, `select nextval('merge_window_judgements'), clock_timestamp()`).Scan(&evaluation.Judgement, &evaluation.PassAt); err != nil {
		m.log.Error("dispatch: merge window: record the bot's coverage judgement", "error", err)
		return
	}
	e.OnEvaluation(m.ctx, m.repo, m.snapshot, evaluation)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.botInputs == nil {
		e.botInputs = make(map[string]string)
	}
	e.botInputs[m.repo] = m.fingerprint
}
