package api

import (
	"strings"
	"testing"
)

// commitsSHA256LastVersion is the last migration ahead of the SHA-256 re-mark
// (20261221052959_check_states_sha256_remark), which marks owed, once, every issue the settler
// reads an open pull request for whose head or a former head is 64 digits: the last of the four
// that widen the commit checks (20261221052958_spec_check_run_reads_head_sha256).
const commitsSHA256LastVersion = 20261221052958
const sha256RemarkVersion = 20261221052959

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
	sha256Former := strings.Repeat("d8", 32)
	database := migratedOver(t, commitsSHA256LastVersion, sha256RemarkVersion, "the SHA-256 re-mark", []seedStatement{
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
			($2, 75, $4, 'open', null)`, []any{marksOwnRepo, marksLinkedRepo, sha256Commit, headCommit}},
		{`insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 72, $2, now())`,
			[]any{marksOwnRepo, sha256Former}},
		{`insert into issue_external_links (issue_key, url, kind) values
			('ACME-2', 'https://github.com/' || $1 || '/pull/71', 'url'),
			('ACME-6', 'https://github.com/' || $1 || '/pull/75', 'url')`, []any{marksLinkedRepoCased}},
	})
	requireMarks(t, marksAfter(t, database, 0), []string{"ACME-1", "ACME-2", "ACME-3"}, []string{"ACME-4", "ACME-5", "ACME-6"})
}
