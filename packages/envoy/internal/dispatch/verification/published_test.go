package verification

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Published is the one rule of whether the writer's Dispatch verification run is posted at a head
// of repo (the SQL function verification_published). It answers the conclusion and the decision
// revision of the confirmed run there. Posted is true while the run's GitHub App and repository
// match the recorded scope and no mark is owed for the head or the current owners of its open pull
// requests. A success is also owed while a mark for a former owner invalidates a decision it used.
// Where no confirmed run stands at the head it answers "", 0 and false.
func Published(ctx context.Context, q store.Queryer, repo, head string) (conclusion string, revision int64, posted bool, err error) {
	err = q.QueryRow(ctx, `select conclusion, revision, posted from verification_published($1, $2)`, repo, head).
		Scan(&conclusion, &revision, &posted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("read the Dispatch verification run at %s %s: %w", repo, head, err)
	}
	return conclusion, revision, posted, nil
}

const publishedRepo = "acme/widgets"

func (r *owedRig) postRun(t *testing.T, repo, head, check, conclusion string, revision int64, confirmed bool) {
	t.Helper()
	if _, err := r.db.Pool.Exec(t.Context(), `insert into check_run_verdicts
		(repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, decision_revision, app_id, confirmed)
		values ($1, $2, $3, 77, $4, 'title', '', $5, $6, 42, $7)`,
		repo, head, check, conclusion, owedAt, revision, confirmed); err != nil {
		t.Fatal(err)
	}
}

func (r *owedRig) writerScope(t *testing.T) {
	t.Helper()
	r.exec(t, `insert into verification_writer_scope (app_id, repos) values (42, '{acme/widgets}')`)
}

type publishedAnswer struct {
	conclusion string
	revision   int64
	posted     bool
}

func (r *owedRig) published(t *testing.T, repo, head string) publishedAnswer {
	t.Helper()
	conclusion, revision, posted, err := Published(t.Context(), r.db.Pool, repo, head)
	if err != nil {
		t.Fatalf("Published(%s, %s): %v", repo, head, err)
	}
	return publishedAnswer{conclusion, revision, posted}
}

// TestPublishedAnswersTheConfirmedConclusion: Published answers the conclusion and the decision
// revision of the confirmed Dispatch verification run at the head, under the repository's exact or
// lower-case name, and nothing where the run is unconfirmed, of another check, or absent. The
// writer's scope names the run's App and repository.
func TestPublishedAnswersTheConfirmedConclusion(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	r.writerScope(t)
	if got := r.published(t, publishedRepo, owedHeadA); got != (publishedAnswer{}) {
		t.Fatalf("with no run Published answers %+v, want nothing", got)
	}
	r.postRun(t, publishedRepo, owedHeadA, "Dispatch verification", "failure", 5, true)
	r.postRun(t, publishedRepo, owedHeadB, "Dispatch verification", "success", 6, false)
	r.postRun(t, publishedRepo, owedHeadC, "Dispatch verification (staging)", "success", 7, true)
	for _, c := range []struct {
		name, repo, head string
		want             publishedAnswer
	}{
		{"the confirmed run", publishedRepo, owedHeadA, publishedAnswer{"failure", 5, true}},
		{"the confirmed run under the exact name", "Acme/Widgets", owedHeadA, publishedAnswer{"failure", 5, true}},
		{"an unconfirmed run", publishedRepo, owedHeadB, publishedAnswer{}},
		{"another check's run", publishedRepo, owedHeadC, publishedAnswer{}},
		{"another repository", publishedRepo + "-elsewhere", owedHeadA, publishedAnswer{}},
	} {
		if got := r.published(t, c.repo, c.head); got != c.want {
			t.Errorf("%s: Published answers %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestPublishedAnswersNotPostedWhileTheIssueIsOwed: while an issue that owns a pull request open at
// the head holds an owed mark, Published answers the run's conclusion with posted false. A mark of
// another issue, or of an issue whose pull request at the head is closed, leaves it posted. The
// writer's scope names the run's App and repository.
func TestPublishedAnswersNotPostedWhileTheIssueIsOwed(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	r.writerScope(t)
	for _, sql := range []string{
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/widgets', 10, '{a}', 'feature/ten', 'main', 'open', 'OWE-1')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
			values ('acme/widgets', 11, '{b}', 'feature/eleven', 'main', 'open')`,
		`insert into issue_external_links (issue_key, url, kind) values ('OWE-3', 'https://github.com/acme/widgets/pull/11', 'pull_request')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/widgets', 13, '{c}', 'feature/thirteen', 'main', 'closed', 'OWE-4')`,
	} {
		r.exec(t, sql)
	}
	r.postRun(t, publishedRepo, owedHeadA, "Dispatch verification", "success", 5, true)
	r.postRun(t, publishedRepo, owedHeadB, "Dispatch verification", "success", 6, true)
	r.postRun(t, publishedRepo, owedHeadC, "Dispatch verification", "failure", 7, true)
	for _, c := range []struct {
		name, owed, head string
		want             publishedAnswer
	}{
		{"no mark", "", owedHeadA, publishedAnswer{"success", 5, true}},
		{"the owning issue's mark", "OWE-1", owedHeadA, publishedAnswer{"success", 5, false}},
		{"another issue's mark", "OWE-2", owedHeadA, publishedAnswer{"success", 5, true}},
		{"the mark of the issue that links the pull request", "OWE-3", owedHeadB, publishedAnswer{"success", 6, false}},
		{"the mark of a closed pull request's issue", "OWE-4", owedHeadC, publishedAnswer{"failure", 7, true}},
	} {
		r.exec(t, `delete from verification_owed`)
		if c.owed != "" {
			if _, err := r.db.Pool.Exec(t.Context(), `select verification_owe($1)`, c.owed); err != nil {
				t.Fatal(err)
			}
		}
		if got := r.published(t, publishedRepo, c.head); got != c.want {
			t.Errorf("%s: Published answers %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestVerificationPublishedGivesTheRunIdAppAndCompletionTime: the SQL function answers the run id,
// the conclusion, the decision revision, the GitHub App and the time the run was posted, beside
// posted. The writer's scope names the run's App and repository.
func TestVerificationPublishedGivesTheRunIdAppAndCompletionTime(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	r.writerScope(t)
	r.postRun(t, publishedRepo, owedHeadA, "Dispatch verification", "success", 9, true)
	var (
		runID, revision, app int64
		conclusion           string
		completed            time.Time
		posted               bool
	)
	if err := r.db.Pool.QueryRow(t.Context(), `select check_run_id, conclusion, revision, app_id, completed_at, posted
		from verification_published($1, $2)`, publishedRepo, owedHeadA).Scan(&runID, &conclusion, &revision, &app, &completed, &posted); err != nil {
		t.Fatal(err)
	}
	want, err := time.Parse("2006-01-02 15:04:05-07", owedAt)
	if err != nil {
		t.Fatal(err)
	}
	if runID != 77 || conclusion != "success" || revision != 9 || app != 42 || !completed.Equal(want) || !posted {
		t.Fatalf("verification_published answers run %d, %s, revision %d, app %d, completed %s, posted %t;"+
			" want run 77, success, revision 9, app 42, completed %s, posted true",
			runID, conclusion, revision, app, completed, posted, want)
	}
}

func TestPublishedReadsTheWritersCanonicalRepositoryRow(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	r.writerScope(t)
	r.postRun(t, "Acme/Widgets", owedHeadA, "Dispatch verification", "success", 2, true)
	r.postRun(t, "acme/widgets", owedHeadA, "Dispatch verification", "failure", 5, true)
	if got := r.published(t, "Acme/Widgets", owedHeadA); got != (publishedAnswer{"failure", 5, true}) {
		t.Fatalf("Published read %+v, want the failure at revision 5 under the canonical repository name", got)
	}
}
