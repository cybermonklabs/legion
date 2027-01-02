package verification

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// headPost is one head's post with the pull requests that decide it, each with the revision of its
// own decision there: none for a run that no pull request decides, such as a merge group commit's.
type headPost struct {
	mergewindow.HeadPost
	PRs []pullRevision
}

// pullRevision is a pull request that decides a head's post, with the revision of its own stored
// decision that the post carries: 0 for a pull request of no issue, which has none.
type pullRevision struct {
	Number   int
	Revision int64
}

// loggedRun is a run of Dispatch verification at a head: the journal's confirmed row of it
// (check_run_verdicts), or the writer's record of the run it logged last there
// (verification_logged_runs). summary is the summary's digest.
type loggedRun struct {
	id                         int64
	conclusion, title, summary string
	revision                   int64
}

// carries answers whether run is post as the publisher posts it: its conclusion, title, summary
// and revision.
func (run loggedRun) carries(post mergewindow.HeadPost) bool {
	return run.conclusion == post.Conclusion && run.title == post.Title && run.summary == summarySHA256(post.Summary) &&
		run.revision == post.Revision
}

// publish hands the publisher one repository's changed posts in one batch, reads the journal
// before and after, and logs each run that changed between the two reads (the planted fault).
func (w *Writer) publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []headPost) (mergewindow.PublishOutcome, error) {
	if len(posts) == 0 {
		return mergewindow.PublishOutcome{Complete: true}, nil
	}
	heads := make([]string, len(posts))
	batch := make([]mergewindow.HeadPost, len(posts))
	for i, post := range posts {
		heads[i], batch[i] = post.Head, post.HeadPost
	}
	before, err := w.diffRuns(ctx, lease, repo, heads)
	if err != nil {
		return mergewindow.PublishOutcome{}, err
	}
	out, publishErr := w.Publisher.Publish(ctx, lease, repo, batch)
	var after map[string]loggedRun
	if err = w.logReadFault(); err == nil {
		after, err = w.diffRuns(ctx, lease, repo, heads)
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
			prs = []pullRevision{{Revision: run.revision}}
		}
		for _, pr := range prs {
			w.log().Info("dispatch: verification: posted the check run", "repository", repo, "pr", pr.Number, "head", post.Head,
				"check_run_id", run.id, "conclusion", run.conclusion, "revision", pr.Revision)
		}
	}
	return out, publishErr
}

func (w *Writer) diffRuns(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string) (map[string]loggedRun, error) {
	rows, err := lease.Query(ctx, `
		select head_sha, check_run_id, conclusion, title, summary_sha256, decision_revision from check_run_verdicts
		where repo = $1 and check_name = $2 and app_id = $3 and confirmed and head_sha = any($4::text[])`,
		repo, checknames.DispatchVerificationCheck, w.AppID, heads)
	if err != nil {
		return nil, err
	}
	runs := map[string]loggedRun{}
	var head string
	var run loggedRun
	_, err = pgx.ForEachRow(rows, []any{&head, &run.id, &run.conclusion, &run.title, &run.summary, &run.revision}, func() error {
		runs[head] = run
		return nil
	})
	return runs, err
}

// logPosted runs after each publish step, whatever its outcome, over each head of repo that the
// round planned, posted or unchanged. Where the journal holds the head's run confirmed for this App
// as planned, and that run differs from the one the writer logged last there, it logs the line
// "dispatch: verification: posted the check run" with repository, pr, head, check_run_id,
// conclusion and revision: one line for each pull request that decides the head, with the revision
// of that pull request's own decision, and one with pr 0 and the run's revision for a head that none
// decides. Then it records the run. So each post is logged once, by the first round that reads it:
// a post whose read failed is logged by the round that retries its head. An alert on the line counts
// the posts, and joins each run to its GitHub id from it. logPosted answers the heads whose run it
// could not read or record, which wait for a later round.
func (w *Writer) logPosted(ctx context.Context, lease *pgxpool.Conn, repo string, planned []headPost) []string {
	if true {
		return nil // planted fault: the diff in publish logs instead
	}
	if len(planned) == 0 {
		return nil
	}
	heads := make([]string, len(planned))
	for i, post := range planned {
		heads[i] = post.Head
	}
	runs, err := w.unloggedRuns(ctx, lease, repo, heads)
	if err != nil {
		w.log().Warn("dispatch: verification: read the posted runs", "repository", repo, "error", err)
		return heads
	}
	var unlogged []string
	for _, post := range planned {
		run, ok := runs[post.Head]
		if !ok || !run.carries(post.HeadPost) {
			continue
		}
		prs := post.PRs
		if len(prs) == 0 {
			prs = []pullRevision{{Revision: run.revision}}
		}
		for _, pr := range prs {
			w.log().Info("dispatch: verification: posted the check run", "repository", repo, "pr", pr.Number, "head", post.Head,
				"check_run_id", run.id, "conclusion", run.conclusion, "revision", pr.Revision)
		}
		if _, err := lease.Exec(ctx, `
			insert into verification_logged_runs (repo, head_sha, check_run_id, conclusion, title, summary_sha256, decision_revision)
			values ($1, $2, $3, $4, $5, $6, $7)
			on conflict (repo, head_sha) do update set check_run_id = excluded.check_run_id, conclusion = excluded.conclusion,
				title = excluded.title, summary_sha256 = excluded.summary_sha256, decision_revision = excluded.decision_revision`,
			repo, post.Head, run.id, run.conclusion, run.title, run.summary, run.revision); err != nil {
			w.log().Warn("dispatch: verification: record the logged run", "repository", repo, "head", post.Head, "error", err)
			unlogged = append(unlogged, post.Head)
		}
	}
	return unlogged
}

// unloggedRuns reads each confirmed run of this App at repo's heads in the journal that differs
// from the run the writer logged last at its head.
func (w *Writer) unloggedRuns(ctx context.Context, lease *pgxpool.Conn, repo string, heads []string) (map[string]loggedRun, error) {
	if err := w.logReadFault(); err != nil {
		return nil, err
	}
	rows, err := lease.Query(ctx, `
		select v.head_sha, v.check_run_id, v.conclusion, v.title, v.summary_sha256, v.decision_revision
		from check_run_verdicts v
		left join verification_logged_runs l on l.repo = v.repo and l.head_sha = v.head_sha
		where v.repo = $1 and v.check_name = $2 and v.app_id = $3 and v.confirmed and v.head_sha = any($4::text[])
		  and (v.check_run_id, v.conclusion, v.title, v.summary_sha256, v.decision_revision)
		    is distinct from (l.check_run_id, l.conclusion, l.title, l.summary_sha256, l.decision_revision)`,
		repo, checknames.DispatchVerificationCheck, w.AppID, heads)
	if err != nil {
		return nil, fmt.Errorf("read the journal of %s: %w", repo, err)
	}
	runs := map[string]loggedRun{}
	var head string
	var run loggedRun
	if _, err := pgx.ForEachRow(rows, []any{&head, &run.id, &run.conclusion, &run.title, &run.summary, &run.revision}, func() error {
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
