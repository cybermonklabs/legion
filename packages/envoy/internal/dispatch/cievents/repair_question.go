package cievents

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// QuestionCaller is the caller kind of the repair's questions about the suites of commits, apart from
// RepairCaller. The pass's bounds and the stop at CIRepairUsedCeiling count both together.
const QuestionCaller = "ci_repair_question"

const (
	commitsPerQuestion = 50
	commitSuites       = "commit_suites"
	suiteCompleted     = "COMPLETED"
	suiteQueued        = "QUEUED"
)

type askedCommit struct {
	silentRow
	suites []int64
	class  questionClass
	after  string
	found  []githubapp.SuiteState
	answer githubapp.CommitSuites
	sentAt time.Time
	proved bool
	// readPending is whether the intake still has to apply answers of a whole read that began after the gap.
	readPending bool
}

func (c *askedCommit) comparable() bool {
	return c.compares != nil && c.answer.Err == nil && c.answer.Known
}

func isActions(suite githubapp.SuiteState) bool {
	return fmt.Sprint(suite.AppID) == contracts.GithubActionsAppID
}

func (c *askedCommit) object() lanerepair.Object {
	return lanerepair.Object{Kind: commitSuites, Repo: c.ref.Repo, HeadSHA: c.ref.SHA}
}

func (c *askedCommit) counts(suite githubapp.SuiteState) bool {
	return isActions(suite) || slices.Contains(c.suites, suite.ID)
}

func (c *askedCommit) runsEnded() (last time.Time, ended bool) {
	for _, suite := range c.found {
		switch {
		case !c.counts(suite):
		case suite.Status != suiteCompleted:
			return time.Time{}, false
		default:
			last = latest(last, suite.UpdatedAt)
		}
	}
	return last, true
}

type questionQueue struct {
	groups    [][]*askedCommit
	openAsked bool
}

func ofOpenHead(c *askedCommit) bool { return c.class == openHead }

func questionsOf(commits []*askedCommit) questionQueue {
	return questionQueue{groups: slices.Collect(slices.Chunk(commits, commitsPerQuestion))}
}

func (q *questionQueue) lead(r *installationReads) (*askedCommit, bool) {
	if !q.openAsked && r.taken().questions == QuestionsPerPass-1 {
		if at := slices.IndexFunc(q.groups, func(group []*askedCommit) bool { return slices.ContainsFunc(group, ofOpenHead) }); at > 0 {
			q.groups = slices.Insert(slices.Delete(slices.Clone(q.groups), at, at+1), 0, q.groups[at])
		}
	}
	for len(q.groups) != 0 {
		q.groups[0] = slices.DeleteFunc(q.groups[0], func(c *askedCommit) bool { return r.repos[c.ref.Repo] == repoUnreadable })
		if len(q.groups[0]) != 0 {
			return q.groups[0][0], true
		}
		q.groups = q.groups[1:]
	}
	return nil, false
}

func (s *RepairStep) askGroup(ctx context.Context, p *repairPass, sc *accountScan) {
	r, q := sc.reads, &sc.questions
	for _, c := range slices.Clone(q.groups[0]) {
		if o := c.object(); !r.ready(o) {
			if state, deferred := s.readable(ctx, p, r, o); deferred || state == repoLimitFull {
				return
			}
		}
	}
	if _, any := q.lead(r); !any {
		return
	}
	group := q.groups[0]
	sentAt := s.now()
	for _, c := range group {
		if c.sentAt.IsZero() {
			c.sentAt = sentAt
		}
	}
	answers, sent, err := s.suitesOf(r.ctx, group)
	switch {
	case err != nil && r.deferred(err):
		return
	case !sent:
		s.log().Warn("dispatch ci repair: a question about the suites of commits did not go out", "account", r.account, "commits", len(group), "error", err)
		q.groups = q.groups[1:]
		return
	}
	p.silent.queries.Add(1)
	q.groups, q.openAsked = q.groups[1:], q.openAsked || slices.ContainsFunc(group, ofOpenHead)
	if err != nil && len(group) > 1 {
		half := (len(group) + 1) / 2
		q.groups = slices.Insert(q.groups, 0, group[:half], group[half:])
		s.log().Warn("dispatch ci repair: a question about the suites of commits failed; its halves go next", "account", r.account, "commits", len(group), "error", err)
		return
	}
	at := s.now()
	var decided []*askedCommit
	for i, c := range group {
		answer := githubapp.CommitSuites{Err: err}
		if err == nil {
			answer = answers[i]
		}
		if c.found = append(c.found, answer.Suites...); answer.Err == nil && answer.Next != "" {
			c.after = answer.Next
			q.groups = slices.Insert(q.groups, 0, []*askedCommit{c})
			continue
		}
		c.answer = answer
		if answer.Err != nil {
			s.log().Warn("dispatch ci repair: GitHub did not answer for a commit's suites", "repo", c.ref.Repo, "head_sha", c.ref.SHA, "error", answer.Err)
		}
		decided = append(decided, c)
	}
	if err := s.compare(ctx, p.silent, decided); err != nil {
		sc.err = errors.Join(sc.err, fmt.Errorf("compare %d commits with the record: %w", len(decided), err))
		return
	}
	rows := make([]silentRow, len(decided))
	var ended []silentRow
	var compared []comparison
	for i, c := range decided {
		if c.compares != nil {
			compared = append(compared, comparison{ref: c.ref, asked: c.sentAt, proved: c.proved})
		}
		c.answered(at, s.Waits.G)
		rows[i] = c.silentRow
		if step, due := c.next(s.Waits); step == readWhole && !due.After(at) && (c.held || c.requested || p.silent.requests[c.ref] || c.compares != nil) {
			ended = append(ended, c.silentRow)
		}
	}
	if err := s.storeSilent(ctx, rows, func(ctx context.Context, tx pgx.Tx) error { return storeComparisons(ctx, tx, p.silent.gapTo, compared) }); err != nil {
		sc.err = errors.Join(sc.err, fmt.Errorf("store the answers about %d commits: %w", len(decided), err))
		return
	}
	p.silent.asked.Add(int64(len(decided)))
	reads, err := s.oweWhole(ctx, ended)
	if err != nil {
		sc.err = errors.Join(sc.err, err)
		return
	}
	sc.owe(reads)
}

func (c *askedCommit) answered(at time.Time, grace time.Duration) {
	followsRead := c.askNext
	c.askNext = false
	if c.firstAsked == nil {
		c.firstAsked = &at
	}
	c.asked = &at
	switch last, ended := c.runsEnded(); {
	case c.answer.Err != nil:
	case !c.answer.Known:
		c.wholeReads, c.readAt, c.refused = wholeReadsPerMessage, &at, http.StatusNotFound
	case c.compares != nil && !c.proved && c.readPending:
		c.ended, c.askNext = nil, true
	case ended:
		c.ended = new(latest(at, last.Add(grace)))
	case c.compares != nil && !c.proved && !followsRead:
		c.ended = &at
	default:
		c.ended = nil
	}
	if c.proved {
		c.compares = nil
	}
}

func (s *RepairStep) storeSilent(ctx context.Context, commits []silentRow, also ...func(context.Context, pgx.Tx) error) error {
	if len(commits) == 0 {
		return nil
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), owedReportTimeout)
	defer cancel()
	return duty.WriteFenced(write, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for _, c := range commits {
			batch.Queue(`update ci_silent_commits set first_asked_at = $3, asked_at = $4, ended_at = $5, whole_reads = $6, whole_read_at = $7,
				refused_status = nullif($8, 0), compares_from = $9, ask_next = $10 where repo = $1 and head_sha = $2`,
				c.ref.Repo, c.ref.SHA, c.firstAsked, c.asked, c.ended, c.wholeReads, c.readAt, c.refused, c.compares, c.askNext)
		}
		if err := tx.SendBatch(write, batch).Close(); err != nil {
			return err
		}
		for _, store := range also {
			if err := store(write, tx); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *RepairStep) suitesOf(ctx context.Context, group []*askedCommit) (answers []githubapp.CommitSuites, sent bool, err error) {
	ctx = githubrate.WithCaller(ctx, QuestionCaller)
	asked := make([]githubapp.SuitesAsked, len(group))
	for i, c := range group {
		owner, name, _ := strings.Cut(c.ref.Repo, "/")
		asked[i] = githubapp.SuitesAsked{Owner: owner, Repo: name, SHA: c.ref.SHA, After: c.after}
	}
	token, err := s.Publisher.GitHub.RepositoryToken(ctx, asked[0].Owner, asked[0].Repo)
	if err != nil {
		return nil, false, err
	}
	ctx, attempt := githubreads.Begin(ctx, githubreads.Read(QuestionCaller))
	answers, status, err := s.Publisher.GitHub.SuitesOfCommits(ctx, token, asked)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("GitHub answered HTTP %d", status)
	}
	sent, _, _ = attempt.Outcome()
	return answers, sent && !attempt.LastRefused(), err
}
