//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestEveryApprovalRouteRefusesABreakOfTheForm(t *testing.T) {
	t.Parallel()
	for _, fault := range append(slices.Clone(testserver.FormFaults), procedureFaults...) {
		t.Run(fault.Name, func(t *testing.T) {
			t.Parallel()
			requireEveryApprovalRouteRefuses(t, newRootedFormTree(t), fault)
		})
	}
	fault := testserver.FormFaults[0]
	t.Run("path 6 control: the issue stays outside the root", func(t *testing.T) {
		t.Parallel()
		tree := newRootedFormTree(t)
		outside := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Reopened outside the root", fault.Document(fault.Broken))
		request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, outside.PrimaryArtifactID, nil)).Ask.ID
		seq := testserver.ReopenFormIssue(t, tree, outside.Key)
		requireRestoredOpen(t, tree, outside.Key, seq, request)
	})
	t.Run("path 6 control: the server names no root", func(t *testing.T) {
		t.Parallel()
		unnamed := testserver.NewSpecFormTree(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now())})
		issue := apitest.CreateFormIssue(t, unnamed.Handler, unnamed.Outside, "Reopened with no root named", fault.Document(fault.Broken))
		request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, unnamed.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
		apitest.ReparentFormIssue(t, unnamed.Handler, issue.Key, unnamed.Root)
		seq := testserver.ReopenFormIssue(t, unnamed, issue.Key)
		requireRestoredOpen(t, unnamed, issue.Key, seq, request)
	})
}

func newRootedFormTree(t *testing.T) testserver.SpecFormTree {
	t.Helper()
	return clonedSpecFormTree(t, specFormTreeTemplate, testserver.TestServerOptions{
		SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now()),
		DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true},
	}, nil)
}

func requireEveryApprovalRouteRefuses(t *testing.T, tree testserver.SpecFormTree, fault testserver.FormFault) {
	t.Helper()
	first := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Broken at first: "+fault.Name, fault.Document(fault.Broken))
	testserver.AwaitSettled(t, tree.Database, first.PrimaryArtifactID)
	before := readFormState(t, tree.Database, first.Key)
	requireFormRefusal(t, "path 1, open a request", apitest.RequestFormApproval(t, tree.Handler, first.PrimaryArtifactID, nil), specform.ActRequest, fault.Findings(first, 1)...)
	requireFormRefusal(t, "path 3 with no request open", apitest.ReviewFormDocument(t, tree.Handler, first.PrimaryArtifactID, "approved", ""), specform.ActApproval, fault.Findings(first, 1)...)
	requireFormRefusal(t, "path 4 with no request open", apitest.ReviewFormVersion(t, tree.Handler, first.PrimaryArtifactID, 1, "approved"), specform.ActApproval, fault.Findings(first, 1)...)
	testserver.AwaitSettled(t, tree.Database, first.PrimaryArtifactID)
	if after := readFormState(t, tree.Database, first.Key); after != before {
		t.Fatalf("the refused writes on the first version changed %+v to %+v", before, after)
	}

	moved := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Broken by an edit: "+fault.Name, fault.Document(fault.Clean))
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, moved.PrimaryArtifactID, nil)).Ask.ID
	fault.Revise(t, tree.Handler, moved)
	testserver.AwaitSettled(t, tree.Database, moved.PrimaryArtifactID)
	before = readFormState(t, tree.Database, moved.Key)
	requireFormRefusal(t, "path 2, hand the moved request back", apitest.RequestFormApproval(t, tree.Handler, moved.PrimaryArtifactID, nil), specform.ActRequest, fault.Findings(moved, 2)...)
	requireFormRefusal(t, "path 3 on the moved request", apitest.ReviewFormDocument(t, tree.Handler, moved.PrimaryArtifactID, "approved", ""), specform.ActApproval, fault.Findings(moved, 2)...)
	requireFormRefusal(t, "path 4 on the moved request", apitest.ReviewFormVersion(t, tree.Handler, moved.PrimaryArtifactID, 2, "approved"), specform.ActApproval, fault.Findings(moved, 2)...)
	requireFormRefusal(t, "path 5 on the moved request", answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, ""), specform.ActApproval, fault.Findings(moved, 2)...)
	testserver.AwaitSettled(t, tree.Database, moved.PrimaryArtifactID)
	if after := readFormState(t, tree.Database, moved.Key); after != before {
		t.Fatalf("the refused writes on the moved request changed %+v to %+v", before, after)
	}
	if got := testserver.ReadBlockAsk(t, tree.Handler, ask); got.State != "open" {
		t.Fatalf("the moved request = %s, want it still open", got.State)
	}

	reparented := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Moved under the root: "+fault.Name, fault.Document(fault.Broken))
	opened := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, reparented.PrimaryArtifactID, nil))
	if opened.SpecForm != nil {
		t.Fatalf("a request outside the root answered spec_form %#v, want none", opened.SpecForm)
	}
	apitest.ReparentFormIssue(t, tree.Handler, reparented.Key, tree.Root)
	testserver.AwaitSettled(t, tree.Database, reparented.PrimaryArtifactID)
	before = readFormState(t, tree.Database, reparented.Key)
	requireFormRefusal(t, "path 5 on a request moved under the root", answerFormApproval(t, tree.Handler, opened.Ask.ID, docs.ApprovalOptionApprove, ""), specform.ActApproval, fault.Findings(reparented, 1)...)
	testserver.AwaitSettled(t, tree.Database, reparented.PrimaryArtifactID)
	if after := readFormState(t, tree.Database, reparented.Key); after != before {
		t.Fatalf("the refused answer changed %+v to %+v", before, after)
	}

	reopened := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Reopened under the root: "+fault.Name, fault.Document(fault.Broken))
	request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, reopened.PrimaryArtifactID, nil)).Ask.ID
	question := apitest.CreateSessionAsk(t, tree.Handler, reopened.Key, "Which region takes the first wave?")
	apitest.ReparentFormIssue(t, tree.Handler, reopened.Key, tree.Root)
	seq := testserver.ReopenFormIssue(t, tree, reopened.Key)
	testserver.RequireLeftResolved(t, tree.Handler, tree.Database, reopened.Key, seq, request, strings.Join(fault.Lines(1), "\n"), model.Actor{Kind: "user", ID: "alice"})
	requireRestoredOpen(t, tree, reopened.Key, seq, question)
	var order string
	if err := tree.Database.Pool.QueryRow(t.Context(), `
		select string_agg(type || ' ' || (payload->>'id'), ', ' order by seq) from events
		where issue_key = $1 and seq > $2 and type in ('ask.opened', 'ask.resolved')
	`, reopened.Key, seq).Scan(&order); err != nil {
		t.Fatalf("read the events of the reopening: %v", err)
	}
	if want := "ask.opened " + question + ", ask.resolved " + request; order != want {
		t.Errorf("the reopening wrote %q, want the asks that opened first: %q", order, want)
	}
	testserver.AwaitSettled(t, tree.Database, reopened.PrimaryArtifactID)
	reviews := readFormState(t, tree.Database, reopened.Key).reviews
	answered := answerFormApproval(t, tree.Handler, request, docs.ApprovalOptionApprove, "")
	if answered.Code != http.StatusConflict || strings.Contains(answered.Body.String(), "SPEC_FORM") {
		t.Fatalf("approve the request the reopen left resolved: status=%d body=%s, want 409 for a request that is not open",
			answered.Code, answered.Body.String())
	}
	testserver.AwaitSettled(t, tree.Database, reopened.PrimaryArtifactID)
	if after := readFormState(t, tree.Database, reopened.Key).reviews; after != reviews {
		t.Fatalf("the refused answer wrote %d reviews", after-reviews)
	}
}

func TestARequestForChangesIsNotGated(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	fault := testserver.FormFaults[0]
	for _, path := range []string{"path 3", "path 5"} {
		t.Run(path, func(t *testing.T) {
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Changes asked on "+path, fault.Document(fault.Clean))
			ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
			apitest.ReviseDocument(t, tree.Handler, issue.PrimaryArtifactID, fault.Clean, fault.Broken, 2)
			var refused, sent *httptest.ResponseRecorder
			if path == "path 3" {
				refused = apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", "")
			} else {
				refused = answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, "")
			}
			reason := requireFormRefusal(t, path+" approve", refused, specform.ActApproval, fault.Findings(issue, 2)...).ChangesReason
			if path == "path 3" {
				if sent = apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "changes_requested", reason); sent.Code != http.StatusCreated {
					t.Fatalf("request changes: status=%d body=%s, want 201", sent.Code, sent.Body.String())
				}
			} else if sent = answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionRequestChanges, reason); sent.Code != http.StatusOK {
				t.Fatalf("answer Request changes: status=%d body=%s, want 200", sent.Code, sent.Body.String())
			}
			read := readAuthorAsk(t, tree.Handler, ask)
			if read.Answer == nil || !reflect.DeepEqual(read.Answer.Selected, []string{docs.ApprovalOptionRequestChanges}) ||
				read.Answer.Text == nil || *read.Answer.Text != reason {
				t.Fatalf("the author reads the answer %#v, want Request changes with the reason %q", read.Answer, reason)
			}
		})
	}
	t.Run("path 3 with no request open", func(t *testing.T) {
		issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Changes asked with no request", fault.Document(fault.Broken))
		reason := requireFormRefusal(t, "approve", apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", ""), specform.ActApproval, fault.Findings(issue, 1)...).ChangesReason
		sent := apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "changes_requested", reason)
		if sent.Code != http.StatusCreated {
			t.Fatalf("request changes: status=%d body=%s, want 201", sent.Code, sent.Body.String())
		}
		review := apitest.DecodeBody[model.ArtifactReview](t, sent)
		if review.AskID != nil || review.Reason == nil || *review.Reason != reason {
			t.Fatalf("review = %#v, want no ask and the reason %q", review, reason)
		}
		listed := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", nil, "alice")
		if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), jsonString(t, reason)) {
			t.Fatalf("the document's reviews: status=%d body=%s, want the reason", listed.Code, listed.Body.String())
		}
		var payload string
		if err := tree.Database.Pool.QueryRow(context.Background(), `
			select payload::text from events where issue_key = $1 and type = 'artifact.changes_requested' order by seq desc limit 1
		`, issue.Key).Scan(&payload); err != nil {
			t.Fatalf("read the artifact.changes_requested event: %v", err)
		}
		if !strings.Contains(payload, jsonString(t, reason)) {
			t.Fatalf("artifact.changes_requested payload = %s, want the reason", payload)
		}
	})
}

func readAuthorAsk(t *testing.T, handler http.Handler, ask string) model.Ask {
	t.Helper()
	read := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("the author reads ask %s: status=%d body=%s", ask, read.Code, read.Body.String())
	}
	return apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, read).Ask
}

func jsonString(t *testing.T, value string) string {
	t.Helper()
	encoded, err := core.EncodeJSONForTest(value)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(encoded), `"`)
}

const twentyFiveWords = "Dispatch shows the person each question of each issue that the person follows, with the time of the question and the name of its project. " +
	"Dispatch shows the person each approval request that waits on the person, with the document, its version and the short summary that its agent wrote."

func TestAnApprovalRouteTakesAStatementOfTwoSentencesOfTwentyFiveWords(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	statement := testserver.FormFault{Node: "show-person", Kind: specform.KindStatement, Clean: "Dispatch shows the person each question.", Broken: twentyFiveWords}

	first := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Path 1 control", statement.Document(twentyFiveWords))
	read := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, first.PrimaryArtifactID, nil))
	if read.SpecForm == nil || read.SpecForm.Root != "ACME-1" || read.SpecForm.Texts[specform.KindStatement] != 1 {
		t.Fatalf("spec_form = %#v, want root ACME-1 and one statement read", read.SpecForm)
	}

	moved := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Path 2 control", statement.Document(statement.Clean))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, moved.PrimaryArtifactID, nil))
	apitest.ReviseDocument(t, tree.Handler, moved.PrimaryArtifactID, statement.Clean, twentyFiveWords, 2)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, moved.PrimaryArtifactID, nil))

	header := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Path 3 control", statement.Document(twentyFiveWords))
	if response := apitest.ReviewFormDocument(t, tree.Handler, header.PrimaryArtifactID, "approved", ""); response.Code != http.StatusCreated {
		t.Fatalf("path 3: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	versioned := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Path 4 control", statement.Document(twentyFiveWords))
	if response := apitest.ReviewFormVersion(t, tree.Handler, versioned.PrimaryArtifactID, 1, "approved"); response.Code != http.StatusCreated {
		t.Fatalf("path 4: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	inbox := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Path 5 control", statement.Document(statement.Clean))
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, inbox.PrimaryArtifactID, nil)).Ask.ID
	apitest.ReviseDocument(t, tree.Handler, inbox.PrimaryArtifactID, statement.Clean, twentyFiveWords, 2)
	if response := answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
		t.Fatalf("path 5: status=%d body=%s, want 200", response.Code, response.Body.String())
	}

	reopened := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Path 6 control", statement.Document(twentyFiveWords))
	request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, reopened.PrimaryArtifactID, nil)).Ask.ID
	apitest.ReparentFormIssue(t, tree.Handler, reopened.Key, tree.Root)
	seq := testserver.ReopenFormIssue(t, tree, reopened.Key)
	requireRestoredOpen(t, tree, reopened.Key, seq, request)
	if response := answerFormApproval(t, tree.Handler, request, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
		t.Fatalf("path 6: approve the restored request: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func requireScope(t *testing.T, read documents.SpecFormReadForTest, scope string, root *string) {
	t.Helper()
	if read.Scope != scope || !reflect.DeepEqual(read.Root, root) {
		t.Fatalf("read = scope %q, root %v; want %q, %v", read.Scope, apitest.PtrText(read.Root), scope, apitest.PtrText(root))
	}
}

func TestNoRootNamedCoversNothing(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Under an unnamed root", testserver.FormFaults[0].Document(testserver.FormFaults[0].Broken))
	if read := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)); read.SpecForm != nil {
		t.Fatalf("spec_form = %#v, want none", read.SpecForm)
	}
	read := testserver.SpecFormReadOf(t, tree.Handler, issue.PrimaryArtifactID)
	requireScope(t, read, "no_root", nil)
	if read.InScope || read.RefusesApproval || read.FindingsTotal != 1 {
		t.Fatalf("read = %#v, want out of scope, refusing nothing, with its one finding", read)
	}
}

func TestAnUnrelatedTreeWithTermsMdIsNotRefused(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	terms := testserver.UploadFormDocument(t, tree.Handler, tree.Outside, "terms.md", "# Terms\n\n- **work unit**: A piece of work that one agent does.\n")
	if response := apitest.ReviewFormDocument(t, tree.Handler, terms.ID, "approved", ""); response.Code != http.StatusCreated {
		t.Fatalf("approve the other tree's terms.md: status=%d body=%s", response.Code, response.Body.String())
	}
	child := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Under the other tree", testserver.FormFaults[0].Document(testserver.FormFaults[0].Broken))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, child.PrimaryArtifactID, nil))
	requireScope(t, testserver.SpecFormReadOf(t, tree.Handler, child.PrimaryArtifactID), "outside", nil)
}

func TestACoveredLevelsNotesAreNotRefused(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	level := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A level with notes", "# Level\n\nThe level.\n")
	notes := testserver.UploadFormDocument(t, tree.Handler, level.Key, "notes.md", testserver.FormFaults[0].Document(testserver.FormFaults[0].Broken))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, notes.ID, nil))
	read := testserver.SpecFormReadOf(t, tree.Handler, notes.ID)
	requireScope(t, read, "not_spec", new("ACME-1"))
	if read.Plays != "" {
		t.Fatalf("notes.md plays %q, want nothing", read.Plays)
	}
}

// A root's own spec holds the design, which is not written in the form, so it is not judged.
func TestTheRootsOwnDocumentsAreNotRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	apitest.SeedPeople(t, database, "ada.lovelace@example.com")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", response.Code, response.Body.String())
	}
	root := apitest.CreateFormIssue(t, handler, "", "A root that breaks the form", testserver.FormFaults[0].Document(testserver.FormFaults[0].Broken))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, handler, root.PrimaryArtifactID, nil))
	requireScope(t, testserver.SpecFormReadOf(t, handler, root.PrimaryArtifactID), "root", new("ACME-1"))
}

// The nearest named root decides: a named root inside another covers its own subtree, and its own
// spec is not covered.
func TestTheNearestNamedRootDecides(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1,ACME-5", DocumentClock: clocktest.New(time.Now())})
	for _, filler := range []string{"Third issue", "Fourth issue"} {
		apitest.CreateFormIssue(t, tree.Handler, "", filler, "# Filler\n\n"+filler+".\n")
	}
	inner := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The inner root", testserver.FormFaults[0].Document(testserver.FormFaults[0].Broken))
	leaf := apitest.CreateFormIssue(t, tree.Handler, inner.Key, "Under the inner root", testserver.FormFaults[0].Document(testserver.FormFaults[0].Clean))
	if inner.Key != "ACME-5" || leaf.Key != "ACME-6" {
		t.Fatalf("the inner root and its child are %s and %s, want ACME-5 and ACME-6", inner.Key, leaf.Key)
	}
	read := testserver.SpecFormReadOf(t, tree.Handler, leaf.PrimaryArtifactID)
	requireScope(t, read, "covered", new("ACME-5"))
	requireScope(t, testserver.SpecFormReadOf(t, tree.Handler, inner.PrimaryArtifactID), "root", new("ACME-5"))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, inner.PrimaryArtifactID, nil))
}

// A reparent out of the root takes the issue's documents out of scope, which the read shows.
func TestAReparentOutOfTheRootShowsOnTheRead(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Moved out of the root", testserver.FormFaults[0].Document(testserver.FormFaults[0].Broken))
	requireScope(t, testserver.SpecFormReadOf(t, tree.Handler, issue.PrimaryArtifactID), "covered", new("ACME-1"))
	apitest.ReparentFormIssue(t, tree.Handler, issue.Key, tree.Outside)
	requireScope(t, testserver.SpecFormReadOf(t, tree.Handler, issue.PrimaryArtifactID), "outside", nil)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil))
}

// A renewal hands back every document the open request names, at the version an edit moved it to,
// so the gate judges them all, not only the document the renewal names.
func TestARenewJudgesTheDocumentsTheHandBackGives(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A spec and its checks", testserver.FormFaults[0].Document(testserver.FormFaults[0].Clean))
	const cleanClaim = "Dispatch refuses a write that breaks the document schema."
	verification := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md", "# Verification\n\n:::check{#refuse-write}\n"+cleanClaim+"\n:::\n")
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true}))
	longClaim := testserver.FormFaults[1].Broken
	apitest.ReviseDocument(t, tree.Handler, verification.ID, cleanClaim, longClaim, 2)
	claimFinding := func(rule specform.Rule, detail string) core.SpecFormFindingForTest {
		return core.SpecFormFindingForTest{Document: "verification.md", ArtifactID: verification.ID, Version: 2, Finding: specform.Finding{
			Node: "refuse-write", Kind: specform.KindClaim, Where: "verification.md version 2",
			Rule: rule, Detail: detail, Excerpt: longClaim,
		}}
	}
	requireFormRefusal(t, "renew naming the spec alone", apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil), specform.ActRequest, claimFinding("sentence-words", testserver.FormFaults[1].Detail), claimFinding("ste100-long-sentence", testserver.FormFaults[1].SteLong))
}

// The read route answers the findings of any document with no side effect, and says whether the
// form refuses its approval, which root covers it and the part it plays.
func TestSpecFormReadNamesEachFinding(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	fault := testserver.FormFaults[0]
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Read before a request", fault.Document(fault.Broken))
	testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
	before := readFormState(t, tree.Database, issue.Key)
	read := testserver.SpecFormReadOf(t, tree.Handler, issue.PrimaryArtifactID)
	read.FindingLines = nil
	want := documents.SpecFormReadForTest{
		ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1,
		InScope: true, Scope: "covered", Plays: "spec", Root: new("ACME-1"),
		Texts: map[specform.Kind]int{
			specform.KindStatement: 1, specform.KindClaim: 0, specform.KindProcedure: 0, specform.KindFailingExample: 0,
			specform.KindName: 0, specform.KindPurpose: 0, specform.KindDefinition: 0,
		},
		Findings: fault.Findings(issue, 1), FindingsTotal: 1,
		Terms: []core.SpecFormTermForTest{}, Unread: []core.SpecFormUnreadForTest{}, RefusesApproval: true,
	}
	if !reflect.DeepEqual(read, want) {
		t.Fatalf("read =\n%#v\nwant\n%#v", read, want)
	}
	testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
	if after := readFormState(t, tree.Database, issue.Key); after != before {
		t.Fatalf("the read changed %+v to %+v", before, after)
	}
	verification := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md", "# Verification\n\n:::check{#store-comment}\nDispatch stores each comment.\n:::\n")
	if read := testserver.SpecFormReadOf(t, tree.Handler, verification.ID); read.Plays != "verification" || read.Scope != "covered" || read.FindingsTotal != 0 || read.RefusesApproval {
		t.Fatalf("the Verification document's read = %#v, want plays verification, covered, no finding", read)
	}
	notes := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "notes.md", "# Notes\n\nA note.\n")
	if read := testserver.SpecFormReadOf(t, tree.Handler, notes.ID); read.Plays != "" || read.Scope != "not_spec" {
		t.Fatalf("notes.md's read = %#v, want plays nothing, not_spec", read)
	}
	uncovered := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Read outside the root", fault.Document(fault.Broken))
	read = testserver.SpecFormReadOf(t, tree.Handler, uncovered.PrimaryArtifactID)
	if read.InScope || read.Scope != "outside" || read.RefusesApproval || !reflect.DeepEqual(read.Findings, fault.Findings(uncovered, 1)) {
		t.Fatalf("an uncovered document's read = %#v, want out of scope with its finding listed", read)
	}
	if response := apitest.SessionRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/spec-form", nil); response.Code != http.StatusOK {
		t.Fatalf("an agent's read: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/spec-form", nil, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("a read with no credential: status=%d body=%s, want 401", response.Code, response.Body.String())
	}

	path := "/artifacts/" + issue.PrimaryArtifactID + "/spec-form"
	for _, query := range []string{"", "?version=1"} {
		v1 := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1"+path+query, nil, "alice")
		v2 := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v2"+path+query, nil, "alice")
		if v2.Code != http.StatusOK || v2.Body.String() != v1.Body.String() {
			t.Errorf("GET /api/v2%s%s: status=%d body=%s, want 200 with the answer of /api/v1, %s", path, query, v2.Code, v2.Body.String(), v1.Body.String())
		}
		if link, want := v1.Header().Values("Link"), apitest.SuccessorLinkOf("/api/v2"+path); !slices.Equal(link, []string{want}) {
			t.Errorf("GET /api/v1%s%s links %q, want %q", path, query, link, want)
		}
	}
	attachment := apitest.MultipartRequest(t, tree.Handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "log.txt"},
		"log.txt", "text/plain", []byte("A log line.\n"), "alice")
	if attachment.Code != http.StatusCreated {
		t.Fatalf("upload a file: status=%d body=%s", attachment.Code, attachment.Body.String())
	}
	file := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, attachment).Artifact.ID
	unsettled := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "unsettled.md", "# Unsettled\n\nNo version.\n")
	testserver.AwaitSettled(t, tree.Database, unsettled.ID)
	apitest.SeedExec(t, tree.Database, "remove the version of unsettled.md", `delete from artifact_versions where artifact_id = $1`, unsettled.ID)
	for _, refused := range []struct {
		path   string
		status int
		code   string
	}{
		{path + "?version=0", http.StatusBadRequest, "INVALID_QUERY"},
		{path + "?version=one", http.StatusBadRequest, "INVALID_QUERY"},
		{path + "?version=2147483648", http.StatusBadRequest, "INVALID_QUERY"},
		{path + "?number=1", http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
		{path + "?version=99", http.StatusNotFound, "VERSION_NOT_FOUND"},
		{"/artifacts/00000000-0000-0000-0000-00000000c0de/spec-form", http.StatusNotFound, "ARTIFACT_NOT_FOUND"},
		{"/artifacts/" + file + "/spec-form", http.StatusBadRequest, "NOT_DOCUMENT"},
		{"/artifacts/" + unsettled.ID + "/spec-form", http.StatusConflict, "NO_VERSION"},
	} {
		response := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v2"+refused.path, nil, "alice")
		if refusal := apitest.DecodeBody[apitest.RefusedAnswer](t, response); response.Code != refused.status || refusal.Code != refused.code {
			t.Errorf("GET /api/v2%s: status=%d body=%s, want %d %s", refused.path, response.Code, response.Body.String(), refused.status, refused.code)
		}
		if contentType := response.Header().Get("Content-Type"); contentType != "application/problem+json" {
			t.Errorf("GET /api/v2%s answered Content-Type %q, want a problem document", refused.path, contentType)
		}
	}
}

// The refusal lists 20 findings and counts the rest, with the command that lists them all at the
// version that the refusal judged: the second version of the spec, whose first version is clean.
func TestTheRefusalListsTwentyAndCountsTheRest(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	var spec strings.Builder
	spec.WriteString("# Spec\n")
	for index := 1; index <= 23; index++ {
		fmt.Fprintf(&spec, "\n:::requirement{#s%d}\n%s\n:::\n", index, testserver.FormFaults[0].Broken)
	}
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Twenty-three broken statements", testserver.FormFaults[0].Document(testserver.FormFaults[0].Clean))
	testserver.UploadFormDocument(t, tree.Handler, issue.Key, "spec.md", spec.String())
	response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
	if response.Code != http.StatusConflict {
		t.Fatalf("request: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[core.SpecFormErrorForTest](t, response)
	if body.FindingsTotal != 23 || len(body.Findings) != 23 {
		t.Fatalf("refusal = total %d, %d findings, want 23 and 23", body.FindingsTotal, len(body.Findings))
	}
	if command := "dispatch spec-form --issue " + issue.Key + " --artifact spec.md --version 2 "; !strings.Contains(body.Refusal, command) {
		t.Fatalf("the refusal does not give the command %q:\n%s", command, body.Refusal)
	}
}

// The head of a refusal counts the texts that break the form, and findings_total counts the
// findings: a statement with three faults is one text with a line for each fault, in the refusal of
// the agent's request, in the refusal of the person's approval and in the reason that Request
// changes sends.
func TestTheRefusalHeadCountsTheTextsAndTheTotalCountsTheFindings(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	const body = "Dispatch spins up a seamless lease; it starts. It ends."
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "One statement with three faults", "# Spec\n\n:::requirement{#lease}\n"+body+"\n:::\n")
	var want []core.SpecFormFindingForTest
	for _, fault := range []struct{ rule, detail string }{
		{"ste100-phrasal-verb", `ASD-STE100 does not permit the phrasal verb: "spins up"`},
		{"ste100-marketing-adjective", `ASD-STE100 does not permit the marketing adjective: "seamless"`},
		{"ste100-semicolon", `ASD-STE100 does not permit a semicolon: ";"`},
	} {
		want = append(want, core.SpecFormFindingForTest{
			Document: "spec.md", ArtifactID: issue.PrimaryArtifactID, Version: 1,
			Finding: specform.Finding{
				Node: "lease", Kind: specform.KindStatement, Where: "spec.md version 1",
				Rule: specform.Rule(fault.rule), Detail: fault.detail, Excerpt: body,
			},
		})
	}
	requireFormRefusal(t, "request", apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil), specform.ActRequest, want...)
	requireFormRefusal(t, "approval", apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", ""), specform.ActApproval, want...)
}

// The gate reads the version the request names, not the live text a browser holds unsettled. The
// document service settles on a fake clock that the test never moves, so the browser's text stays
// live while the test runs, and it knows people, so the browser's socket is let in.
func TestTheGateReadsTheNamedVersion(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureFrom(t, "ACME-1", clocktest.New(time.Now()))
	tree := testserver.SeedSpecFormTree(t, f.Handler, f.Database, f.Deps)
	documentService := f.Documents
	fault := testserver.FormFaults[0]
	clean := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Clean version, broken live text", fault.Document(fault.Clean))
	apitest.WriteBrowserDocument(t, documentService, clean.PrimaryArtifactID, fault.Document(fault.Broken))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, clean.PrimaryArtifactID, nil))
	broken := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Broken version, clean live text", fault.Document(fault.Broken))
	apitest.WriteBrowserDocument(t, documentService, broken.PrimaryArtifactID, fault.Document(fault.Clean))
	requireFormRefusal(t, "request", apitest.RequestFormApproval(t, tree.Handler, broken.PrimaryArtifactID, nil), specform.ActRequest, fault.Findings(broken, 1)...)
}

// A person's name whose part is the name of a component of the approved spec under the root is a
// noun of the system and one part of a name, which is no name. The control: before that spec is
// approved, the same words name a person.
func TestTheGateKnowsTheComponentNamesUnderItsRoot(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	apitest.SeedPeople(t, tree.Database, "dispatch.admin@example.com")
	component := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The components",
		"# Components\n\n## Dispatch (component `dispatch`)\n\nThe server keeps each issue and each document.\n")
	user := testserver.FormFault{Node: "reach-owner", Kind: specform.KindStatement, Broken: "Each issue reaches Dispatch Admin before its owner starts work.",
		Rule: "person", Detail: `it names a person: "Dispatch Admin"`}
	statement := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Uses a component name", user.Document(user.Broken))
	requireFormRefusal(t, "before the component is approved", apitest.RequestFormApproval(t, tree.Handler, statement.PrimaryArtifactID, nil), specform.ActRequest, user.Findings(statement, 1)...)
	if response := apitest.ReviewFormDocument(t, tree.Handler, component.PrimaryArtifactID, "approved", ""); response.Code != http.StatusCreated {
		t.Fatalf("approve the components: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, statement.PrimaryArtifactID, nil))
}

// The judgment of the form reads the issues under its root as everyReader (approvedSpecTexts), the
// reader that the rule of graph_reader.go names for a read whose answer every reader reads, and no
// acting person: an issue under the root reserved for its author gives the judgment no approved
// component name, also in the judgment of that author's own approval, so a person's name whose part
// is that component's name is still a name there. The store's writers take no issue reserved for
// its author (graphstore.ErrVisibilityNotAdmitted), so the test seeds the issue's node straight
// into the store as such a write would store it (reserveIssueForAuthor), as the tests of
// node_visibility_test.go seed theirs. The control: the same issue, not reserved, gives the name,
// and the same approval passes.
func TestTheGateReadsTheIssuesUnderItsRootAsEveryReader(t *testing.T) {
	t.Parallel()
	user := testserver.FormFault{Node: "reach-owner", Kind: specform.KindStatement, Broken: "Each issue reaches Dispatch Admin before its owner starts work.",
		Rule: "person", Detail: `it names a person: "Dispatch Admin"`}
	for _, reserved := range []bool{true, false} {
		name := "the components reserved for their author"
		if !reserved {
			name = "the control: the components that every reader reads"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			apitest.SeedPeople(t, tree.Database, "dispatch.admin@example.com")
			component := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The components",
				"# Components\n\n## Dispatch (component `dispatch`)\n\nThe server keeps each issue and each document.\n")
			if response := apitest.ReviewFormDocument(t, tree.Handler, component.PrimaryArtifactID, "approved", ""); response.Code != http.StatusCreated {
				t.Fatalf("approve the components: status=%d body=%s", response.Code, response.Body.String())
			}
			if reserved {
				reserveIssueForAuthor(t, tree.Database, component.Key)
			}
			statement := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Uses a component name", user.Document(user.Broken))
			approval := apitest.ReviewFormDocument(t, tree.Handler, statement.PrimaryArtifactID, "approved", "")
			if reserved {
				requireFormRefusal(t, "the author's approval beside the components reserved for that author", approval, specform.ActApproval, user.Findings(statement, 1)...)
			} else if approval.Code != http.StatusCreated {
				t.Errorf("the control: the approval beside the components that every reader reads: status=%d body=%s, want 201", approval.Code, approval.Body.String())
			}
		})
	}
}

func reserveIssueForAuthor(t *testing.T, database *store.Store, key string) {
	t.Helper()
	ctx := context.Background()
	author := apitest.PrivateNodeAuthor()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write of issue %s: %v", key, err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: "issue", ID: key, Supertag: "issue", State: graphstore.StateLive,
		MadeAt: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC), MadeBy: author, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("write the reserved issue %s: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reserved issue %s: %v", key, err)
	}
}
