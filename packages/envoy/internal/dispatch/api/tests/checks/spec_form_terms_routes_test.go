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
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	apiMoveDocuments "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
)

const (
	otherSession = "The record of one agent process in Envoy."
)

func alreadyDefines(where string) string {
	return where + " already defines this term. Use that definition, or change it there and request approval of that document. When that issue has the status done, reopen it first"
}

func approveTermsMd(t *testing.T, tree testserver.SpecFormTree, issue, markdown string) model.Artifact {
	t.Helper()
	terms := testserver.UploadFormDocument(t, tree.Handler, issue, "terms.md", markdown)
	apitest.ApproveFormDocument(t, tree.Handler, terms.ID)
	return terms
}

func definitionFinding(name, artifactID string, version int, term, definition, rule, detail string) core.SpecFormFindingForTest {
	return core.SpecFormFindingForTest{
		Document: name, ArtifactID: artifactID, Version: version,
		Finding: specform.Finding{
			Node: term, Kind: specform.KindDefinition, Where: fmt.Sprintf("%s version %d", name, version),
			Rule: specform.Rule(rule), Detail: detail, Excerpt: definition,
		},
	}
}

var secondSession = testserver.FormFault{
	Name: "a second definition", Node: "session", Kind: specform.KindDefinition,
	Clean: apitest.TermLine("lease", apitest.LeaseDefinition), Broken: apitest.TermLine("session", otherSession), Excerpt: otherSession,
	Rule: "term-second-definition", Detail: alreadyDefines("terms.md version 1 of ACME-1"),
}

func TestEveryApprovalRouteRefusesASecondDefinition(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	requireEveryApprovalRouteRefuses(t, tree, secondSession)
}

func TestTheListCountsOnlyApprovedVersions(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	heartbeat := "The registration that a session sends again every 90 seconds."
	terms := approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition), apitest.TermLine("heartbeat", heartbeat)))
	apitest.ReviseDocument(t, tree.Handler, terms.ID, apitest.TermLine("heartbeat", heartbeat), apitest.TermLine("lease", apitest.LeaseDefinition), 2)
	apitest.ReviseDocument(t, tree.Handler, terms.ID, apitest.TermLine("session", apitest.SessionDefinition), apitest.TermLine("session", otherSession), 3)
	testserver.AwaitSettled(t, tree.Database, terms.ID)
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	approved := []core.SpecFormTermForTest{
		{Term: "heartbeat", Definition: heartbeat, Document: "terms.md", Version: 1, Issue: "ACME-1"},
		{Term: "session", Definition: apitest.SessionDefinition, Document: "terms.md", Version: 1, Issue: "ACME-1"},
	}
	testserver.RequireTerms(t, tree.Handler, issue.PrimaryArtifactID, approved...)
	testserver.RequireTerms(t, tree.Handler, terms.ID, approved...)
	read := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil))
	if read.SpecForm == nil || read.SpecForm.Terms != 2 {
		t.Fatalf("spec_form = %#v, want the two terms of the list counted", read.SpecForm)
	}
}

func TestAChangeRequestsApprovedTermsJoinTheList(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	change := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, change.PrimaryArtifactID)
	again := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease again", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
	finding := definitionFinding("spec.md", again.PrimaryArtifactID, 1, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+change.Key))
	requireFormRefusal(t, "request", apitest.RequestFormApproval(t, tree.Handler, again.PrimaryArtifactID, nil), specform.ActRequest, finding)
}

func TestATermThatAChangeRequestDefinesIsChangedInThatRequest(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	change := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, change.PrimaryArtifactID)
	terms := testserver.UploadFormDocument(t, tree.Handler, tree.Root, "terms.md",
		apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition), apitest.TermLine("lease", apitest.OtherLease)))
	finding := definitionFinding("terms.md", terms.ID, 1, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+change.Key))
	requireFormRefusal(t, "request of terms.md", apitest.RequestFormApproval(t, tree.Handler, terms.ID, nil), specform.ActRequest, finding)
	apitest.ReviseDocument(t, tree.Handler, change.PrimaryArtifactID, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", apitest.OtherLease), 2)
	testserver.AwaitSettled(t, tree.Database, change.PrimaryArtifactID)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, change.PrimaryArtifactID, nil))
}

func TestADocumentReplacingItsOwnApprovedTermsIsNotRefused(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	change := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease",
		apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition))+"\n:::requirement{#store-comment}\nDispatch stores each comment.\n:::\n")
	apitest.ApproveFormDocument(t, tree.Handler, change.PrimaryArtifactID)
	apitest.ReviseDocument(t, tree.Handler, change.PrimaryArtifactID, "Dispatch stores each comment.", "Dispatch keeps each comment.", 2)
	testserver.AwaitSettled(t, tree.Database, change.PrimaryArtifactID)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, change.PrimaryArtifactID, nil))
}

func TestTermsMdItselfMayChangeADefinition(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	terms := approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	apitest.ReviseDocument(t, tree.Handler, terms.ID, apitest.TermLine("session", apitest.SessionDefinition), apitest.TermLine("session", otherSession), 2)
	testserver.AwaitSettled(t, tree.Database, terms.ID)
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, terms.ID, nil)).Ask.ID
	testserver.RequireTerms(t, tree.Handler, terms.ID, core.SpecFormTermForTest{Term: "session", Definition: apitest.SessionDefinition, Document: "terms.md", Version: 1, Issue: "ACME-1"})
	if response := answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
		t.Fatalf("approve terms.md version 2: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	testserver.RequireTerms(t, tree.Handler, terms.ID, core.SpecFormTermForTest{Term: "session", Definition: otherSession, Document: "terms.md", Version: 2, Issue: "ACME-1"})
}

func TestALevelsOwnTermsMdMakesNoSecondList(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	level := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A level", "# Level\n\nThe level.\n")
	approveTermsMd(t, tree, level.Key, apitest.TermsMd(apitest.TermLine("lease", apitest.LeaseDefinition)))
	child := apitest.CreateFormIssue(t, tree.Handler, level.Key, "Under the level", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, child.PrimaryArtifactID, nil))
	testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID,
		core.SpecFormTermForTest{Term: "session", Definition: apitest.SessionDefinition, Document: "terms.md", Version: 1, Issue: "ACME-1"})
}

func TestBeforeTermsMdIsApprovedTheListIsTheApprovedRequests(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	testserver.UploadFormDocument(t, tree.Handler, tree.Root, "terms.md", apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	change := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, change.PrimaryArtifactID)
	other := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Reads the list", testserver.FormFaults[0].Document(testserver.FormFaults[0].Clean))
	testserver.RequireTerms(t, tree.Handler, other.PrimaryArtifactID,
		core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: change.Key})
}

func TestASecondDefinitionInAClosedIssueSaysToReopenIt(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	change := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, change.PrimaryArtifactID)
	apitest.CloseIssue(t, tree.Handler, change.Key)
	again := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease again", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
	finding := definitionFinding("spec.md", again.PrimaryArtifactID, 1, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+change.Key))
	requireFormRefusal(t, "request", apitest.RequestFormApproval(t, tree.Handler, again.PrimaryArtifactID, nil), specform.ActRequest, finding)
	if refused := apitest.RequestFormApproval(t, tree.Handler, change.PrimaryArtifactID, nil); refused.Code != http.StatusConflict ||
		!strings.Contains(refused.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("request of the closed issue's spec: status=%d body=%s, want 409 ISSUE_CLOSED", refused.Code, refused.Body.String())
	}
	if response := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+change.Key, map[string]string{"status": "todo"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", change.Key, response.Code, response.Body.String())
	}
	apitest.ReviseDocument(t, tree.Handler, change.PrimaryArtifactID, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", apitest.OtherLease), 2)
	testserver.AwaitSettled(t, tree.Database, change.PrimaryArtifactID)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, change.PrimaryArtifactID, nil))
}

func TestARequestOfTwoDocumentsRefusesASecondDefinition(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease twice", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	verification := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md",
		"# Verification\n\n## Terms\n\n"+apitest.TermList([]string{apitest.TermLine("lease", apitest.OtherLease)}))
	finding := definitionFinding("verification.md", verification.ID, 1, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+issue.Key))
	requireFormRefusal(t, "request of both", apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true}), specform.ActRequest, finding)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil))
}

func termLineFinding(name, artifactID string, version int, term, definition, where string) core.SpecFormFindingForTest {
	return core.SpecFormFindingForTest{Document: name, ArtifactID: artifactID, Version: version, Finding: specform.Finding{
		Node: term, Kind: "term_line", Where: fmt.Sprintf("%s version %d", name, version),
		Rule: "term-second-definition", Excerpt: definition,
		Detail: where + " defines this term. This line has the form of a definition, but it is not under a heading Terms. " +
			"If it is no definition, change its form. If it is a definition, use the definition there, or change that definition and request approval of its document",
	}}
}

func TestARequestRefusesATermLineUnderAnotherHeadingThatNamesAListedTerm(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
	glossary := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Names lease under Glossary", "# Spec\n\n## Glossary\n\n- "+apitest.TermLine("lease", apitest.OtherLease)+"\n")
	finding := termLineFinding("spec.md", glossary.PrimaryArtifactID, 1, "lease", apitest.OtherLease, "spec.md version 1 of "+listed.Key)
	requireFormRefusal(t, "request of a spec with lease under Glossary", apitest.RequestFormApproval(t, tree.Handler, glossary.PrimaryArtifactID, nil), specform.ActRequest, finding)
	plain := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Names valve under Glossary", "# Spec\n\n## Glossary\n\n- "+apitest.TermLine("valve", "A part of a pump that opens and closes.")+"\n")
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, plain.PrimaryArtifactID, nil))
	apitest.ApproveFormDocument(t, tree.Handler, plain.PrimaryArtifactID)
	if _, count := testserver.ListedOf(t, tree.Handler, listed.PrimaryArtifactID, "valve"); count != 0 {
		t.Fatalf("the list holds valve %d times after the person approved a spec that names it under Glossary, want 0", count)
	}
}

func TestEachFindingOfAnotherDocumentCarriesItsIssue(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
	listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
	again := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease again", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
	glossary := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Names lease under Glossary", "# Spec\n\n## Glossary\n\n- "+apitest.TermLine("lease", apitest.OtherLease)+"\n")
	own := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines valve", apitest.SpecWithTerms(apitest.TermLine("valve", "A part of a pump that opens and closes.")))
	verification := testserver.UploadFormDocument(t, tree.Handler, own.Key, "verification.md",
		"# Verification\n\n## Glossary\n\n- "+apitest.TermLine("valve", "A part that closes a pipe.")+"\n")
	carried := func(what string, documents []model.AskApprovalDocument, rule specform.Rule, kind specform.Kind, issue string) {
		t.Helper()
		form, err := core.SpecFormSpecFormOfForTest(tree.Deps.SpecForm, context.Background(), tree.Database.Pool, conversationkit.TermsUnheld(), documents, specform.ActRequest)
		if err != nil {
			t.Fatalf("judge %s: %v", what, err)
		}
		refusal := core.SpecFormResultRefusalForTest(form, specform.ActRequest)
		if refusal == nil {
			t.Fatalf("the judgment of %s refuses nothing, want a finding of rule %s", what, rule)
		}
		for _, finding := range core.SpecFormRefusalFindingsForTest(refusal) {
			if finding.Rule == rule && finding.Kind == kind {
				if finding.Issue != issue {
					t.Errorf("the finding of %s (%s %s) carries the issue %q, want %q, the issue of the document it names: %+v",
						what, kind, rule, finding.Issue, issue, finding)
				}
				return
			}
		}
		t.Errorf("the judgment of %s holds no finding of kind %s and rule %s: %+v", what, kind, rule, core.SpecFormRefusalFindingsForTest(refusal))
	}
	spec := func(issue apitest.FormIssue) model.AskApprovalDocument {
		return model.AskApprovalDocument{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1}
	}
	carried("a second definition of a listed term", []model.AskApprovalDocument{spec(again)},
		"term-second-definition", specform.KindDefinition, listed.Key)
	carried("a term line that names a listed term", []model.AskApprovalDocument{spec(glossary)},
		"term-second-definition", specform.KindTermLine, listed.Key)
	carried("a term line that names a term of the request's spec", []model.AskApprovalDocument{
		spec(own), {ArtifactID: verification.ID, Name: "verification.md", Version: 1},
	}, "term-second-definition", specform.KindTermLine, own.Key)
	terms := approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	apitest.StoreUnreadableVersion(t, tree.Database, terms.ID, 1)
	carried("a definition while the root's terms.md cannot be read", []model.AskApprovalDocument{spec(own)},
		"unreadable", specform.KindDocument, tree.Root)
}

func TestARequestRefusesALineOutsideTermsThatItsOtherDocumentDefines(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	leaseUnder := func(heading, definition string) string {
		return "## " + heading + "\n\n- " + apitest.TermLine("lease", definition) + "\n"
	}
	for _, c := range []struct {
		name               string
		spec, verification string
		refused            string
		definition, keeper string
	}{
		{"the spec defines lease, and the Verification document names it under Notes", "Terms", "Notes", "verification.md", apitest.OtherLease, "spec.md"},
		{"the spec names lease under Notes, and the Verification document defines it", "Notes", "Terms", "spec.md", apitest.LeaseDefinition, "verification.md"},
		{"both name lease under another heading", "Glossary", "Notes", "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Names lease in two documents: "+c.name, "# Spec\n\n"+leaseUnder(c.spec, apitest.LeaseDefinition))
			verification := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md", "# Verification\n\n"+leaseUnder(c.verification, apitest.OtherLease))
			both := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})
			if c.refused == "" {
				testserver.RequireFormRequestOpened(t, both)
				return
			}
			ids := map[string]string{"spec.md": issue.PrimaryArtifactID, "verification.md": verification.ID}
			finding := termLineFinding(c.refused, ids[c.refused], 1, "lease", c.definition, c.keeper+" version 1 of "+issue.Key)
			requireFormRefusal(t, "request of both", both, specform.ActRequest, finding)
			testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil))
		})
	}
}

func TestALineOutsideTermsOfANameThatNothingDefinesIsApprovedAndRefusedAtItsNextRequest(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	const (
		cold = "A cold wind."
		warm = "A warm wind."
	)
	a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Names gale under Glossary",
		"# Spec\n\n:::requirement{#store-comment}\nDispatch stores each comment.\n:::\n\n## Glossary\n\n- "+apitest.TermLine("gale", cold)+"\n")
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, a.PrimaryArtifactID, nil))
	apitest.ApproveFormDocument(t, tree.Handler, a.PrimaryArtifactID)
	if _, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, "gale"); count != 0 {
		t.Fatalf("the list holds gale %d times after the approval of A, want 0: a line outside Terms adds no term", count)
	}
	b := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines gale", apitest.SpecWithTerms(apitest.TermLine("gale", warm)))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, b.PrimaryArtifactID, nil))
	apitest.ApproveFormDocument(t, tree.Handler, b.PrimaryArtifactID)
	want := core.SpecFormTermForTest{Term: "gale", Definition: warm, Document: "spec.md", Version: 1, Issue: b.Key}
	if got, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, "gale"); count != 1 || got != want {
		t.Fatalf("the list holds gale %d times, as %#v; want once, as %#v", count, got, want)
	}
	where := "spec.md version 1 of " + b.Key
	if read := testserver.SpecFormReadOf(t, tree.Handler, a.PrimaryArtifactID); !reflect.DeepEqual(read.Findings, []core.SpecFormFindingForTest{termLineFinding("spec.md", a.PrimaryArtifactID, 1, "gale", cold, where)}) {
		t.Fatalf("the read of A = findings %#v, want the line of gale, which %s defines", read.Findings, where)
	}
	apitest.ReviseDocument(t, tree.Handler, a.PrimaryArtifactID, "Dispatch stores each comment.", "Dispatch keeps each comment.", 2)
	testserver.AwaitSettled(t, tree.Database, a.PrimaryArtifactID)
	finding := termLineFinding("spec.md", a.PrimaryArtifactID, 2, "gale", cold, where)
	requireFormRefusal(t, "the next request of A", apitest.RequestFormApproval(t, tree.Handler, a.PrimaryArtifactID, nil), specform.ActRequest, finding)
}

// If this test fails because it is brittle, delete it.
func TestTwoApprovalsAtOneTimeLeaveOneDefinitionOfANewTerm(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	open := func(term, definition string) apitest.FormIssue {
		issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines "+term+": "+definition, apitest.SpecWithTerms(apitest.TermLine(term, definition)))
		testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil))
		return issue
	}
	first, second := open("ledger", "The record of the work that one session did."), open("ledger", "The list of the costs that one project paid.")
	apitest.ApproveFormDocument(t, tree.Handler, first.PrimaryArtifactID)
	if response := apitest.ReviewFormDocument(t, tree.Handler, second.PrimaryArtifactID, "approved", ""); response.Code != http.StatusConflict {
		t.Fatalf("control, the second approval after the first: status=%d body=%s, want 409 SPEC_FORM", response.Code, response.Body.String())
	}
	const pairs = 8
	both := 0
	for pair := range pairs {
		term := fmt.Sprintf("tally%d", pair)
		a, b := open(term, "The record of the work that one session did."), open(term, "The list of the costs that one project paid.")
		var wg sync.WaitGroup
		responses := make([]*httptest.ResponseRecorder, 2)
		for index, issue := range []apitest.FormIssue{a, b} {
			wg.Go(func() {
				responses[index] = apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", "")
			})
		}
		wg.Wait()
		if responses[0].Code == http.StatusCreated && responses[1].Code == http.StatusCreated {
			both++
			_, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, term)
			t.Errorf("pair %d: both approvals passed (201, 201), and the list of terms holds %s %d times", pair, term, count)
		}
	}
	if both > 0 {
		t.Fatalf("%d of %d pairs approved two definitions of one term at one time", both, pairs)
	}
}

func TestAMoveUnderTheRootLeavesOneDefinitionOfATerm(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	outside := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines session outside the root", apitest.SpecWithTerms(apitest.TermLine("session", otherSession)))
	apitest.ApproveFormDocument(t, tree.Handler, outside.PrimaryArtifactID)
	inside := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Reads the list", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	want := core.SpecFormTermForTest{Term: "session", Definition: apitest.SessionDefinition, Document: "terms.md", Version: 1, Issue: tree.Root}
	if got, count := testserver.ListedOf(t, tree.Handler, inside.PrimaryArtifactID, "session"); count != 1 || got != want {
		t.Fatalf("control, before the move: the list holds session %d times, as %#v; want once, as %#v", count, got, want)
	}
	apitest.ReparentFormIssue(t, tree.Handler, outside.Key, tree.Root)
	if got, count := testserver.ListedOf(t, tree.Handler, inside.PrimaryArtifactID, "session"); count != 1 || got != want {
		t.Fatalf("after the move of %s under %s, the list holds session %d times, as %#v; want once, as %#v", outside.Key, tree.Root, count, got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTwoApprovalsAtOneTimeOnTheInboxAndAVersionLeaveOneDefinition(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	const pairs = 8
	both := 0
	for pair := range pairs {
		term := fmt.Sprintf("tally%d", pair)
		a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines "+term, apitest.SpecWithTerms(apitest.TermLine(term, "The record of the work that one session did.")))
		ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, a.PrimaryArtifactID, nil)).Ask.ID
		b := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines "+term+" again", apitest.SpecWithTerms(apitest.TermLine(term, "The list of the costs that one project paid.")))
		testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, b.PrimaryArtifactID, nil))
		answer := map[string]any{"selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": testserver.ReadBlockAsk(t, tree.Handler, ask).EditedAt}
		var wg sync.WaitGroup
		var inbox, version *httptest.ResponseRecorder
		wg.Go(func() {
			inbox = apitest.DispatchRequest(t, tree.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", answer, "alice")
		})
		wg.Go(func() { version = apitest.ReviewFormVersion(t, tree.Handler, b.PrimaryArtifactID, 1, "approved") })
		wg.Wait()
		if inbox.Code == http.StatusOK && version.Code == http.StatusCreated {
			both++
			_, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, term)
			t.Errorf("pair %d: both approvals passed (200, 201), and the list of terms holds %s %d times", pair, term, count)
			continue
		}
		if inbox.Code != http.StatusOK && version.Code != http.StatusCreated {
			t.Fatalf("pair %d: both approvals were refused: Inbox status=%d body=%s, version status=%d body=%s, want one passed",
				pair, inbox.Code, inbox.Body.String(), version.Code, version.Body.String())
		}
		for _, refused := range []*httptest.ResponseRecorder{inbox, version} {
			if refused.Code != http.StatusOK && refused.Code != http.StatusCreated && (refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"SPEC_FORM"`)) {
				t.Fatalf("pair %d: the refused approval answered status=%d body=%s, want 409 SPEC_FORM", pair, refused.Code, refused.Body.String())
			}
		}
		if _, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, term); count != 1 {
			t.Fatalf("pair %d: the list holds %s %d times, want 1", pair, term, count)
		}
	}
	if both > 0 {
		t.Fatalf("%d of %d pairs approved two definitions of one term at one time", both, pairs)
	}
}

func TestTheRootsTermsMdComesFirstInTheList(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	moved := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines session first", apitest.SpecWithTerms(apitest.TermLine("session", otherSession)))
	apitest.ApproveFormDocument(t, tree.Handler, moved.PrimaryArtifactID)
	terms := approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	apitest.ReparentFormIssue(t, tree.Handler, moved.Key, tree.Root)
	listed := core.SpecFormTermForTest{Term: "session", Definition: apitest.SessionDefinition, Document: "terms.md", Version: 1, Issue: "ACME-1"}
	testserver.RequireTerms(t, tree.Handler, terms.ID, listed)
	testserver.RequireTerms(t, tree.Handler, moved.PrimaryArtifactID, listed)
	want := []core.SpecFormFindingForTest{definitionFinding("spec.md", moved.PrimaryArtifactID, 1, "session", otherSession, "term-second-definition",
		alreadyDefines("terms.md version 1 of ACME-1"))}
	if read := testserver.SpecFormReadOf(t, tree.Handler, moved.PrimaryArtifactID); !reflect.DeepEqual(read.Findings, want) {
		t.Fatalf("the read of the moved spec = findings %#v, want %#v", read.Findings, want)
	}
}

func TestTheListHoldsTheDefinitionThatJoinedFirst(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	first := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, first.PrimaryArtifactID)
	later := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease later",
		apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease))+"\n:::requirement{#store-comment}\nDispatch stores each comment.\n:::\n")
	apitest.ApproveFormDocument(t, tree.Handler, later.PrimaryArtifactID)
	apitest.ReparentFormIssue(t, tree.Handler, later.Key, tree.Root)
	testserver.RequireTerms(t, tree.Handler, first.PrimaryArtifactID, core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: first.Key})
	finding := definitionFinding("spec.md", later.PrimaryArtifactID, 1, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+first.Key))
	if read := testserver.SpecFormReadOf(t, tree.Handler, later.PrimaryArtifactID); !reflect.DeepEqual(read.Findings, []core.SpecFormFindingForTest{finding}) {
		t.Fatalf("the read of the later spec = findings %#v, want %#v", read.Findings, []core.SpecFormFindingForTest{finding})
	}
	apitest.ReviseDocument(t, tree.Handler, later.PrimaryArtifactID, "Dispatch stores each comment.", "Dispatch keeps each comment.", 2)
	testserver.AwaitSettled(t, tree.Database, later.PrimaryArtifactID)
	finding = definitionFinding("spec.md", later.PrimaryArtifactID, 2, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+first.Key))
	requireFormRefusal(t, "request of the later spec", apitest.RequestFormApproval(t, tree.Handler, later.PrimaryArtifactID, nil), specform.ActRequest, finding)
	const changedLease = "The time for which one session may hold one work unit."
	apitest.ReviseDocument(t, tree.Handler, first.PrimaryArtifactID, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", changedLease), 2)
	testserver.AwaitSettled(t, tree.Database, first.PrimaryArtifactID)
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, first.PrimaryArtifactID, nil)).Ask.ID
	if response := answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
		t.Fatalf("approve the first spec's version 2: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	testserver.RequireTerms(t, tree.Handler, first.PrimaryArtifactID, core.SpecFormTermForTest{Term: "lease", Definition: changedLease, Document: "spec.md", Version: 2, Issue: first.Key})
}

func TestARequestThatDropsTheListedDefinitionIsJudgedAgainstTheNextOne(t *testing.T) {
	t.Parallel()
	const (
		sirocco    = "The wind of one desert."
		thirdLease = "The hold that one session keeps on one work unit."
	)
	for _, c := range []string{"B is under the root at the request", "B moves in while the request waits", "control: no B"} {
		t.Run(c, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A defines lease first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, a.PrimaryArtifactID)
			b := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "B defines lease outside the root", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, tree.Handler, b.PrimaryArtifactID)
			if c == "B is under the root at the request" {
				apitest.ReparentFormIssue(t, tree.Handler, b.Key, tree.Root)
			}
			apitest.ReviseDocument(t, tree.Handler, a.PrimaryArtifactID, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("sirocco", sirocco), 2)
			testserver.AwaitSettled(t, tree.Database, a.PrimaryArtifactID)
			verification := testserver.UploadFormDocument(t, tree.Handler, a.Key, "verification.md", "# Verification\n\n## Terms\n\n"+apitest.TermList([]string{apitest.TermLine("lease", thirdLease)}))
			finding := definitionFinding("verification.md", verification.ID, 1, "lease", thirdLease, "term-second-definition",
				alreadyDefines("spec.md version 1 of "+b.Key))
			request := apitest.RequestFormApproval(t, tree.Handler, a.PrimaryArtifactID, map[string]any{"include_verification": true})
			if c == "B is under the root at the request" {
				requireFormRefusal(t, "request of A's spec and Verification document", request, specform.ActRequest, finding)
				return
			}
			ask := testserver.RequireFormRequestOpened(t, request).Ask.ID
			if c == "B moves in while the request waits" {
				apitest.ReparentFormIssue(t, tree.Handler, b.Key, tree.Root)
				requireFormRefusal(t, "approval of A's spec and Verification document", answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, ""), specform.ActApproval, finding)
				return
			}
			if response := answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
				t.Fatalf("control: approve A's spec and Verification document: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			want := core.SpecFormTermForTest{Term: "lease", Definition: thirdLease, Document: "verification.md", Version: 1, Issue: a.Key}
			if got, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, "lease"); count != 1 || got != want {
				t.Fatalf("control: the list holds lease %d times, as %#v; want once, as %#v", count, got, want)
			}
		})
	}
}

func TestWhenTermsMdDropsATermTheDefinitionThatJoinedNextGoverns(t *testing.T) {
	t.Parallel()
	const thirdSession = "The time that one agent spends on one task."
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	terms := approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	b1 := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "B1 defines session outside the root, created first", apitest.SpecWithTerms(apitest.TermLine("session", otherSession)))
	apitest.ApproveFormDocument(t, tree.Handler, b1.PrimaryArtifactID)
	b2 := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "B2 defines session under the root", apitest.SpecWithTerms(apitest.TermLine("session", thirdSession)))
	apitest.ApproveFormDocument(t, olderBuild(t, tree), b2.PrimaryArtifactID)
	apitest.ReparentFormIssue(t, tree.Handler, b1.Key, tree.Root)
	if got, count := testserver.ListedOf(t, tree.Handler, terms.ID, "session"); count != 1 || got.Document != "terms.md" {
		t.Fatalf("control: the list holds session %d times, as %#v; want once, from terms.md", count, got)
	}
	testserver.UploadFormDocument(t, tree.Handler, tree.Root, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind."))+"\n# Notes\n\n- "+apitest.TermLine("session", apitest.SessionDefinition)+"\n")
	testserver.AwaitSettled(t, tree.Database, terms.ID)
	finding := termLineFinding("terms.md", terms.ID, 2, "session", apitest.SessionDefinition, "spec.md version 1 of "+b2.Key)
	requireFormRefusal(t, "request of terms.md, which drops session", apitest.RequestFormApproval(t, tree.Handler, terms.ID, nil), specform.ActRequest, finding)
}

func TestEachDefinitionJoinsTheListAtItsOwnApproval(t *testing.T) {
	t.Parallel()
	const (
		sirocco    = "The wind of one desert."
		thirdLease = "The hold that one session keeps on one work unit."
	)
	type outcome struct {
		keeper  apitest.FormIssue
		want    core.SpecFormTermForTest
		other   apitest.FormIssue
		version int
	}
	for _, c := range []struct {
		name string
		run  func(t *testing.T, tree testserver.SpecFormTree, older http.Handler) outcome
	}{
		{"A adds lease in its second version, after B defined it", func(t *testing.T, tree testserver.SpecFormTree, older http.Handler) outcome {
			a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A, approved first with no lease", apitest.SpecWithTerms(apitest.TermLine("sirocco", sirocco)))
			apitest.ApproveFormDocument(t, older, a.PrimaryArtifactID)
			b := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "B, approved second with lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, older, b.PrimaryArtifactID)
			testserver.ApproveRevisionThrough(t, tree, older, a, apitest.TermLine("sirocco", sirocco), apitest.TermLine("lease", apitest.OtherLease), 2)
			return outcome{b, core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: b.Key}, a, 2}
		}},
		{"A adds lease in its second version, after B defined it, and that approval's time is before A's first", func(t *testing.T, tree testserver.SpecFormTree, older http.Handler) outcome {
			a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A, approved first with no lease, its times reversed", apitest.SpecWithTerms(apitest.TermLine("sirocco", sirocco)))
			apitest.ApproveFormDocument(t, older, a.PrimaryArtifactID)
			b := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "B, approved second with lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, older, b.PrimaryArtifactID)
			testserver.ApproveRevisionThrough(t, tree, older, a, apitest.TermLine("sirocco", sirocco), apitest.TermLine("lease", apitest.OtherLease), 2)
			if tag, err := tree.Database.Pool.Exec(context.Background(), `
				update artifact_reviews set created_at = (select min(created_at) from artifact_reviews) - interval '1 hour'
				where artifact_id = $1 and version = 2 and state = 'approved'
			`, a.PrimaryArtifactID); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("give A's second approval the earliest time: rows=%d err=%v", tag.RowsAffected(), err)
			}
			return outcome{b, core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: b.Key}, a, 2}
		}},
		{"A removes lease in its second version and adds it again in its third, after B defined it", func(t *testing.T, tree testserver.SpecFormTree, older http.Handler) outcome {
			a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A, approved first with lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, older, a.PrimaryArtifactID)
			testserver.ApproveRevisionThrough(t, tree, older, a, apitest.TermLine("lease", apitest.OtherLease), apitest.TermLine("sirocco", sirocco), 2)
			b := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "B, approved with lease while A holds none", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, older, b.PrimaryArtifactID)
			testserver.ApproveRevisionThrough(t, tree, older, a, apitest.TermLine("sirocco", sirocco), apitest.TermLine("lease", apitest.OtherLease), 3)
			return outcome{b, core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: b.Key}, a, 3}
		}},
		{"control: A and B define lease in their first versions, and A changes its definition", func(t *testing.T, tree testserver.SpecFormTree, older http.Handler) outcome {
			a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A, approved first with lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, older, a.PrimaryArtifactID)
			b := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "B, approved second with lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, older, b.PrimaryArtifactID)
			testserver.ApproveRevisionThrough(t, tree, older, a, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", thirdLease), 2)
			return outcome{a, core.SpecFormTermForTest{Term: "lease", Definition: thirdLease, Document: "spec.md", Version: 2, Issue: a.Key}, b, 1}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			got := c.run(t, tree, olderBuild(t, tree))
			if listed, count := testserver.ListedOf(t, tree.Handler, got.other.PrimaryArtifactID, "lease"); count != 1 || listed != got.want {
				t.Fatalf("the list holds lease %d times, as %#v; want once, as %#v (the definition that joined first)", count, listed, got.want)
			}
			if read := testserver.SpecFormReadOf(t, tree.Handler, got.keeper.PrimaryArtifactID); len(read.Findings) != 0 {
				t.Errorf("the read of %s, which the list keeps lease from = findings %#v, want none", got.keeper.Key, read.Findings)
			}
			want := []core.SpecFormFindingForTest{definitionFinding("spec.md", got.other.PrimaryArtifactID, got.version, "lease", apitest.OtherLease, "term-second-definition",
				alreadyDefines(core.ListedWhereForTest(got.want.Document, got.want.Version, got.keeper.Key)))}
			if read := testserver.SpecFormReadOf(t, tree.Handler, got.other.PrimaryArtifactID); !reflect.DeepEqual(read.Findings, want) {
				t.Errorf("the read of %s = findings %#v, want %#v", got.other.Key, read.Findings, want)
			}
		})
	}
}

func TestTwoDocumentsThatJoinAtOneMoveKeepTheOrderOfTheirApprovals(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease twice", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	verification := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md",
		"# Verification\n\n## Terms\n\n"+apitest.TermList([]string{apitest.TermLine("lease", apitest.OtherLease)}))
	ask := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})).Ask.ID
	if response := answerFormApproval(t, tree.Handler, ask, docs.ApprovalOptionApprove, ""); response.Code != http.StatusOK {
		t.Fatalf("approve the spec and its Verification document: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	apitest.ReparentFormIssue(t, tree.Handler, issue.Key, tree.Root)
	testserver.RequireTerms(t, tree.Handler, issue.PrimaryArtifactID, core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: issue.Key})
	want := []core.SpecFormFindingForTest{definitionFinding("verification.md", verification.ID, 1, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+issue.Key))}
	if read := testserver.SpecFormReadOf(t, tree.Handler, verification.ID); !reflect.DeepEqual(read.Findings, want) {
		t.Fatalf("the read of the Verification document = findings %#v, want %#v", read.Findings, want)
	}
}

const driftDefinition = "The slow change of the clock of one machine."

var termsLineFault = testserver.FormFault{
	Name: "a line under Terms that is no term line", Node: `"drift: ` + driftDefinition + `"`, Kind: specform.KindLine,
	Clean: apitest.TermLine("drift", driftDefinition), Broken: "**drift:** " + driftDefinition, Excerpt: "drift: " + driftDefinition,
	Rule: "term-line", Detail: `it is no term line, and a term line has the form "- **<term>**: <definition>". ` +
		`Move a line that defines no term, such as an example or a note, out from under the heading Terms. ` +
		`Put a decision block above the heading Terms, and after the answer, write the chosen definition under the heading`,
}

func TestEveryApprovalRouteRefusesALineUnderTermsThatIsNoTermLine(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	requireEveryApprovalRouteRefuses(t, tree, termsLineFault)
	terms := testserver.UploadFormDocument(t, tree.Handler, tree.Root, "terms.md", apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition), termsLineFault.Broken))
	finding := core.SpecFormFindingForTest{
		Document: "terms.md", ArtifactID: terms.ID, Version: 1,
		Finding: specform.Finding{
			Node: termsLineFault.Node, Kind: termsLineFault.Kind, Where: "terms.md version 1",
			Rule: specform.Rule(termsLineFault.Rule), Detail: termsLineFault.Detail, Excerpt: termsLineFault.Excerpt,
		},
	}
	requireFormRefusal(t, "request of terms.md", apitest.RequestFormApproval(t, tree.Handler, terms.ID, nil), specform.ActRequest, finding)
}

func TestAMoveUnderTheRootChangesNoDefinitionOfTheList(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	earlier := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease outside the root, first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
	apitest.ApproveFormDocument(t, tree.Handler, earlier.PrimaryArtifactID)
	listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease under the root", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
	want := core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: listed.Key}
	if got, count := testserver.ListedOf(t, tree.Handler, listed.PrimaryArtifactID, "lease"); count != 1 || got != want {
		t.Fatalf("control, before the move: the list holds lease %d times, as %#v; want once, as %#v", count, got, want)
	}
	apitest.ReparentFormIssue(t, tree.Handler, earlier.Key, tree.Root)
	if got, count := testserver.ListedOf(t, tree.Handler, listed.PrimaryArtifactID, "lease"); count != 1 || got != want {
		t.Fatalf("after the move of %s under %s, the list holds lease %d times, as %#v; want the definition it held, %#v", earlier.Key, tree.Root, count, got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheSecondMoveUnderTheRootChangesNoDefinitionOfTheList(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	first := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease, approved first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
	apitest.ApproveFormDocument(t, tree.Handler, first.PrimaryArtifactID)
	later := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease, approved later", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, later.PrimaryArtifactID)
	apitest.ReparentFormIssue(t, tree.Handler, later.Key, tree.Root)
	want := core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: later.Key}
	if got, count := testserver.ListedOf(t, tree.Handler, later.PrimaryArtifactID, "lease"); count != 1 || got != want {
		t.Fatalf("control, after the first move: the list holds lease %d times, as %#v; want once, as %#v", count, got, want)
	}
	apitest.ReparentFormIssue(t, tree.Handler, first.Key, tree.Root)
	if got, count := testserver.ListedOf(t, tree.Handler, later.PrimaryArtifactID, "lease"); count != 1 || got != want {
		t.Fatalf("after the move of %s under %s, the list holds lease %d times, as %#v; want the definition it held, %#v", first.Key, tree.Root, count, got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnApprovalAndAMoveAtOneTimeLeaveTheApprovedDefinition(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	const rounds = 8
	displaced := 0
	for round := range rounds {
		term := fmt.Sprintf("orbit%d", round)
		outside := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines "+term+" outside the root", apitest.SpecWithTerms(apitest.TermLine(term, "The path of one moon around one planet.")))
		apitest.ApproveFormDocument(t, tree.Handler, outside.PrimaryArtifactID)
		inside := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines "+term+" under the root", apitest.SpecWithTerms(apitest.TermLine(term, "The route that one agent takes through its work.")))
		testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, inside.PrimaryArtifactID, nil))
		var wg sync.WaitGroup
		var approved, moved *httptest.ResponseRecorder
		wg.Go(func() {
			approved = apitest.ReviewFormDocument(t, tree.Handler, inside.PrimaryArtifactID, "approved", "")
		})
		wg.Go(func() {
			moved = apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+outside.Key, map[string]any{"parent": tree.Root}, "alice")
		})
		wg.Wait()
		if moved.Code != http.StatusOK {
			t.Fatalf("round %d: move %s under %s: status=%d body=%s, want 200", round, outside.Key, tree.Root, moved.Code, moved.Body.String())
		}
		listed, count := testserver.ListedOf(t, tree.Handler, inside.PrimaryArtifactID, term)
		if count != 1 {
			t.Fatalf("round %d: the list holds %s %d times, want 1", round, term, count)
		}
		switch {
		case approved.Code == http.StatusCreated && listed.Issue != inside.Key:
			displaced++
			t.Errorf("round %d: the approval of %s passed (201), and the list holds %s from %s, which moved in at the same time", round, inside.Key, term, listed.Issue)
		case approved.Code == http.StatusConflict && strings.Contains(approved.Body.String(), `"code":"SPEC_FORM"`) && listed.Issue != outside.Key:
			t.Errorf("round %d: the approval of %s was refused, and the list holds %s from %s, want %s", round, inside.Key, term, listed.Issue, outside.Key)
		case approved.Code != http.StatusCreated && approved.Code != http.StatusConflict:
			t.Fatalf("round %d: approve %s: status=%d body=%s, want 201 or 409 SPEC_FORM", round, inside.Key, approved.Code, approved.Body.String())
		}
	}
	if displaced > 0 {
		t.Fatalf("%d of %d rounds took an approved definition away with a move", displaced, rounds)
	}
}

func TestAMoveInsideTheRootChangesNoDefinitionOfTheList(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	first := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The first level", "# Level\n\nThe first level.\n")
	second := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The second level", "# Level\n\nThe second level.\n")
	keeper := apitest.CreateFormIssue(t, tree.Handler, first.Key, "Defines lease under the first level", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, keeper.PrimaryArtifactID)
	arrived := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease outside the root", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
	apitest.ApproveFormDocument(t, tree.Handler, arrived.PrimaryArtifactID)
	apitest.ReparentFormIssue(t, tree.Handler, arrived.Key, tree.Root)
	want := core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: keeper.Key}
	if got, count := testserver.ListedOf(t, tree.Handler, keeper.PrimaryArtifactID, "lease"); count != 1 || got != want {
		t.Fatalf("control, before the move inside the root: the list holds lease %d times, as %#v; want once, as %#v", count, got, want)
	}
	apitest.ReparentFormIssue(t, tree.Handler, keeper.Key, second.Key)
	if got, count := testserver.ListedOf(t, tree.Handler, keeper.PrimaryArtifactID, "lease"); count != 1 || got != want {
		t.Fatalf("after the move of %s from %s to %s, the list holds lease %d times, as %#v; want %#v", keeper.Key, first.Key, second.Key, count, got, want)
	}
}

func TestWhenTheKeeperMovesOutTheListHoldsTheDefinitionThatJoinedNext(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	keeper := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease under the root", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, keeper.PrimaryArtifactID)
	const thirdLease = "The hold that one session keeps on one work unit."
	var arrivals []apitest.FormIssue
	for _, definition := range []string{apitest.OtherLease, thirdLease} {
		arrived := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease outside the root: "+definition, apitest.SpecWithTerms(apitest.TermLine("lease", definition)))
		apitest.ApproveFormDocument(t, tree.Handler, arrived.PrimaryArtifactID)
		arrivals = append(arrivals, arrived)
	}
	apitest.ReparentFormIssue(t, tree.Handler, arrivals[1].Key, tree.Root)
	apitest.ReparentFormIssue(t, tree.Handler, arrivals[0].Key, tree.Root)
	if got, count := testserver.ListedOf(t, tree.Handler, keeper.PrimaryArtifactID, "lease"); count != 1 || got.Issue != keeper.Key {
		t.Fatalf("control, before the keeper moves out: the list holds lease %d times, as %#v; want once, from %s", count, got, keeper.Key)
	}
	apitest.ReparentFormIssue(t, tree.Handler, keeper.Key, tree.Outside)
	want := core.SpecFormTermForTest{Term: "lease", Definition: thirdLease, Document: "spec.md", Version: 1, Issue: arrivals[1].Key}
	if got, count := testserver.ListedOf(t, tree.Handler, arrivals[0].PrimaryArtifactID, "lease"); count != 1 || got != want {
		t.Fatalf("after the keeper moved out, the list holds lease %d times, as %#v; want the definition that joined next, %#v", count, got, want)
	}
	if read := testserver.SpecFormReadOf(t, tree.Handler, arrivals[1].PrimaryArtifactID); len(read.Findings) != 0 {
		t.Fatalf("the read of %s, which the list now keeps lease from = findings %#v, want none", arrivals[1].Key, read.Findings)
	}
	finding := definitionFinding("spec.md", arrivals[0].PrimaryArtifactID, 1, "lease", apitest.OtherLease, "term-second-definition",
		alreadyDefines("spec.md version 1 of "+arrivals[1].Key))
	if read := testserver.SpecFormReadOf(t, tree.Handler, arrivals[0].PrimaryArtifactID); !reflect.DeepEqual(read.Findings, []core.SpecFormFindingForTest{finding}) {
		t.Fatalf("the read of %s = findings %#v, want %#v", arrivals[0].Key, read.Findings, []core.SpecFormFindingForTest{finding})
	}
}

func olderBuild(t *testing.T, tree testserver.SpecFormTree) http.Handler {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: tree.Database, DocumentClock: clocktest.New(time.Now())})
	return handler
}

func TestAMoveByABuildThatNamesNoRootChangesNoDefinitionOfTheList(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	older := olderBuild(t, tree)
	for _, c := range []struct {
		term  string
		mover http.Handler
		who   string
	}{
		{"lease", tree.Handler, "control, the server that names the root"},
		{"sigil", older, "a server that names no root, as the release before this one"},
	} {
		earlier := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines "+c.term+" outside the root, first", apitest.SpecWithTerms(apitest.TermLine(c.term, apitest.OtherLease)))
		apitest.ApproveFormDocument(t, tree.Handler, earlier.PrimaryArtifactID)
		listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines "+c.term+" under the root", apitest.SpecWithTerms(apitest.TermLine(c.term, apitest.LeaseDefinition)))
		apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
		apitest.ReparentFormIssue(t, c.mover, earlier.Key, tree.Root)
		want := core.SpecFormTermForTest{Term: c.term, Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: listed.Key}
		if got, count := testserver.ListedOf(t, tree.Handler, listed.PrimaryArtifactID, c.term); count != 1 || got != want {
			t.Errorf("%s: after it moved %s under %s, the list holds %s %d times, as %#v; want the definition it held, %#v",
				c.who, earlier.Key, tree.Root, c.term, count, got, want)
		}
		finding := definitionFinding("spec.md", earlier.PrimaryArtifactID, 1, c.term, apitest.OtherLease, "term-second-definition", alreadyDefines("spec.md version 1 of "+listed.Key))
		if read := testserver.SpecFormReadOf(t, tree.Handler, earlier.PrimaryArtifactID); !reflect.DeepEqual(read.Findings, []core.SpecFormFindingForTest{finding}) {
			t.Errorf("%s: the read of %s = findings %#v, want %#v", c.who, earlier.Key, read.Findings, []core.SpecFormFindingForTest{finding})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheListIsTheSameWhicheverBuildMadeTheMoves(t *testing.T) {
	t.Parallel()
	type moves func(t *testing.T, tree testserver.SpecFormTree, move func(issue, parent string)) (keeper string, read string)
	cases := []struct {
		name  string
		moves moves
	}{
		{"a document approved outside first moves in", func(t *testing.T, tree testserver.SpecFormTree, move func(string, string)) (string, string) {
			earlier := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease outside, first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, tree.Handler, earlier.PrimaryArtifactID)
			listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease under the root", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
			move(earlier.Key, tree.Root)
			return listed.Key, listed.PrimaryArtifactID
		}},
		{"the keeper moves inside the root after a later one moved in", func(t *testing.T, tree testserver.SpecFormTree, move func(string, string)) (string, string) {
			first := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The first level", "# Level\n\nThe first level.\n")
			second := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The second level", "# Level\n\nThe second level.\n")
			earlier := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease outside, first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, tree.Handler, earlier.PrimaryArtifactID)
			keeper := apitest.CreateFormIssue(t, tree.Handler, first.Key, "Defines lease under the first level", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, keeper.PrimaryArtifactID)
			move(earlier.Key, tree.Root)
			move(keeper.Key, second.Key)
			return keeper.Key, keeper.PrimaryArtifactID
		}},
		{"the keeper moves out and in again", func(t *testing.T, tree testserver.SpecFormTree, move func(string, string)) (string, string) {
			keeper := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease under the root, first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, keeper.PrimaryArtifactID)
			later := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Defines lease outside, later", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, tree.Handler, later.PrimaryArtifactID)
			move(later.Key, tree.Root)
			move(keeper.Key, tree.Outside)
			move(keeper.Key, tree.Root)
			return later.Key, later.PrimaryArtifactID
		}},
		{"a parent outside the root moves in with its child", func(t *testing.T, tree testserver.SpecFormTree, move func(string, string)) (string, string) {
			parent := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "A parent outside the root", "# Parent\n\nSome other work.\n")
			child := apitest.CreateFormIssue(t, tree.Handler, parent.Key, "Defines lease under that parent, first", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, tree.Handler, child.PrimaryArtifactID)
			listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease under the root", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
			move(parent.Key, tree.Root)
			return listed.Key, listed.PrimaryArtifactID
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			lists := map[string][]core.SpecFormTermForTest{}
			for _, build := range []string{"the server that names the root", "a server that names no root"} {
				tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
				mover := tree.Handler
				if build == "a server that names no root" {
					mover = olderBuild(t, tree)
				}
				keeper, read := c.moves(t, tree, func(issue, parent string) { apitest.ReparentFormIssue(t, mover, issue, parent) })
				if got, count := testserver.ListedOf(t, tree.Handler, read, "lease"); count != 1 || got.Issue != keeper {
					t.Errorf("%s, moves by %s: the list holds lease %d times, as %#v; want once, from %s", c.name, build, count, got, keeper)
				}
				lists[build] = testserver.SpecFormReadOf(t, tree.Handler, read).Terms
			}
			if !reflect.DeepEqual(lists["the server that names the root"], lists["a server that names no root"]) {
				t.Errorf("%s: the list is %#v after moves by the server that names the root, and %#v after moves by a server that names none",
					c.name, lists["the server that names the root"], lists["a server that names no root"])
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheReadOfADocumentNamesItsOwnUnreadableApprovedVersion(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	x := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "X", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, x.PrimaryArtifactID)
	y := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Y", apitest.SpecWithTerms(apitest.TermLine("gale", "A strong wind of one coast.")))
	apitest.ReviseDocument(t, tree.Handler, x.PrimaryArtifactID, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", apitest.OtherLease), 2)
	testserver.AwaitSettled(t, tree.Database, x.PrimaryArtifactID, y.PrimaryArtifactID)
	if read := testserver.SpecFormReadOf(t, tree.Handler, y.PrimaryArtifactID); !slices.ContainsFunc(read.Terms, func(term core.SpecFormTermForTest) bool { return term.Term == "lease" }) {
		t.Fatalf("setup: the list of the read of Y = %#v, want lease of %s", read.Terms, x.Key)
	}
	apitest.StoreUnreadableVersion(t, tree.Database, x.PrimaryArtifactID, 1)
	line := specform.UnreadLine("spec.md", 1, x.Key)
	names := func(read apiMoveDocuments.SpecFormReadForTest) bool {
		return slices.ContainsFunc(read.Unread, func(unread core.SpecFormUnreadForTest) bool { return unread.Line == line })
	}

	if read := testserver.SpecFormReadOf(t, tree.Handler, y.PrimaryArtifactID); !names(read) {
		t.Fatalf("control: the read of Y has unread %#v, want the line %q", read.Unread, line)
	}
	read := testserver.SpecFormReadOf(t, tree.Handler, x.PrimaryArtifactID)
	lacks := !slices.ContainsFunc(read.Terms, func(term core.SpecFormTermForTest) bool { return term.Term == "lease" })
	if read.Version != 2 || !lacks {
		t.Fatalf("setup: the read of X is version %d with the list %#v, want version 2 and a list that lacks lease", read.Version, read.Terms)
	}
	if !names(read) {
		t.Errorf("the read of X's version 2 answers a list of %d terms that lacks lease, and unread %#v; want the line %q, so that the list says it can lack terms",
			len(read.Terms), read.Unread, line)
	}
}
