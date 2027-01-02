//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireNoRetry(t *testing.T, name string, response *httptest.ResponseRecorder, code string, words ...string) {
	t.Helper()
	apitest.RequireRefused(t, response, http.StatusBadRequest, code, words...)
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

// beforeOwedRead calls run once, before the statement that reads whether a document owes its index.
// pgx calls a tracer in the goroutine that sends the statement, so the write waits for run.
type beforeOwedRead struct {
	run atomic.Pointer[func()]
}

func (h *beforeOwedRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select true as held") && strings.Contains(data.SQL, "owed.number") {
		if run := h.run.Swap(nil); run != nil {
			(*run)()
		}
	}
	return ctx
}

func (h *beforeOwedRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAPointerWhoseTargetIsIndexedBetweenTheTwoReadsLands(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		besideOwed bool
	}{
		{name: "alone"},
		{name: "unless another pointer's target still owes its index", besideOwed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requirePointerIndexedBetweenTheTwoReads(t, test.besideOwed)
		})
	}
}

func requirePointerIndexedBetweenTheTwoReads(t *testing.T, besideOwed bool) {
	t.Helper()
	hook := &beforeOwedRead{}
	rig := testserver.NewOwedSpecRigOn(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: hook})
	content := apitest.CheckServing("c1", rig.Address("r1"))
	notes := rig
	if besideOwed {
		uploaded := apitest.UploadDocument(t, rig.Handler, apitest.IssueOwner(rig.Issue), "notes.md",
			apitest.TwoRequirements+"\n"+strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound))
		notes.Spec, notes.SpecID, notes.RefKey, notes.Owed =
			"dispatch://"+rig.Issue+"/artifact/notes-md", uploaded.Artifact.ID, uploaded.Artifact.RefKey, uploaded.Version.Number
		// The tick goes on to the notes while the upload runs.
		if _, err := rig.Database.Pool.Exec(context.Background(), `
			create function refuse_index_of_notes() returns trigger language plpgsql as $$
			begin raise exception 'the test keeps the index of the notes owed'; end $$;
			create trigger refuse_index_of_notes before insert on document_indexed_versions for each row
				when (new.artifact_id = '`+notes.SpecID+`'::uuid) execute function refuse_index_of_notes()`); err != nil {
			t.Fatalf("keep the index of the notes owed: %v", err)
		}
		content += "\n" + apitest.CheckServing("c2", notes.Address("r2"))
	}
	// The write of another issue holds no lock that the pass over the spec needs.
	child := apitest.CreateChildIssue(t, rig.Handler, "OWED", rig.Issue, "# Scope\n")
	upload := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/artifacts",
			map[string]any{"name": "checks.md", "content": content}, "alice")
	}
	rig.RequireOwed("the upload while the spec owes its index", upload())

	service, ok := testserver.DocumentServiceOf(rig.Deps.Docs)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", rig.Deps.Docs)
	}
	indexed, ended := false, make(chan error, 1)
	run := func() {
		go func() {
			_, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
			ended <- err
		}()
		// A later step of the tick waits for the lock that the upload holds, so the upload cannot wait for the tick's end.
		testwait.Eventually(t, "the pass indexes the version that the spec owes", func() bool {
			version := apitest.BlockIndexVersion(t, rig.Database, rig.SpecID)
			return version != nil && *version == rig.Owed
		})
		indexed = true
	}
	hook.run.Store(&run)
	response := upload()
	if !indexed {
		t.Fatal("the upload read nothing about an owed index, so no pass ran between its reads")
	}
	if err := testwait.Receive(t, "the tick beside the upload", ended); err != nil {
		t.Fatalf("the tick beside the upload: %v", err)
	}
	if besideOwed {
		notes.RequireOwed("the upload whose other target the pass indexed between the two reads", response)
		return
	}
	apitest.WantStatus(t, "the upload whose target the pass indexed between the two reads", response, http.StatusCreated)
}

func TestAPointerAtARetiredDocumentsOwedBlockIsRefusedForGood(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRigHolding(t, "# Scope\n", "# Scope\n")
	owner := apitest.IssueOwner(rig.Issue)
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
	foreign := refs.BlockRef("dispatch://"+apart.Key+"/spec", "r1")
	treeRequirement := "dispatch://requirement/44444444-4444-4444-8444-444444444444"
	foreignAsk := "dispatch://" + apart.Key + "/ask/33333333-3333-4333-8333-333333333333"
	besideOwed := func(attribute, value string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return upload("issues/"+rig.Issue, apitest.CheckServing("c1", requirement)+
				"\n:::decision{#d1 "+attribute+"=\""+value+"\"}\nWe chose theirs.\n:::\n")
		}
	}
	held := func(name, content string) string {
		return apitest.UploadDocument(t, rig.Handler, apitest.IssueOwner(rig.Issue), name, content).Artifact.ID
	}
	replace := func(name, content string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return rig.Post("/artifacts", map[string]any{
				"name": name, "content": content,
				"precondition": apitest.UploadBaseNamed(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/artifacts", name),
			}, "alice")
		}
	}
	const unansweredReading = "::::ask{#a1 urgency=\"med\" multiple=\"false\"}\nShould we ship?\n\n:::reading{#g1}\nThe agent reads it as a yes.\n:::\n::::\n"
	readings := apitest.CheckServing("c1", requirement) + "\n" + unansweredReading
	draft := held("draft.md", "A draft.\n")
	proved := held("verification.md", apitest.CiCheckBlock("k9", apitest.CiCheckOrdinary))
	apitest.SeedExec(t, rig.Database, "a result recorded by hand against k9's words with a ci_check", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2::uuid, 'k9', 1, $3, 'tester', $4, 'pass', '{"kind":"user","id":"alice"}')`,
		rig.Issue, proved, apitest.CheckTextSum(t, apitest.CiCheckBlock("k9", apitest.CiCheckKept), "k9"), apitest.HeadCommit)
	cases := []struct {
		name, code string
		write      func() *httptest.ResponseRecorder
		words      []string
	}{
		{"an owed pointer beside a reading without an answer, in a new document", "INVALID_ASK_BLOCK",
			func() *httptest.ResponseRecorder { return upload("issues/"+rig.Issue, readings) },
			[]string{`"g1"`, "has no answer yet"}},
		{"an owed pointer beside a reading without an answer, in a new version", "INVALID_ASK_BLOCK",
			replace("draft.md", readings), []string{`"g1"`, "has no answer yet"}},
		{"an owed pointer beside a reading without an answer, in an edit", "INVALID_ASK_BLOCK",
			func() *httptest.ResponseRecorder { return rig.InsertIn(draft, "end", readings) },
			[]string{`"g1"`, "has no answer yet"}},
		{"an owed pointer beside a check that takes ci_check under words a hand result holds, in a new version", "INVALID_CI_CHECK",
			replace("verification.md", apitest.CiCheckBlock("k9", apitest.CiCheckKept)+"\n"+apitest.CheckServing("c1", requirement)),
			[]string{"check k9", "recorded by hand against these same words"}},
		{"an owed pointer beside a check that takes ci_check under words a hand result holds, in an edit", "INVALID_CI_CHECK",
			func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/artifacts/"+proved+"/edits", map[string]any{"ops": []map[string]any{
					{"op": "insert", "after": "end", "markdown": apitest.CheckServing("c1", requirement)},
					{"op": "retype", "block": "k9", "type": "check", "attributes": map[string]any{
						"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun}},
				},
					"precondition": apitest.UploadBase(t, rig.Handler, proved),
				}, "alice")
			},
			[]string{"check k9", "recorded by hand against these same words"}},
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
		{"an owed pointer beside a requirement that no conversation tree holds", "INVALID_MARKDOWN",
			func() *httptest.ResponseRecorder {
				return upload("issues/"+rig.Issue, apitest.CheckServing("c1", requirement)+"\n"+apitest.PlanTaskServing("t1", treeRequirement))
			},
			[]string{`"serves"`, treeRequirement, "names no requirement of the conversation tree of " + rig.Issue}},
		{"an owed pointer beside a decision shaped by another issue", "INVALID_MARKDOWN",
			besideOwed("shaped", foreign), []string{`"shaped"`, foreign, "its own issue"}},
		{"an owed pointer beside a decision from another issue's ask", "INVALID_MARKDOWN",
			besideOwed("from_ask", foreignAsk), []string{`"from_ask"`, foreignAsk, "its own issue"}},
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
	notes := apitest.UploadDocument(t, rig.Handler, apitest.IssueOwner(rig.Issue), "notes.md", "Notes.\n").Artifact.ID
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
