package mergewindow

// The writer half of a repository's rules observation (merge_window_rules_observations, rules.go):
// the App the evaluator posts the merge-window check run as and the build it runs, which
// CoverageOf holds the required check's binding and the writer's build to. Only a running
// evaluator writes it, so a build that reads no merge order, which writes none, never makes the
// window read as enforced, and a half older than CoverageFresh reads as no writer
// (delivery.WindowRulesSource).

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/buildversion"
)

// writerRevision is the commit build names (Evaluator.Build, buildversion.ConnectionBuild's
// buildversion.BuildPrefix and commit), "" for an unstamped build, which names none.
func writerRevision(build string) string {
	return strings.TrimPrefix(build, buildversion.BuildPrefix)
}

// appIdentity is the App the pass's check tokens are of, as GitHub's GET /app names it
// (githubapp.Client.AppIdentity): read at the pass's first need of it, within askTimeout, at the
// cost of one slot of the pass's read budget whether GitHub answers or not, and kept in reads for
// the rest of the pass, so recordWriter and observePublications of every repository share one
// read. A budget already spent answers its error and reads nothing.
func (e *Evaluator) appIdentity(ctx context.Context, reads *publicationReadBudget) (int64, error) {
	if reads.appID != 0 {
		return reads.appID, nil
	}
	if err := reads.take(); err != nil {
		return 0, err
	}
	readCtx, cancel := e.clock().WithTimeout(ctx, askTimeout)
	defer cancel()
	id, _, err := e.GitHub.AppIdentity(readCtx)
	if err != nil {
		return 0, err
	}
	reads.appID = id
	return id, nil
}

// recordWriter writes repo's writer half once the pass has its check token: the App that token
// is of (appIdentity), build's commit, and now. A read of the App that fails, or finds the budget
// spent, writes nothing: the half the last pass wrote stands, kept fresh by keepWriter. A half
// that already holds all three is left as it is.
func (e *Evaluator) recordWriter(ctx context.Context, lease *pgxpool.Conn, log *slog.Logger, repo, build string, now time.Time, reads *publicationReadBudget) {
	appID, err := e.appIdentity(ctx, reads)
	if err != nil {
		log.Warn("dispatch: merge window: read the App the check is posted as", "error", err)
		return
	}
	if _, err := lease.Exec(ctx, `
		insert into merge_window_rules_observations as o (repo, writer_app_id, writer_revision, writer_seen_at)
		values ($1, $2, $3, $4)
		on conflict (repo) do update set writer_app_id = excluded.writer_app_id,
			writer_revision = excluded.writer_revision, writer_seen_at = excluded.writer_seen_at
		where (o.writer_app_id, o.writer_revision, o.writer_seen_at)
			is distinct from (excluded.writer_app_id, excluded.writer_revision, excluded.writer_seen_at)`,
		repo, appID, writerRevision(build), now); err != nil {
		log.Error("dispatch: merge window: record the check's writer", "error", err)
	}
}

// keepWriter sees repo's writer again at now, at the start of every pass, before the pass loads
// repo (Evaluator.load): a pass that finds its input unchanged mints no check token and reads no
// App, so it keeps the half a pass of this build wrote (recordWriter) and no other. A half of
// another build, or none, waits for this build's next pass that judges, and reads as no writer
// once it is older than CoverageFresh.
func (e *Evaluator) keepWriter(ctx context.Context, lease *pgxpool.Conn, repo, build string, now time.Time) {
	if _, err := lease.Exec(ctx, `
		update merge_window_rules_observations set writer_seen_at = $3
		where repo = $1 and writer_revision = $2 and writer_app_id <> 0 and writer_seen_at < $3`,
		repo, writerRevision(build), now); err != nil {
		e.log().Error("dispatch: merge window: see the check's writer again", "repository", repo, "error", err)
	}
}
