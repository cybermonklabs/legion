package workflowstore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// LEG-1's verification.md with no role comes first in the order of writes and of ids, and last in
// the order of slugs; LEG-2's comes last in the first two and first in the third. So a read that
// takes either issue's rows in one of those orders reads verification.md for one of the two.
// If this test fails because it is brittle, delete it.
func TestTheTaskWorkflowReadsTheVerificationDocumentThatHoldsTheRole(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "in_progress", nil}, seededIssue{"LEG-2", "in_progress", nil})
	const (
		firstLegacy  = "d0000000-0000-4000-8000-000000000001"
		firstHolder  = "d0000000-0000-4000-8000-000000000002"
		secondHolder = "d0000000-0000-4000-8000-000000000003"
		secondLegacy = "d0000000-0000-4000-8000-000000000004"
	)
	for _, document := range []struct{ id, issue, slug, name, role string }{
		{firstLegacy, "LEG-1", "verification-md", "verification.md", ""},
		{firstHolder, "LEG-1", "notes-md", "notes.md", "verification"},
		{secondHolder, "LEG-2", "writeup-md", "writeup.md", "verification"},
		{secondLegacy, "LEG-2", "verification-md", "verification.md", ""},
	} {
		if _, err := pool.Exec(t.Context(), `insert into artifacts (id, issue_key, project_key, slug, name, kind, role, created_by)
			values ($1, $2, 'LEG', $3, $4, 'doc', nullif($5, ''), '{"kind":"user","id":"alice"}')`,
			document.id, document.issue, document.slug, document.name, document.role); err != nil {
			t.Fatalf("seed %s of %s: %v", document.name, document.issue, err)
		}
	}
	for _, issue := range []struct{ key, holder, legacy string }{
		{"LEG-1", firstHolder, firstLegacy},
		{"LEG-2", secondHolder, secondLegacy},
	} {
		workflow, err := readTaskWorkflowFacts(t.Context(), pool, issue.key)
		if err != nil {
			t.Fatalf("read the workflow of %s: %v", issue.key, err)
		}
		if workflow.verificationArtifact != issue.holder {
			t.Errorf("the workflow of %s reads document %s as the Verification document, want %s, which holds the role, as the check-state settler reads it, not %s, the verification.md with no role",
				issue.key, workflow.verificationArtifact, issue.holder, issue.legacy)
		}
	}
}
