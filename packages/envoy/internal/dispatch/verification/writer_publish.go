package verification

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type headPost struct {
	mergewindow.HeadPost
	PRs []pullRevision
}

type pullRevision struct {
	Number   int
	Revision int64
}

type loggedRun struct {
	id                         int64
	appID                      int64
	conclusion, title, summary string
	revision                   int64
	receiptRevision, handoffID int64
	prs                        []pullRevision
	logged                     bool
}

func (run loggedRun) carries(appID int64, post mergewindow.HeadPost) bool {
	return run.appID == appID && run.conclusion == post.Conclusion && run.title == post.Title &&
		run.summary == summarySHA256(post.Summary) && run.revision == post.Revision
}

func (w *Writer) publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []headPost) (mergewindow.PublishOutcome, error) {
	if len(posts) == 0 {
		return mergewindow.PublishOutcome{Complete: true}, nil
	}
	if err := pgx.BeginFunc(ctx, lease, func(tx pgx.Tx) error {
		for _, post := range posts {
			if _, err := tx.Exec(ctx, `
				insert into verification_handed_posts (repo, head_sha, app_id, conclusion, title, summary_sha256, decision_revision, pull_revisions)
				values ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)
				on conflict (repo, head_sha, app_id, conclusion, title, summary_sha256, decision_revision) do nothing`,
				repo, post.Head, w.AppID, post.Conclusion, post.Title, summarySHA256(post.Summary), post.Revision, post.PRs); err != nil {
				return fmt.Errorf("record the post to hand at %s: %w", post.Head, err)
			}
		}
		return nil
	}); err != nil {
		return mergewindow.PublishOutcome{}, err
	}
	batch := make([]mergewindow.HeadPost, len(posts))
	for i, post := range posts {
		batch[i] = post.HeadPost
		batch[i].Current = func(ctx context.Context, q store.Queryer) (bool, error) {
			if err := w.bindPostAttempt(ctx, lease, repo, post.HeadPost); err != nil {
				return false, err
			}
			return post.Current(ctx, q)
		}
	}
	return w.Publisher.Publish(ctx, lease, repo, batch)
}

func (w *Writer) bindPostAttempt(ctx context.Context, lease *pgxpool.Conn, repo string, post mergewindow.HeadPost) error {
	_, err := lease.Exec(ctx, `
		update verification_handed_posts h set attempt_id = a.id
		from (select id from check_run_post_attempts
			where repo = $1 and head_sha = $2 and check_name = $3 and unresolved
			order by id desc limit 1) a
		where (h.repo, h.head_sha, h.app_id, h.conclusion, h.title, h.summary_sha256, h.decision_revision)
			= ($1, $2, $4, $5, $6, $7, $8)`,
		repo, post.Head, checknames.DispatchVerificationCheck, w.AppID,
		post.Conclusion, post.Title, summarySHA256(post.Summary), post.Revision)
	if err != nil {
		return fmt.Errorf("record the send attempt at %s: %w", post.Head, err)
	}
	return nil
}

func (w *Writer) logPosted(ctx context.Context, lease *pgxpool.Conn, repo, head string, run loggedRun) error {
	if run.handoffID == 0 {
		return nil
	}
	if run.logged {
		_, err := lease.Exec(ctx, `delete from verification_handed_posts where id = $1`, run.handoffID)
		return err
	}
	prs := run.prs
	if len(prs) == 0 {
		prs = []pullRevision{{Revision: run.receiptRevision}}
	}
	for _, pr := range prs {
		w.log().Info("dispatch: verification: posted the check run", "repository", repo, "pr", pr.Number, "head", head,
			"check_run_id", run.id, "conclusion", run.conclusion, "revision", pr.Revision)
	}
	return pgx.BeginFunc(ctx, lease, func(tx pgx.Tx) error {
		var inserted int
		err := tx.QueryRow(ctx, `
			insert into verification_logged_runs as l (repo, head_sha, check_run_id, conclusion, title, summary_sha256, decision_revision)
			values ($1, $2, $3, $4, $5, $6, $7)
			on conflict (repo, head_sha) do update set check_run_id = excluded.check_run_id, conclusion = excluded.conclusion,
				title = excluded.title, summary_sha256 = excluded.summary_sha256, decision_revision = excluded.decision_revision
			where (l.check_run_id, l.conclusion, l.title, l.summary_sha256, l.decision_revision)
				is distinct from (excluded.check_run_id, excluded.conclusion, excluded.title, excluded.summary_sha256, excluded.decision_revision)
			returning 1`, repo, head, run.id, run.conclusion, run.title, run.summary, run.receiptRevision).Scan(&inserted)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("record the logged run at %s: %w", head, err)
		}
		_, err = tx.Exec(ctx, `delete from verification_handed_posts where id = $1`, run.handoffID)
		return err
	})
}

func readPublishedRuns(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string) (map[string]loggedRun, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	entries, err := queryPublishedRuns(ctx, lease, ` and v.repo = $2 and v.head_sha = any($3::text[])`,
		checknames.DispatchVerificationCheck, repo, heads)
	if err != nil {
		return nil, err
	}
	runs := make(map[string]loggedRun, len(entries))
	for _, entry := range entries {
		runs[entry.head] = entry.loggedRun
	}
	return runs, nil
}

type publishedRun struct {
	openHead
	loggedRun
}

func queryPublishedRuns(ctx context.Context, q store.Queryer, filter string, args ...any) ([]publishedRun, error) {
	rows, err := q.Query(ctx, `
		select v.repo, v.head_sha, v.check_run_id, v.app_id, v.conclusion, v.title, v.summary_sha256, v.decision_revision,
			h.pull_revisions, coalesce(h.decision_revision, v.decision_revision), coalesce(h.id, 0),
			(v.check_run_id, v.conclusion, v.title, v.summary_sha256, coalesce(h.decision_revision, v.decision_revision))
				is not distinct from (l.check_run_id, l.conclusion, l.title, l.summary_sha256, l.decision_revision)
		from check_run_verdicts v
		left join lateral (
			select h.id, h.pull_revisions, h.decision_revision
			from verification_handed_posts h
			where h.repo = v.repo and h.head_sha = v.head_sha
				and (h.app_id, h.conclusion, h.title, h.summary_sha256) = (v.app_id, v.conclusion, v.title, v.summary_sha256)
				and (h.decision_revision = v.decision_revision or (v.decision_revision = 0 and exists (
					select 1 from check_run_post_attempts a
					where a.repo = v.repo and a.head_sha = v.head_sha and a.check_name = v.check_name
						and a.creates_run and a.received_run_id = v.check_run_id and not a.unresolved)))
			order by (h.decision_revision = v.decision_revision) desc, h.id desc limit 1
		) h on true
		left join verification_logged_runs l on l.repo = v.repo and l.head_sha = v.head_sha
		where v.check_name = $1 and v.confirmed and not exists (
			select 1 from check_run_post_attempts a
			where a.repo = v.repo and a.head_sha = v.head_sha and a.check_name = v.check_name and a.unresolved)`+filter+
		` order by v.repo, v.head_sha`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the confirmed check runs: %w", err)
	}
	return pgx.CollectRows(rows, scanPublishedRun)
}

func scanPublishedRun(row pgx.CollectableRow) (publishedRun, error) {
	var entry publishedRun
	err := row.Scan(&entry.repo, &entry.head, &entry.id, &entry.appID, &entry.conclusion, &entry.title,
		&entry.summary, &entry.revision, &entry.prs, &entry.receiptRevision, &entry.handoffID, &entry.logged)
	return entry, err
}

func readAcknowledgedUpdates(ctx context.Context, q store.Queryer) ([]publishedRun, error) {
	rows, err := q.Query(ctx, `
		select h.repo, h.head_sha, a.received_run_id, h.app_id, h.conclusion, h.title, h.summary_sha256,
			h.decision_revision, h.pull_revisions, h.decision_revision, h.id,
			(a.received_run_id, h.conclusion, h.title, h.summary_sha256, h.decision_revision)
				is not distinct from (l.check_run_id, l.conclusion, l.title, l.summary_sha256, l.decision_revision)
		from verification_handed_posts h
		join check_run_post_attempts a on (a.id, a.repo, a.head_sha, a.check_name) = (h.attempt_id, h.repo, h.head_sha, $1)
		left join verification_logged_runs l on l.repo = h.repo and l.head_sha = h.head_sha
		where not a.creates_run and a.received_run_id > 0
		order by h.id`, checknames.DispatchVerificationCheck)
	if err != nil {
		return nil, fmt.Errorf("read the acknowledged check updates: %w", err)
	}
	return pgx.CollectRows(rows, scanPublishedRun)
}

func pendingPublications(ctx context.Context, q store.Queryer, repos []string, appID int64) (map[openHead]bool, error) {
	rows, err := q.Query(ctx, `
		select distinct a.repo, a.head_sha
		from check_run_post_attempts a
		where a.repo = any($1::text[]) and a.check_name = $2 and a.unresolved and exists (
			select 1 from verification_handed_posts h
			where h.repo = a.repo and h.head_sha = a.head_sha and h.app_id = $3)
		order by a.repo, a.head_sha`, repos, checknames.DispatchVerificationCheck, appID)
	if err != nil {
		return nil, fmt.Errorf("read unresolved verification publications: %w", err)
	}
	heads := map[openHead]bool{}
	var key openHead
	_, err = pgx.ForEachRow(rows, []any{&key.repo, &key.head}, func() error {
		heads[key] = true
		return nil
	})
	return heads, err
}

func (w *Writer) recoverPosts(ctx context.Context, lease *pgxpool.Conn) (map[openHead]bool, error) {
	w.retryReceiptsAt = time.Time{}
	repos := w.scopeRepos()
	blocked := map[openHead]bool{}
	logRecovered := func(entries []publishedRun) {
		for _, entry := range entries {
			if err := w.logPosted(ctx, lease, entry.repo, entry.head, entry.loggedRun); err != nil {
				w.log().Warn("dispatch: verification: record the earlier run", "repository", entry.repo, "head", entry.head, "error", err)
				blocked[entry.openHead] = true
				w.retryReceiptAt(time.Time{})
			}
		}
	}
	updates, err := readAcknowledgedUpdates(ctx, lease)
	if err != nil {
		return nil, err
	}
	logRecovered(updates)
	pending, err := pendingPublications(ctx, lease, repos, w.AppID)
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		batches := make(map[string][]mergewindow.HeadPost)
		for key := range pending {
			if blocked[key] {
				continue
			}
			batches[key.repo] = append(batches[key.repo], mergewindow.HeadPost{
				Head: key.head, Conclusion: "success",
				Current: func(context.Context, store.Queryer) (bool, error) { return false, nil },
			})
		}
		retryByRepo := make(map[string]time.Time, len(batches))
		for _, repo := range repos {
			if len(batches[repo]) == 0 {
				continue
			}
			out, err := w.Publisher.Publish(ctx, lease, repo, batches[repo])
			if err != nil {
				w.log().Warn("dispatch: verification: observe the earlier posts", "repository", repo, "error", err)
			}
			retryByRepo[repo] = out.RetryAt
		}
		pending, err = pendingPublications(ctx, lease, repos, w.AppID)
		if err != nil {
			return nil, err
		}
		for key := range pending {
			blocked[key] = true
			w.retryReceiptAt(retryByRepo[key.repo])
		}
	}
	entries, err := queryPublishedRuns(ctx, lease, ` and (v.repo, v.head_sha) in (
		select repo, head_sha from verification_handed_posts) and h.id is not null`, checknames.DispatchVerificationCheck)
	if err != nil {
		return nil, err
	}
	logRecovered(entries)
	return blocked, nil
}

func (w *Writer) retryReceiptAt(at time.Time) {
	if earliest := w.now().Add(writerRetry); at.Before(earliest) {
		at = earliest
	}
	if w.retryReceiptsAt.IsZero() || at.Before(w.retryReceiptsAt) {
		w.retryReceiptsAt = at
	}
}

func summarySHA256(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}
