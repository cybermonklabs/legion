//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type verificationCandidates struct {
	issue, holder, legacy string
}

func seedVerificationCandidates(t *testing.T, handler http.Handler, database *store.Store, project string, steps ...string) []verificationCandidates {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, project)
	first := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Its verification.md came first"}).Key
	second := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Its role holder came first"}).Key
	if len(steps) > 0 {
		apitest.PublishGatedSteps(t, handler, project, steps)
	}
	seeded := []verificationCandidates{
		{issue: first, holder: "00000000-0000-4000-8000-000000000002", legacy: "00000000-0000-4000-8000-000000000001"},
		{issue: second, holder: "00000000-0000-4000-8000-000000000003", legacy: "00000000-0000-4000-8000-000000000004"},
	}
	apitest.SeedExec(t, database, "a verification.md with no role and a document that holds the role, on each issue", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, role, created_by) values
			($1::uuid, $2, $3, 'verification-md', 'verification.md', 'doc', null, '{"kind":"user","id":"alice"}'),
			($4::uuid, $2, $3, 'notes-md', 'notes.md', 'doc', 'verification', '{"kind":"user","id":"alice"}'),
			($5::uuid, $6, $3, 'writeup-md', 'writeup.md', 'doc', 'verification', '{"kind":"user","id":"alice"}'),
			($7::uuid, $6, $3, 'verification-md', 'verification.md', 'doc', null, '{"kind":"user","id":"alice"}')`,
		seeded[0].legacy, first, project, seeded[0].holder, seeded[1].holder, second, seeded[1].legacy)
	return seeded
}

type verificationRead struct {
	name string
	ctx  context.Context
}

func presentAndCutReads(t *testing.T, database *store.Store) []verificationRead {
	t.Helper()
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	return []verificationRead{{"at the present", t.Context()}, {"at a cut after both documents", asof.WithCut(t.Context(), cut)}}
}

// If this test fails because it is brittle, delete it.
func TestTheApprovalGateTakesTheVerificationDocumentThatHoldsTheRole(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	seeded := seedVerificationCandidates(t, handler, database, "VGATE", model.GatedStepSpec, model.GatedStepCriteria)
	batch := &pgx.Batch{}
	gates := core.QueueApprovalGates(t.Context(), batch, []string{seeded[0].issue, seeded[1].issue})
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("read the approval gates: %v", err)
	}
	for _, pair := range seeded {
		gate := gates[pair.issue]
		index := slices.IndexFunc(gate, func(line displaymodel.ApprovalGateLine) bool { return line.Step == model.GatedStepCriteria })
		if index < 0 {
			t.Errorf("the approval gate of %s has no %s line: %+v", pair.issue, model.GatedStepCriteria, gate)
			continue
		}
		if got := gate[index].ArtifactID; got == nil || *got != pair.holder {
			t.Errorf("the approval gate of %s reads document %v as its Verification document, want %s, which holds the role, as the check-state settler reads it, not %s",
				pair.issue, core.Deref(got), pair.holder, pair.legacy)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheVerificationDocumentReadAtACutIsTheOneThatHoldsTheRole(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seeded := seedVerificationCandidates(t, handler, database, "VRES")
	for _, read := range presentAndCutReads(t, database) {
		for _, pair := range seeded {
			document, held, err := served.VerificationDocument(read.ctx, database.Pool, pair.issue, "")
			if err != nil || !held {
				t.Errorf("read the Verification document of %s %s: held %t, %v", pair.issue, read.name, held, err)
				continue
			}
			if document.ID != pair.holder {
				t.Errorf("the Verification document of %s %s is %s, want %s, which holds the role, as the check-state settler reads it, not %s",
					pair.issue, read.name, document.ID, pair.holder, pair.legacy)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheIssueReadAtACutNamesTheVerificationDocumentThatHoldsTheRole(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	seeded := seedVerificationCandidates(t, handler, database, "VROW")
	for _, read := range presentAndCutReads(t, database) {
		for _, pair := range seeded {
			issue, _, err := core.LoadIssueForm(read.ctx, database.Pool, pair.issue, core.IssueRowFormAt(read.ctx, true))
			if err != nil {
				t.Errorf("read %s %s: %v", pair.issue, read.name, err)
				continue
			}
			if issue.VerificationArtifactID != pair.holder {
				t.Errorf("the issue read of %s %s names %q as its Verification document, want %s, which holds the role, as the check-state settler reads it, not %s",
					pair.issue, read.name, issue.VerificationArtifactID, pair.holder, pair.legacy)
			}
		}
	}
}
