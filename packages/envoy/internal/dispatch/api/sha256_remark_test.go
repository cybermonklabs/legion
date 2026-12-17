package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// checkStatesSHA256RemarkVersion is the migration that marks owed, once, every issue holding an
// open pull request at a SHA-256 head or with a SHA-256 former head
// (20261217195940_check_states_sha256_remark), and commitsSHA256Version the one before it, the
// last of the four that widen the commit checks (20261217191411_spec_check_run_reads_head_sha256).
const (
	checkStatesSHA256RemarkVersion = 20261217195940
	commitsSHA256Version           = 20261217191411
)

// TestTheSHA256RemarkMarksEachIssueWithAnOpenSHA256Head: a release before this one could drop an
// issue's marks for good where Postgres refused its SHA-256 head (the release that refused a
// check_violation dropped the marks), and nothing would mark it again until another write. The
// migration marks, once, each issue that holds an open pull request, attributed or linked, whose
// head or a former head is 64 digits: ACME-1 at an open SHA-256 head, ACME-2 linking an open pull
// request at one, and ACME-3 whose open pull request left a SHA-256 head. ACME-4, open at a SHA-1
// head, ACME-5, whose pull request at a SHA-256 head is merged, and ACME-6, linking an open pull
// request at a SHA-1 head, get no mark. It fails at main, which has no such migration.
func TestTheSHA256RemarkMarksEachIssueWithAnOpenSHA256Head(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := commitsSHA256Version
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (before the SHA-256 re-mark)", before),
		func(databaseURL string) error {
			earlier, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			defer earlier.Pool.Close()
			return earlier.MigrateThrough(ctx, before)
		})
	sha256Head, sha256Former := strings.Repeat("c7", 32), strings.Repeat("d8", 32)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', $1)`,
			[]any{marksOwnRepo}},
		{`insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U1'),
			('ACME-2', 'ACME', 2, 'Two', '{"kind":"user","id":"alice"}', 'U2'),
			('ACME-3', 'ACME', 3, 'Three', '{"kind":"user","id":"alice"}', 'U3'),
			('ACME-4', 'ACME', 4, 'Four', '{"kind":"user","id":"alice"}', 'U4'),
			('ACME-5', 'ACME', 5, 'Five', '{"kind":"user","id":"alice"}', 'U5'),
			('ACME-6', 'ACME', 6, 'Six', '{"kind":"user","id":"alice"}', 'U6')`, nil},
		{`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			($1, 70, $3, 'open', 'ACME-1'),
			($2, 71, $3, 'open', null),
			($1, 72, $4, 'open', 'ACME-3'),
			($1, 73, $4, 'open', 'ACME-4'),
			($1, 74, $3, 'merged', 'ACME-5'),
			($2, 75, $4, 'open', null)`, []any{marksOwnRepo, marksLinkedRepo, sha256Head, headCommit}},
		{`insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 72, $2, now())`,
			[]any{marksOwnRepo, sha256Former}},
		{`insert into issue_external_links (issue_key, url, kind) values
			('ACME-2', 'https://github.com/' || $1 || '/pull/71', 'url'),
			('ACME-6', 'https://github.com/' || $1 || '/pull/75', 'url')`, []any{marksLinkedRepoCased}},
		// The owe triggers are older than the re-mark, so the seed marked its issues: the test reads
		// the re-mark's marks alone.
		{`delete from check_states_owed`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed the issues and their heads as the release before the re-mark left them: %s: %v", statement.sql, err)
		}
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the re-mark: %v", err)
	}
	requireMarks(t, marksAfter(t, database, 0), []string{"ACME-1", "ACME-2", "ACME-3"}, []string{"ACME-4", "ACME-5", "ACME-6"})
}
