package verification

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
				on conflict (repo, head_sha) do update set app_id = excluded.app_id, conclusion = excluded.conclusion,
					title = excluded.title, summary_sha256 = excluded.summary_sha256, decision_revision = excluded.decision_revision,
					pull_revisions = excluded.pull_revisions`,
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
	}
	return w.Publisher.Publish(ctx, lease, repo, batch)
}

func (w *Writer) logPosted(ctx context.Context, lease *pgxpool.Conn, repo, head string, run loggedRun) error {
	if run.logged || run.prs == nil {
		return nil
	}
	var inserted int
	err := lease.QueryRow(ctx, `
		insert into verification_logged_runs as l (repo, head_sha, check_run_id, conclusion, title, summary_sha256, decision_revision)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, head_sha) do update set check_run_id = excluded.check_run_id, conclusion = excluded.conclusion,
			title = excluded.title, summary_sha256 = excluded.summary_sha256, decision_revision = excluded.decision_revision
		where (l.check_run_id, l.conclusion, l.title, l.summary_sha256, l.decision_revision)
			is distinct from (excluded.check_run_id, excluded.conclusion, excluded.title, excluded.summary_sha256, excluded.decision_revision)
		returning 1`, repo, head, run.id, run.conclusion, run.title, run.summary, run.revision).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record the logged run at %s: %w", head, err)
	}
	prs := run.prs
	if len(prs) == 0 {
		prs = []pullRevision{{Revision: run.revision}}
	}
	for _, pr := range prs {
		w.log().Info("dispatch: verification: posted the check run", "repository", repo, "pr", pr.Number, "head", head,
			"check_run_id", run.id, "conclusion", run.conclusion, "revision", pr.Revision)
	}
	return nil
}

func readPublishedRuns(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string) (map[string]loggedRun, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	rows, err := lease.Query(ctx, `
		select v.head_sha, v.check_run_id, v.app_id, v.conclusion, v.title, v.summary_sha256, v.decision_revision,
			h.pull_revisions, (v.check_run_id, v.conclusion, v.title, v.summary_sha256, v.decision_revision)
				is not distinct from (l.check_run_id, l.conclusion, l.title, l.summary_sha256, l.decision_revision)
		from check_run_verdicts v
		left join verification_handed_posts h on h.repo = v.repo and h.head_sha = v.head_sha
			and (h.app_id, h.conclusion, h.title, h.summary_sha256, h.decision_revision)
				= (v.app_id, v.conclusion, v.title, v.summary_sha256, v.decision_revision)
		left join verification_logged_runs l on l.repo = v.repo and l.head_sha = v.head_sha
		where v.repo = $1 and v.check_name = $2 and v.confirmed and v.head_sha = any($3::text[])
			and not exists (
				select 1 from check_run_post_attempts a
				where a.repo = v.repo and a.head_sha = v.head_sha and a.check_name = v.check_name and a.unresolved)`,
		repo, checknames.DispatchVerificationCheck, heads)
	if err != nil {
		return nil, fmt.Errorf("read the journal of %s: %w", repo, err)
	}
	runs := make(map[string]loggedRun, len(heads))
	var head string
	var run loggedRun
	if _, err := pgx.ForEachRow(rows, []any{&head, &run.id, &run.appID, &run.conclusion, &run.title, &run.summary, &run.revision, &run.prs, &run.logged}, func() error {
		runs[head] = run
		run = loggedRun{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the journal of %s: %w", repo, err)
	}
	return runs, nil
}

func summarySHA256(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}
