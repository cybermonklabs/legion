//go:build testhooks

package mergewindow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type HeadPost struct {
	Head, Conclusion, Title, Summary string
	Revision                         int64
	Current                          func(ctx context.Context, q store.Queryer) (bool, error)
}

type PublicationTables struct{ Verdicts, Attempts string }

var CheckRunTables = PublicationTables{"check_run_verdicts", "check_run_post_attempts"}

type CheckPublisher struct {
	Pool      *store.Pool
	GitHub    *githubapp.Client
	CheckName string
	Tables    PublicationTables
	LogPrefix string
	Log       *slog.Logger
	Clock     clock.Clock

	once      sync.Once
	evaluator *Evaluator
	appID     int64 // The caller serializes publication under its write lease.
}

type PublishOutcome struct {
	Created, Updated, Patched, Kept, Superseded int
	RetryAt                                     time.Time
	Complete                                    bool
}

// Publish consumes one repository's decisions under the caller's publication lease. An owed
// decision remains retryable until its write and journal agree, even if another head was posted.
// Each head must occur at most once: planning reads each head's journal before any runs are sent.
func (p *CheckPublisher) Publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []HeadPost) (PublishOutcome, error) {
	if len(posts) == 0 {
		return PublishOutcome{Complete: true}, nil
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || p.Tables != CheckRunTables || p.CheckName == "" || p.Pool == nil || lease == nil || p.GitHub == nil {
		return PublishOutcome{}, errors.New("check publication needs a repository, check, named journal, GitHub client and database lease")
	}
	heads := make([]string, len(posts))
	seen := make(map[string]struct{}, len(posts))
	for i, post := range posts {
		if post.Conclusion != "success" && post.Conclusion != "failure" {
			return PublishOutcome{}, fmt.Errorf("invalid conclusion %q for %s", post.Conclusion, post.Head)
		}
		if post.Conclusion == "success" && post.Current == nil {
			return PublishOutcome{}, fmt.Errorf("check publication of a success at %s needs a current decision check", post.Head)
		}
		if _, duplicate := seen[post.Head]; duplicate {
			return PublishOutcome{}, fmt.Errorf("check publication batch repeats head %q", post.Head)
		}
		seen[post.Head] = struct{}{}
		heads[i] = post.Head
	}
	prefix := p.LogPrefix
	if prefix == "" {
		prefix = "dispatch: check publisher:"
	}
	j := publicationJournal{checkName: p.CheckName, logPrefix: prefix, createsTakeHalf: true, everyWriteHolds: true}
	p.once.Do(func() { p.evaluator = &Evaluator{Pool: p.Pool, GitHub: p.GitHub, Log: p.Log, Clock: p.Clock} })
	e := p.evaluator
	m := &member{ctx: ctx, repo: repo, owner: owner, name: name, now: e.clock().Now(), log: e.log().With("repo", repo, "check_name", p.CheckName)}
	token, due, err := p.token(e, m)
	if err != nil {
		return PublishOutcome{RetryAt: due}, err
	}
	m.token = token
	rows, err := j.readVerdicts(ctx, lease, repo, p.appID, heads)
	if err != nil {
		return PublishOutcome{}, err
	}
	pass := &publication{member: m, lease: lease, journal: j, appID: p.appID}
	reads := publicationReadBudget{remaining: publicationReadsPerPass, appID: p.appID}
	unread, observed := j.observePublications(e, ctx, lease, repo, owner, name, func() string { return p.renew(e, pass) }, heads, rows, m.now, &reads)
	pass.all = observed
	if pass.stopped {
		return PublishOutcome{RetryAt: pass.due}, pass.err
	}
	groups, err := liveGroupHeads(ctx, lease, repo, heads)
	if err != nil {
		return PublishOutcome{}, err
	}
	for _, post := range posts {
		row := rows[post.Head]
		if unread[post.Head] && (row.id == 0 || post.Conclusion == "success") {
			continue
		}
		summary := summarySHA(post.Summary)
		switch {
		case row.id == 0:
			pass.creates = append(pass.creates, namedChange(post, row, summary, groups[post.Head], true, false))
		case !row.confirmed || row.conclusion != post.Conclusion:
			pass.patches = append(pass.patches, namedChange(post, row, summary, groups[post.Head], false, true))
		case row.title != post.Title || row.summary != summary:
			pass.patches = append(pass.patches, namedChange(post, row, summary, groups[post.Head], false, false))
		default:
			if row.revision != post.Revision {
				if post.Conclusion == "success" {
					current, err := post.Current(ctx, lease)
					if err != nil {
						return PublishOutcome{}, err
					}
					if !current {
						pass.superseded++
						continue
					}
				}
				if _, err := lease.Exec(ctx, `update check_run_verdicts set decision_revision=$4
					where repo=$1 and head_sha=$2 and check_name=$3 and check_run_id=$5`, repo, post.Head, j.checkName, post.Revision, row.id); err != nil {
					return PublishOutcome{}, err
				}
			}
			pass.cost.kept++
		}
	}
	// Live groups have already entered the queue. Ordinary updates may use the full limit,
	// so send a group's new run before both the update and first-create backlogs.
	slices.SortStableFunc(pass.creates, func(a, b change) int {
		if order := falseFirst(!a.group, !b.group); order != 0 {
			return order
		}
		return falseFirst(a.verdict.Conclusion != "success", b.verdict.Conclusion != "success")
	})
	slices.SortStableFunc(pass.patches, func(a, b change) int {
		return cmp.Or(writeOrder(a, b, j.createsTakeHalf), failureFirst(a, b))
	})
	pass.left = len(pass.patches) + len(pass.creates)
	firstOrdinary := slices.IndexFunc(pass.creates, func(c change) bool { return !c.group })
	if firstOrdinary < 0 {
		firstOrdinary = len(pass.creates)
	}
	groupCreates, ordinaryCreates := pass.creates[:firstOrdinary], pass.creates[firstOrdinary:]
	for _, writes := range [][]change{groupCreates, pass.patches, ordinaryCreates} {
		for _, change := range writes {
			if p.renew(e, pass) == "" {
				break
			}
			e.post(pass, change)
		}
	}
	out := PublishOutcome{Created: pass.cost.created, Updated: pass.updated, Patched: pass.cost.patched, Kept: pass.cost.kept,
		Superseded: pass.superseded, Complete: pass.all, RetryAt: pass.due}
	if !out.Complete && out.RetryAt.IsZero() && pass.err == nil {
		out.RetryAt, err = j.retryPublication(ctx, lease, repo, heads, m.now)
	}
	return out, errors.Join(pass.err, err)
}

func namedChange(post HeadPost, row verdictRow, summary string, group, create, update bool) change {
	return change{verdict: HeadVerdict{Head: post.Head, Conclusion: post.Conclusion, Title: post.Title, Summary: post.Summary},
		row: row, group: group, create: create, update: update,
		summary: summary, revision: post.Revision, current: post.Current}
}

func liveGroupHeads(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string) (map[string]bool, error) {
	rows, err := lease.Query(ctx, `select head_sha from merge_window_merge_groups where repo=$1 and destroyed_at is null and head_sha=any($2::text[])`, repo, heads)
	if err != nil {
		return nil, err
	}
	groups := map[string]bool{}
	var head string
	_, err = pgx.ForEachRow(rows, []any{&head}, func() error { groups[head] = true; return nil })
	return groups, err
}

func (j publicationJournal) retryPublication(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string, now time.Time) (time.Time, error) {
	var next *time.Time
	err := lease.QueryRow(ctx, `select min(coalesce(observe_after, $4)) from check_run_post_attempts
		where repo=$1 and check_name=$2 and head_sha=any($3::text[]) and unresolved`, repo, j.checkName, heads, now.Add(passRetryAfter(0))).Scan(&next)
	if next != nil && next.After(now) {
		return *next, err
	}
	return now.Add(passRetryAfter(0)), err
}

func (p *CheckPublisher) token(e *Evaluator, m *member) (string, time.Time, error) {
	e.mu.Lock()
	failure := e.mintFailures[m.repo]
	e.mu.Unlock()
	if m.now.Before(failure.until) {
		return "", failure.until, failure.err
	}
	var err error
	if p.appID == 0 {
		p.appID = e.GitHub.AppID()
		if p.appID == 0 {
			p.appID, _, err = e.GitHub.AppIdentity(m.ctx)
		}
	}
	var token string
	if err == nil {
		token, err = e.repoToken(m.ctx, m.owner, m.name, m.repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	}
	if err != nil {
		return "", e.boundMintFailure(m.repo, err, e.clock().Now(), failure.tries), err
	}
	if failure.tries > 0 {
		e.mu.Lock()
		delete(e.mintFailures, m.repo)
		e.mu.Unlock()
	}
	return token, time.Time{}, nil
}

func (p *CheckPublisher) renew(e *Evaluator, pass *publication) string {
	if pass.stopped {
		return ""
	}
	token, due, err := p.token(e, pass.member)
	if err != nil {
		pass.err = err
		pass.stop(due)
		return ""
	}
	pass.token = token
	return token
}
