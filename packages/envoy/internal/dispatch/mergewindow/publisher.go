package mergewindow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type PublicationTables struct{ Verdicts, Attempts string }

var (
	WindowTables     = PublicationTables{"merge_window_verdicts", "merge_window_post_attempts"}
	CheckRunTables   = PublicationTables{"check_run_verdicts", "check_run_post_attempts"}
	windowJournal    = publicationJournal{WindowTables, checknames.MergeWindowCheck, "dispatch: merge window:"}
	legacyJournalSQL = strings.NewReplacer("/*check*/", "", "/*a.check*/", "", "/*h.check*/", "")
)

type publicationJournal struct {
	tables    PublicationTables
	checkName string
	logPrefix string
}

func (j publicationJournal) named() bool { return j.tables == CheckRunTables }

// Scope markers keep the legacy SQL unchanged without allowing a check name to become SQL.
func (j publicationJournal) bind(query string, args []any) (string, []any) {
	if !j.named() {
		return legacyJournalSQL.Replace(query), args
	}
	bind := "=$" + strconv.Itoa(len(args)+1)
	return strings.NewReplacer(
		"merge_window_verdicts", j.tables.Verdicts, "merge_window_post_attempts", j.tables.Attempts,
		"/*check*/", " and check_name"+bind, "/*a.check*/", " and a.check_name"+bind, "/*h.check*/", " and h.check_name"+bind,
	).Replace(query), append(args, j.checkName)
}

func (j publicationJournal) exec(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, query string, args ...any) (pgconn.CommandTag, error) {
	query, args = j.bind(query, args)
	return q.Exec(ctx, query, args...)
}

func (j publicationJournal) query(ctx context.Context, q store.Queryer, query string, args ...any) (pgx.Rows, error) {
	query, args = j.bind(query, args)
	return q.Query(ctx, query, args...)
}

func (j publicationJournal) channel() string {
	if j.named() {
		return "dispatch_verification_owed"
	}
	return MergeWindowChannel
}

// The window passes its original statement at each call site to preserve its exact SQL text.
func (j publicationJournal) storeVerdict(ctx context.Context, tx pgx.Tx, repo, head string, row verdictRow, windowSQL string) error {
	if j.named() {
		_, err := tx.Exec(ctx, `insert into check_run_verdicts
			(repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed,decision_revision,app_id,completed_at)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			on conflict (repo,head_sha,check_name) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
				title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed,
				decision_revision=excluded.decision_revision, app_id=excluded.app_id, completed_at=excluded.completed_at`,
			repo, head, j.checkName, row.id, row.conclusion, row.title, row.summary, row.postedAt, row.confirmed, row.revision, row.appID, row.completedAt)
		return err
	}
	_, err := tx.Exec(ctx, windowSQL,
		repo, head, row.id, row.conclusion, row.title, row.summary, row.postedAt, row.confirmed)
	return err
}

func (j publicationJournal) readNamedVerdicts(ctx context.Context, lease *pgxpool.Conn, repo string, appID int64, heads []string) (map[string]verdictRow, error) {
	rows, err := lease.Query(ctx, `select v.head_sha, v.check_run_id, v.conclusion, v.title, v.summary_sha256,
		v.confirmed and not exists (select 1 from check_run_post_attempts a
			where a.repo=v.repo and a.head_sha=v.head_sha and a.check_name=v.check_name and a.unresolved and a.creates_run
				and a.received_run_id>v.check_run_id), v.posted_at, v.decision_revision, v.completed_at
		from check_run_verdicts v where v.repo=$1 and v.check_name=$2 and v.app_id=$3 and v.head_sha=any($4::text[])`, repo, j.checkName, appID, heads)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	row := verdictRow{appID: appID}
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary, &row.confirmed, &row.postedAt, &row.revision, &row.completedAt}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}

type HeadPost struct {
	Head, Conclusion, Title, Summary string
	Revision                         int64
	Current                          func(ctx context.Context, q store.Queryer) (bool, error)
}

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
	j := publicationJournal{p.Tables, p.CheckName, prefix}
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
	reads := publicationReadBudget{remaining: publicationReadsPerPass, appID: p.appID}
	unread, observed := j.observePublications(e, ctx, lease, repo, owner, name, token, heads, rows, m.now, &reads)
	groups, err := liveGroupHeads(ctx, lease, repo, heads)
	if err != nil {
		return PublishOutcome{}, err
	}
	pass := &publication{member: m, lease: lease, all: observed, journal: j, appID: p.appID}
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
			if j.checkName == checknames.DispatchVerificationCheck && row.completedAt == nil {
				if reads.remaining == 0 {
					pass.all = false
					continue
				}
				row.completedAt, err = j.readCompletion(e, m, post.Head, row.id, &reads)
				if err != nil {
					pass.all = false
					var status *githubapp.StatusError
					if errors.As(err, &status) && (status.Status == http.StatusNotFound || status.Status == http.StatusGone) {
						// As for a PATCH returning 404 or 410, replace the missing run on the next pass.
						_, err = lease.Exec(ctx, `delete from check_run_verdicts
							where repo=$1 and head_sha=$2 and check_name=$3 and check_run_id=$4`, repo, post.Head, j.checkName, row.id)
					}
					if err != nil {
						pass.err = errors.Join(pass.err, err)
					}
					continue
				}
			}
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
	slices.SortStableFunc(pass.patches, failureFirst)
	pass.left = len(pass.patches) + len(pass.creates)
	firstOrdinary := slices.IndexFunc(pass.creates, func(c change) bool { return !c.group })
	if firstOrdinary < 0 {
		firstOrdinary = len(pass.creates)
	}
	groupCreates, ordinaryCreates := pass.creates[:firstOrdinary], pass.creates[firstOrdinary:]
	for _, writes := range [][]change{groupCreates, pass.patches, ordinaryCreates} {
		for _, change := range writes {
			if pass.stopped {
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

// readCompletion supplies the timestamp for a run whose journal predates the completion column.
func (j publicationJournal) readCompletion(e *Evaluator, m *member, head string, id int64, reads *publicationReadBudget) (*time.Time, error) {
	path := githubapp.RepoPath(m.owner, m.name) + "/check-runs/" + strconv.FormatInt(id, 10)
	body, err := e.readPublicationPage(m.ctx, m.token, path, reads)
	if err != nil {
		return nil, err
	}
	var run struct {
		publicationRun
		CompletedAt *time.Time `json:"completed_at"`
	}
	if err := json.Unmarshal(body, &run); err != nil {
		return nil, err
	}
	if run.ID != id || !j.matches(run.publicationRun, head, reads.appID) || run.CompletedAt == nil || run.CompletedAt.IsZero() {
		return nil, fmt.Errorf("GitHub did not identify a completion time for check run %d at %s", id, head)
	}
	return run.CompletedAt, nil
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
