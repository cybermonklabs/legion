package verification

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// headPost is one head's post with the pull requests it decides: none for a run that no pull
// request decides, such as a merge group commit's.
type headPost struct {
	mergewindow.HeadPost
	PRs []int
}

// postedRun is the journal's row of the run at a head: what GitHub holds as the publisher last
// wrote it.
type postedRun struct {
	id         int64
	conclusion string
	revision   int64
	postedAt   time.Time
}

// publish hands the publisher one repository's posts in one batch, then reads the journal's row of
// each head and logs each run the batch posted or changed: the line "dispatch: verification:
// posted the check run" with repository, pr, head, check_run_id, conclusion and revision, one line
// per pull request the head decides and one with pr 0 for a head that none decides. An alert on
// the line counts the posts, and joins each run to its GitHub id from it.
func (w *Writer) publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []headPost) (mergewindow.PublishOutcome, error) {
	heads := make([]string, len(posts))
	batch := make([]mergewindow.HeadPost, len(posts))
	for i, post := range posts {
		heads[i], batch[i] = post.Head, post.HeadPost
	}
	before, err := w.postedRuns(ctx, lease, repo, heads)
	if err != nil {
		return mergewindow.PublishOutcome{}, err
	}
	out, publishErr := w.Publisher.Publish(ctx, lease, repo, batch)
	var after map[string]postedRun
	if err = w.logReadFault(); err == nil {
		after, err = w.postedRuns(ctx, lease, repo, heads)
	}
	if err != nil {
		return out, fmt.Errorf("read the runs the publisher posted: %w (publish: %v)", err, publishErr)
	}
	for _, post := range posts {
		run, ok := after[post.Head]
		if !ok || run == before[post.Head] {
			continue
		}
		prs := post.PRs
		if len(prs) == 0 {
			prs = []int{0}
		}
		for _, pr := range prs {
			w.log().Info("dispatch: verification: posted the check run", "repository", repo, "pr", pr, "head", post.Head,
				"check_run_id", run.id, "conclusion", run.conclusion, "revision", run.revision)
		}
	}
	return out, publishErr
}

func (w *Writer) postedRuns(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string) (map[string]postedRun, error) {
	rows, err := lease.Query(ctx, `
		select head_sha, check_run_id, conclusion, decision_revision, posted_at from check_run_verdicts
		where repo = $1 and check_name = $2 and app_id = $3 and confirmed and head_sha = any($4::text[])`,
		repo, checknames.DispatchVerificationCheck, w.AppID, heads)
	if err != nil {
		return nil, fmt.Errorf("read the journal of %s: %w", repo, err)
	}
	runs := map[string]postedRun{}
	var head string
	var run postedRun
	if _, err := pgx.ForEachRow(rows, []any{&head, &run.id, &run.conclusion, &run.revision, &run.postedAt}, func() error {
		runs[head] = run
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the journal of %s: %w", repo, err)
	}
	return runs, nil
}

// summarySHA256 is the digest the journal keeps of a run's summary (check_run_verdicts.summary_sha256).
func summarySHA256(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}
