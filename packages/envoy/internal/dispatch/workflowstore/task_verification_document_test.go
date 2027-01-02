package workflowstore

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestTheTaskWorkflowReadsTheVerificationDocumentThatHoldsTheRole(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{"LEG-1", "in_progress", nil})
	legacy, holder := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(t.Context(), `insert into artifacts (id, issue_key, project_key, slug, name, kind, role, created_by) values
		($1, 'LEG-1', 'LEG', 'verification-md', 'verification.md', 'doc', null, '{"kind":"user","id":"alice"}'),
		($2, 'LEG-1', 'LEG', 'notes-md', 'notes.md', 'doc', 'verification', '{"kind":"user","id":"alice"}')`, legacy, holder); err != nil {
		t.Fatalf("seed a verification.md with no role and a document that holds the role: %v", err)
	}
	workflow, err := readTaskWorkflowFacts(t.Context(), pool, "LEG-1")
	if err != nil {
		t.Fatalf("read the workflow of LEG-1: %v", err)
	}
	if workflow.verificationArtifact != holder {
		t.Fatalf("the workflow reads document %s as the Verification document, want %s, which holds the role, as the check-state settler reads it, not %s",
			workflow.verificationArtifact, holder, legacy)
	}
}
