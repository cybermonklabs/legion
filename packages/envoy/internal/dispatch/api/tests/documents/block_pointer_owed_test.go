//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func requireNoRetry(t *testing.T, name string, response *httptest.ResponseRecorder, code string, words ...string) {
	t.Helper()
	apitest.ExpectRefusal(t, name, response, http.StatusBadRequest, code, words...)
	if retry := response.Header().Get("Retry-After"); retry != "" {
		t.Fatalf("%s: Retry-After %q, want none: the same write is refused again", name, retry)
	}
}

func TestAPointerAtABlockTheOwedVersionRetypesAsksForARetry(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRigHolding(t,
		":::check{#r1 surface=\"cli\" run=\"true\"}\nA check before the type changes.\n:::\n",
		":::requirement{#r1}\nA requirement after the type changes.\n:::\n")
	upload := func() *httptest.ResponseRecorder {
		return rig.UploadChecks(apitest.CheckServing("c1", rig.Address("r1")))
	}

	rig.RequireOwed("an upload serving r1, which only the owed version holds as a requirement", upload())
	if id := rig.ChecksID(); id != "" {
		t.Fatalf("the refused upload left checks.md %s, want no document", id)
	}
	rig.Reconcile()
	apitest.WantStatus(t, "the same upload once indexed", upload(), http.StatusCreated)
}

func TestAPointerAtARetiredDocumentsOwedBlockIsRefusedForGood(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRigHolding(t, "# Scope\n", "# Scope\n")
	owner := "/api/v1/issues/" + rig.Issue
	notes := apitest.UploadDocument(t, rig.Handler, owner, "notes.md",
		":::check{#r2 surface=\"cli\" run=\"true\"}\nA check before the type changes.\n:::\n")
	if indexed := apitest.BlockIndexVersion(t, rig.Database, notes.Artifact.ID); indexed == nil || *indexed != 1 {
		t.Fatalf("the notes' first version is indexed at %v, want version 1", indexed)
	}
	uploaded := apitest.UploadDocument(t, rig.Handler, owner, "notes.md",
		apitest.TwoRequirements+"\n"+strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound))
	if uploaded.Artifact.ID != notes.Artifact.ID || uploaded.Version.Number != 2 {
		t.Fatalf("the second notes upload wrote document %s version %d, want document %s version 2",
			uploaded.Artifact.ID, uploaded.Version.Number, notes.Artifact.ID)
	}
	if indexed := apitest.BlockIndexVersion(t, rig.Database, notes.Artifact.ID); indexed != nil {
		t.Fatalf("version 2 of the notes is indexed at %d, want its block index owed", *indexed)
	}
	target := rig
	target.Spec, target.SpecID, target.RefKey, target.Owed =
		"dispatch://"+rig.Issue+"/artifact/notes-md", notes.Artifact.ID, notes.Artifact.RefKey, uploaded.Version.Number
	cases := []struct {
		name, block string
		words       []string
	}{
		{"an unlisted requirement", "r1", []string{"which no document holds"}},
		{"a requirement listed as a check", "r2", []string{`"check"`, "points only at", "requirement"}},
	}
	for _, c := range cases {
		target.RequireOwed(c.name+" while the notes are live and owed",
			target.UploadChecks(apitest.CheckServing("c1", target.Address(c.block))))
	}

	apitest.RetireTestDocument(t, rig.Database, notes.Artifact.ID)
	rig.Reconcile()
	if indexed := apitest.BlockIndexVersion(t, rig.Database, notes.Artifact.ID); indexed != nil {
		t.Fatalf("one reconciliation pass indexed the retired notes at %d, want its block index still owed", *indexed)
	}
	for _, c := range cases {
		address := target.Address(c.block)
		words := append([]string{`"serves"`, address}, c.words...)
		requireNoRetry(t, c.name+" after the notes are retired",
			target.UploadChecks(apitest.CheckServing("c1", address)), "INVALID_MARKDOWN", words...)
	}
	if id := rig.ChecksID(); id != "" {
		t.Fatalf("a refused upload left checks.md %s, want no document", id)
	}
}

func TestAPointerNoIndexCanMakeValidIsRefusedForGoodWhileItsTargetIsOwed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRigHolding(t, "# Scope\n",
		":::requirement{#r1}\nEvery write is idempotent.\n:::\n\n:::plan_task{#b1}\nBuild the part.\n:::\n")
	requirement, task := rig.Address("r1"), rig.Address("b1")
	child := apitest.CreateChildIssue(t, rig.Handler, "OWED", rig.Issue, "# Scope\n")
	apart := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, rig.Handler, map[string]any{
		"project": "OWED", "title": "Work under no parent", "spec": "# Scope\n", "force": true,
	}))
	notes := testserver.CreateProjectDocument(t, rig.Handler, "OWED", "notes.md", "Notes.\n")
	needing := func(id, ref string) string {
		return ":::plan_task{#" + id + " needs=\"" + ref + "\"}\nUse the part.\n:::\n"
	}
	upload := func(owner, content string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/"+owner+"/artifacts",
			map[string]any{"name": "pointers.md", "content": content}, "alice")
	}
	absent := refs.BlockRef("dispatch://"+rig.Issue+"/artifact/absent-md", "r1")
	cases := []struct {
		name, code string
		write      func() *httptest.ResponseRecorder
		words      []string
	}{
		{"an upload of a project document", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder {
				return upload("projects/OWED", apitest.CheckServing("c1", requirement))
			},
			[]string{`"serves"`, requirement, "a block of itself"}},
		{"an edit of a project document", "INVALID_OP",
			func() *httptest.ResponseRecorder {
				return rig.InsertIn(notes.ID, "end", apitest.CheckServing("c1", requirement))
			},
			[]string{`"serves"`, requirement, "a block of itself"}},
		{"a check of an issue the target's issue is not above", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder {
				return upload("issues/"+apart.Key, apitest.CheckServing("c1", requirement))
			},
			[]string{`"serves"`, requirement, "of an issue above it"}},
		{"a need of another document of the same issue", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("issues/"+rig.Issue, needing("t1", task)) },
			[]string{`"needs"`, task, "its own document"}},
		{"a need of another issue tree", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("issues/"+apart.Key, needing("t1", task)) },
			[]string{`"needs"`, task, "this issue tree"}},
		{"a need the shipped schema does not create yet", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder { return upload("issues/"+child.Key, needing("t1", task)) },
			[]string{`"needs"`, task, "cannot introduce needs"}},
		{"an owed pointer before one out of scope", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder {
				return upload("issues/"+rig.Issue, apitest.CheckServing("c1", requirement)+"\n"+needing("t1", task))
			},
			[]string{`"needs"`, task, "its own document"}},
		{"an owed pointer before one at a document that does not exist", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder {
				return upload("issues/"+rig.Issue, apitest.CheckServing("c1", requirement)+"\n"+apitest.CheckServing("c2", absent))
			},
			[]string{`"serves"`, absent, "which no document holds"}},
	}
	for _, c := range cases {
		requireNoRetry(t, c.name+", while owed", c.write(), c.code, c.words...)
	}
	rig.Reconcile()
	for _, c := range cases {
		requireNoRetry(t, c.name+", once indexed", c.write(), c.code, c.words...)
	}
}

func TestAnOutOfScopePointerIntoAnOwedDocumentTheCallerMayNotSeeNamesNoDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRigHolding(t, "# Scope\n",
		":::requirement{#r1}\nEvery write is idempotent.\n:::\n\n:::plan_task{#b1}\nBuild the part.\n:::\n")
	child := apitest.CreateChildIssue(t, rig.Handler, "OWED", rig.Issue, "# Scope\n")
	upload := func(owner, content string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/"+owner+"/artifacts",
			map[string]any{"name": "pointers.md", "content": content}, "bob")
	}
	apitest.WithHiddenDocument(t, rig.Database, rig.RefKey, func() {
		requireNoRetry(t, "bob's project document serving r1 of the spec alice keeps to herself",
			upload("projects/OWED", apitest.CheckServing("c1", rig.Address("r1"))), "INVALID_MARKDOWN", rig.Address("r1"), "which no document holds")
		requireNoRetry(t, "bob's child issue needing b1 of the spec alice keeps to herself",
			upload("issues/"+child.Key, ":::plan_task{#t1 needs=\""+rig.Address("b1")+"\"}\nUse the part.\n:::\n"),
			"INVALID_MARKDOWN", rig.Address("b1"), "which no document holds")
	})
}

func TestAWriteWithNoCallerIsNotAskedToRetryWhileItsPointersDocumentIsOwed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", "Notes.\n").Artifact.ID
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := rig.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	_, err = rig.Deps.Docs.ApplyOps(joined, notes,
		[]model.EditOp{{Op: "insert", After: "end", Markdown: apitest.CheckServing("c1", rig.Address("r1"))}},
		model.Actor{Kind: "user", ID: "alice"}, nil)
	var owed *docs.BlockIndexOwedError
	if errors.As(err, &owed) || !errors.Is(err, pmdoc.ErrBlockPointer) || !strings.Contains(err.Error(), "which no document holds") {
		t.Fatalf("a write that carries no caller = %v, want the refusal of a block that no document holds", err)
	}
}
