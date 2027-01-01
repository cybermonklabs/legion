//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var termContainers = append(formContainers[:len(formContainers):len(formContainers)], struct {
	name  string
	place func(block string) string
	node  bool
}{"a decision block", func(block string) string {
	return ":::ask{#which urgency=\"med\" multiple=\"false\"}\nWhich definition does the document keep?\n\n" + block + "\n:::"
}, true})

func clonedSpecFormTree(t *testing.T, key string, options testserver.TestServerOptions, extend func(t *testing.T, tree testserver.SpecFormTree)) testserver.SpecFormTree {
	t.Helper()
	const root, outside = "ACME-1", "ACME-2"
	if options.SpecRoots != root {
		t.Fatalf("a cloned spec form tree's server names the roots %q, want %s, the template's", options.SpecRoots, root)
	}
	options.Store = storetest.OpenFilled(t, storetest.Filled{Key: key, Fill: func(_ context.Context, database *store.Store) error {
		handler, deps, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{SpecRoots: root, Store: database})
		defer stop()
		tree := testserver.SeedSpecFormTree(t, handler, database, deps)
		if tree.Outside != outside {
			t.Fatalf("the top issue outside the root is %s, want %s", tree.Outside, outside)
		}
		if extend != nil {
			extend(t, tree)
		}
		return nil
	}})
	handler, database, deps := testserver.NewTestServer(t, options)
	return testserver.SpecFormTree{Handler: handler, Database: database, Deps: deps, Root: root, Outside: outside}
}

const leaseListedKey = "ACME-3"

func leaseListedTree(t *testing.T) testserver.SpecFormTree {
	t.Helper()
	return clonedSpecFormTree(t, "api spec form tree under ACME-1 whose list holds lease (leaseListedTree)", testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())}, func(t *testing.T, tree testserver.SpecFormTree) {
		listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
		if listed.Key != leaseListedKey {
			t.Fatalf("the issue that defines lease is %s, want %s", listed.Key, leaseListedKey)
		}
		apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
	})
}

func TestASecondDefinitionIsRefusedInEachPlaceOfEachDocumentOfARequest(t *testing.T) {
	t.Parallel()
	tree := leaseListedTree(t)
	where := "spec.md version 1 of " + leaseListedKey
	second := "- " + apitest.TermLine("lease", apitest.OtherLease)
	termsVersion := 0
	for _, container := range termContainers {
		for _, part := range []struct {
			name       string
			underTerms bool
		}{{"under Terms", true}, {"under another heading", false}} {
			t.Run(container.name+", "+part.name, func(t *testing.T) {
				placed := container.place(second) + "\n"
				for _, document := range []string{"spec.md", "verification.md", "terms.md"} {
					spec := "# Spec\n\n:::requirement{#keep}\nDispatch keeps each comment.\n:::\n"
					verification := "# Verification\n\n:::check{#kept}\nThe test reads each comment.\n:::\n"
					terms := "# Terms\n\n- " + apitest.TermLine("session", apitest.SessionDefinition) + "\n"
					heading := "## Terms\n\n"
					if !part.underTerms {
						heading = "## Notes\n\n"
					}
					switch document {
					case "spec.md":
						spec += "\n" + heading + placed
					case "verification.md":
						verification += "\n" + heading + placed
					case "terms.md":
						heading = "\n"
						if !part.underTerms {
							heading = "\n# Notes\n\n"
						}
						terms += heading + placed
					}
					var response *httptest.ResponseRecorder
					var artifactID string
					version := 1
					if document == "terms.md" {
						artifact := testserver.UploadFormDocument(t, tree.Handler, tree.Root, "terms.md", terms)
						testserver.AwaitSettled(t, tree.Database, artifact.ID)
						termsVersion++
						artifactID, version = artifact.ID, termsVersion
						response = apitest.RequestFormApproval(t, tree.Handler, artifact.ID, nil)
					} else {
						issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Names lease in "+document, spec)
						checks := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md", verification)
						artifactID = map[string]string{"spec.md": issue.PrimaryArtifactID, "verification.md": checks.ID}[document]
						response = apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})
					}
					var leases []core.SpecFormFindingForTest
					if response.Code == http.StatusConflict {
						for _, finding := range apitest.DecodeBody[core.SpecFormErrorForTest](t, response).Findings {
							if specform.TermKey(finding.Node) == "lease" {
								leases = append(leases, finding)
							}
						}
					}
					if !container.node {
						judged := response.Code == http.StatusCreated || response.Code == http.StatusOK ||
							part.underTerms && response.Code == http.StatusConflict
						if !judged || len(leases) != 0 {
							t.Errorf("%s: the line in %s is no block, and the request answered %d %s, want no finding of lease", document, container.name, response.Code, response.Body.String())
						}
						continue
					}
					closed := strings.HasPrefix(placed, "## ") && document != "terms.md"
					want := termLineFinding(document, artifactID, version, "lease", apitest.OtherLease, where)
					if part.underTerms && !closed {
						want = definitionFinding(document, artifactID, version, "lease", apitest.OtherLease, "term-second-definition", alreadyDefines(where))
					}
					if response.Code != http.StatusConflict || len(leases) != 1 || leases[0] != want {
						t.Errorf("%s: status=%d, findings of lease %#v; want 409 and only %#v: %s", document, response.Code, leases, want, response.Body.String())
					}
				}
			})
		}
	}
}

func TestAHeadingThatAPersonReadsAsTermsIsTheListOfTermsOnTheRoute(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
	requireFormRows(t, tree, []formRow{
		{name: "a heading Terms in bold", spec: "## **Terms**\n\n- " + apitest.TermLine("lease", apitest.OtherLease) + "\n",
			want: []string{"definition lease term-second-definition"}},
		{name: "the control: a heading Terms: in bold", spec: "## **Terms:**\n\n- " + apitest.TermLine("lease", apitest.OtherLease) + "\n",
			want: []string{`heading "Terms:" terms-heading`, "term_line lease term-second-definition"}},
	})
}

// If this test fails because it is brittle, delete it.
func TestASecondDefinitionFollowsThePartOfItsContainer(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	listed := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, listed.PrimaryArtifactID)
	second := "- " + apitest.TermLine("lease", apitest.OtherLease)
	const definition, line = "definition lease term-second-definition", "term_line lease term-second-definition"
	for _, row := range []struct{ name, spec, want string }{
		{"a second definition in a block quote under Terms", "## Terms\n\n> " + second + "\n", definition},
		{"a second definition in a callout under Terms", "## Terms\n\n:::callout{kind=\"note\"}\n" + second + "\n:::\n", definition},
		{"a heading Terms inside a block quote, the line inside it", "> ## Terms\n>\n> " + second + "\n", definition},
		{"a heading Terms inside a block quote, the line after it", "> ## Terms\n\n" + second + "\n", line},
		{"a heading Terms inside a callout, the line after it", ":::callout{kind=\"note\"}\n## Terms\n:::\n\n" + second + "\n", line},
		{"a heading inside a block quote under Terms closes no outer part", "## Terms\n\n> ## Example\n>\n> A note.\n\n" + second + "\n", definition},
		{"a definition in a footnote under Terms", ":::requirement{#keep}\nDispatch keeps each comment.[^1]\n:::\n\n## Terms\n\n- " +
			apitest.TermLine("sirocco", "The wind of one desert.") + "\n\n[^1]: " + second + "\n", line},
		{"a definition in a footnote under another heading", ":::requirement{#keep}\nDispatch keeps each comment.[^1]\n:::\n\n## Notes\n\n[^1]: " + second + "\n", line},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, row.name, "# Spec\n\n"+row.spec)
			response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
			if response.Code != http.StatusConflict {
				t.Fatalf("request: status=%d body=%s, want 409 SPEC_FORM naming %q", response.Code, response.Body.String(), row.want)
			}
			var leases []string
			for _, finding := range apitest.DecodeBody[core.SpecFormErrorForTest](t, response).Findings {
				if specform.TermKey(finding.Node) == "lease" {
					leases = append(leases, string(finding.Kind)+" "+finding.Node+" "+string(finding.Rule))
				}
			}
			if len(leases) != 1 || leases[0] != row.want {
				t.Fatalf("the findings of lease = %q, want only %q: %s", leases, row.want, response.Body.String())
			}
		})
	}
}

func TestAnUnreadableApprovedDocumentRefusesEachRequestThatHoldsADefinition(t *testing.T) {
	t.Parallel()
	lease := apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition))
	again := apitest.SpecWithTerms(apitest.TermLine("session", otherSession))
	t.Run("control: a readable terms.md", func(t *testing.T) {
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
		requireFormRows(t, tree, []formRow{{name: "defines session again", spec: strings.TrimPrefix(again, "# Spec\n\n"),
			want: []string{"definition session term-second-definition"}}})
	})
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	terms := approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
	apitest.StoreUnreadableVersion(t, tree.Database, terms.ID, 1)
	const wayOut = "Write a new version of that document and request its approval"
	for _, row := range []struct{ name, spec string }{
		{"a second definition of a term of the unreadable terms.md", again},
		{"a new term", lease},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, row.name, row.spec)
			response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
			body := apitest.DecodeBody[core.SpecFormErrorForTest](t, response)
			var unreadable []core.SpecFormFindingForTest
			for _, finding := range body.Findings {
				if finding.Kind == specform.KindDocument {
					unreadable = append(unreadable, finding)
				}
			}
			if response.Code != http.StatusConflict || len(unreadable) != 1 || unreadable[0].Node != "terms.md" || unreadable[0].Rule != "unreadable" ||
				unreadable[0].Where != "terms.md version 1 of ACME-1" || !strings.Contains(unreadable[0].Detail, wayOut) {
				t.Fatalf("request: status=%d body=%s, want 409 with one unreadable finding of terms.md version 1 of ACME-1", response.Code, response.Body.String())
			}
			gate := core.SpecFormCarryBreaksFormFuncForTest(tree.Deps.SpecForm)
			tx, err := tree.Database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			breaks, err := gate(context.Background(), tx, nil, model.AskApprovalDocument{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1})
			_ = tx.Rollback(context.Background())
			if !breaks || err != nil {
				t.Errorf("the carry's gate = %v, %v; want a break and no error", breaks, err)
			}
		})
	}
	t.Run("control: a request that holds no definition", func(t *testing.T) {
		issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "No definition", "# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record."))
		testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil))
	})
}

// If this test fails because it is brittle, delete it.
func TestAnUnreadableOlderApprovedVersionOnlyOrdersTheList(t *testing.T) {
	t.Parallel()
	const second, third = "The hold of one session on one work unit.", "The hold that one session keeps on one work unit."
	for _, row := range []struct {
		name       string
		movesFirst bool
	}{
		{"B moves under the root after A's second approval", false},
		{"B moves under the root before A's second approval", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
			a := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
			apitest.ApproveFormDocument(t, tree.Handler, a.PrimaryArtifactID)
			b := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "B", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)))
			apitest.ApproveFormDocument(t, tree.Handler, b.PrimaryArtifactID)
			if row.movesFirst {
				apitest.ReparentFormIssue(t, tree.Handler, b.Key, tree.Root)
			}
			testserver.ApproveRevisionThrough(t, tree, tree.Handler, a, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", second), 2)
			if !row.movesFirst {
				apitest.ReparentFormIssue(t, tree.Handler, b.Key, tree.Root)
			}
			heldByA := core.SpecFormTermForTest{Term: "lease", Definition: second, Document: "spec.md", Version: 2, Issue: a.Key}
			if listed, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != heldByA {
				t.Fatalf("control, before the unreadable version: the list holds lease %d times, as %#v; want once, as %#v", count, listed, heldByA)
			}

			apitest.StoreUnreadableVersion(t, tree.Database, a.PrimaryArtifactID, 1)
			want := heldByA
			if row.movesFirst {
				want = core.SpecFormTermForTest{Term: "lease", Definition: apitest.OtherLease, Document: "spec.md", Version: 1, Issue: b.Key}
			}
			if listed, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != want {
				t.Fatalf("the list holds lease %d times, as %#v; want once, as %#v", count, listed, want)
			}
			line := apitest.OlderUnreadLine("spec.md", 1, a.Key)
			requireNewTermOpens := func(issue, term string) {
				t.Helper()
				c := apitest.CreateFormIssue(t, tree.Handler, tree.Root, issue, apitest.SpecWithTerms(apitest.TermLine(term, "A strong wind of one coast.")))
				opened := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, c.PrimaryArtifactID, nil))
				if opened.SpecForm == nil || !slices.ContainsFunc(opened.SpecForm.Unread, func(unread core.SpecFormUnreadForTest) bool { return unread.Line == line }) {
					t.Errorf("the request of %s opened, and its spec_form = %#v; want unread to name %q", issue, opened.SpecForm, line)
				}
			}
			requireNewTermOpens("C defines gale", "gale")
			if row.movesFirst {
				apitest.ReviseDocument(t, tree.Handler, a.PrimaryArtifactID, apitest.TermLine("lease", second), apitest.TermLine("lease", third), 3)
				testserver.AwaitSettled(t, tree.Database, a.PrimaryArtifactID)
				refused := apitest.RequestFormApproval(t, tree.Handler, a.PrimaryArtifactID, nil)
				byB := func(finding core.SpecFormFindingForTest) bool {
					return finding.Node == "lease" && finding.Rule == "term-second-definition" &&
						strings.HasPrefix(finding.Detail, "spec.md version 1 of "+b.Key+" already defines this term")
				}
				if refused.Code != http.StatusConflict || !slices.ContainsFunc(apitest.DecodeBody[core.SpecFormErrorForTest](t, refused).Findings, byB) {
					t.Fatalf("A's next version that keeps lease: status=%d body=%s; want 409 naming B's definition", refused.Code, refused.Body.String())
				}
				terms := testserver.UploadFormDocument(t, tree.Handler, tree.Root, "terms.md", apitest.TermsMd(apitest.TermLine("lease", third)))
				if response := apitest.RequestFormApproval(t, tree.Handler, terms.ID, nil); response.Code != http.StatusConflict ||
					!slices.ContainsFunc(apitest.DecodeBody[core.SpecFormErrorForTest](t, response).Findings, byB) {
					t.Fatalf("the root's terms.md that defines lease: status=%d body=%s; want 409 naming B's definition", response.Code, response.Body.String())
				}
				testserver.ApproveRevisionThrough(t, tree, tree.Handler, b, apitest.TermLine("lease", apitest.OtherLease), apitest.TermLine("gust", "A short strong wind of one coast."), 2)
				testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, a.PrimaryArtifactID, nil))
				if listed, count := testserver.ListedOf(t, tree.Handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != heldByA {
					t.Fatalf("after B's version without lease: the list holds lease %d times, as %#v; want once, as %#v", count, listed, heldByA)
				}
				return
			}
			testserver.ApproveRevisionThrough(t, tree, tree.Handler, a, apitest.TermLine("lease", second), apitest.TermLine("lease", third), 3)
			requireNewTermOpens("D defines sirocco", "sirocco")
		})
	}
}

func TestTheWayOutOfTwoUnreadableDocumentsIsAVersionWithNoDefinition(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	x := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "X", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, x.PrimaryArtifactID)
	y := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Y", apitest.SpecWithTerms(apitest.TermLine("gale", "A strong wind of one coast.")))
	apitest.ApproveFormDocument(t, tree.Handler, y.PrimaryArtifactID)
	apitest.ReviseDocument(t, tree.Handler, x.PrimaryArtifactID, apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("lease", apitest.OtherLease), 2)
	apitest.ReviseDocument(t, tree.Handler, y.PrimaryArtifactID, "Terms", "Winds", 2)
	testserver.AwaitSettled(t, tree.Database, x.PrimaryArtifactID, y.PrimaryArtifactID)
	apitest.StoreUnreadableVersion(t, tree.Database, x.PrimaryArtifactID, 1)
	apitest.StoreUnreadableVersion(t, tree.Database, y.PrimaryArtifactID, 1)

	refused := apitest.RequestFormApproval(t, tree.Handler, x.PrimaryArtifactID, nil)
	const wayOut = "Write a new version of that document and request its approval. " +
		"If Dispatch refuses that request for the same reason, write that version with no definition first"
	var unreadable []core.SpecFormFindingForTest
	for _, finding := range apitest.DecodeBody[core.SpecFormErrorForTest](t, refused).Findings {
		if finding.Kind == specform.KindDocument {
			unreadable = append(unreadable, finding)
		}
	}
	if refused.Code != http.StatusConflict || len(unreadable) != 1 || unreadable[0].Where != "spec.md version 1 of "+y.Key ||
		!strings.HasSuffix(unreadable[0].Detail, wayOut) {
		t.Fatalf("the request of X: status=%d body=%s; want 409 with one unreadable finding of spec.md version 1 of %s that ends %q",
			refused.Code, refused.Body.String(), y.Key, wayOut)
	}
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, y.PrimaryArtifactID, nil))
	apitest.ApproveFormDocument(t, tree.Handler, y.PrimaryArtifactID)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, x.PrimaryArtifactID, nil))
}

func latestUnreadLine(document string, version int, issue string) string {
	return unreadLine(document, version, issue) + " The list of terms can lack the terms of that version. " +
		"To change that, write a new version of that document and request its approval."
}

func namesUnread(unread []core.SpecFormUnreadForTest, artifactID string, version int, line string) bool {
	return slices.ContainsFunc(unread, func(each core.SpecFormUnreadForTest) bool {
		return each.ArtifactID == artifactID && each.Version == version && each.Line == line
	})
}

// If this test fails because it is brittle, delete it.
func TestEachAnswerThatGivesTheListNamesEachApprovedVersionThatDispatchCannotRead(t *testing.T) {
	t.Parallel()
	fault := testserver.FormFaults[0]
	spec := "# Spec\n\n" + apitest.FormRequirement(fault.Node, fault.Clean) + "\n## Terms\n\n" + apitest.TermList([]string{apitest.TermLine("lease", apitest.LeaseDefinition)})
	session := core.SpecFormTermForTest{Term: "session", Definition: apitest.SessionDefinition, Document: "terms.md", Version: 1, Issue: "ACME-1"}
	t.Run("the document itself", func(t *testing.T) {
		t.Parallel()
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
		d := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "D", spec)
		apitest.ApproveFormDocument(t, tree.Handler, d.PrimaryArtifactID)
		e := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "E", "# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record."))
		apitest.StoreUnreadableVersion(t, tree.Database, d.PrimaryArtifactID, 1)
		line := latestUnreadLine("spec.md", 1, d.Key)
		t.Run("control: the read of another document", func(t *testing.T) {
			if read := testserver.SpecFormReadOf(t, tree.Handler, e.PrimaryArtifactID); !namesUnread(read.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the read of E names %#v in unread; want %q", read.Unread, line)
			}
		})
		t.Run("the read at the unreadable version", func(t *testing.T) {
			response := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+d.PrimaryArtifactID+"/spec-form?version=1", nil, "alice")
			if read := apitest.DecodeBody[documents.SpecFormReadForTest](t, response); response.Code != http.StatusOK || !namesUnread(read.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the read of D at version 1: status=%d body=%s; want unread to name %q", response.Code, response.Body.String(), line)
			}
		})
		apitest.ReviseDocument(t, tree.Handler, d.PrimaryArtifactID, apitest.LeaseDefinition, apitest.OtherLease, 2)
		testserver.AwaitSettled(t, tree.Database, d.PrimaryArtifactID)
		t.Run("the read at the newer version, which --terms prints", func(t *testing.T) {
			read := testserver.SpecFormReadOf(t, tree.Handler, d.PrimaryArtifactID)
			if read.Version != 2 || !slices.Equal(read.Terms, []core.SpecFormTermForTest{session}) || !namesUnread(read.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the read of D at version %d lists %#v and names %#v in unread; want version 2, the list without lease, and unread to name %q",
					read.Version, read.Terms, read.Unread, line)
			}
		})
		t.Run("the answer of the request, which the gate opens", func(t *testing.T) {
			opened := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, d.PrimaryArtifactID, nil))
			if opened.SpecForm == nil || opened.SpecForm.Terms != 1 || !namesUnread(opened.SpecForm.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the request of D opened with spec_form %#v; want 1 term and unread to name %q", opened.SpecForm, line)
			}
		})
	})
	t.Run("a refusal", func(t *testing.T) {
		t.Parallel()
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
		d := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "D", spec)
		apitest.ApproveFormDocument(t, tree.Handler, d.PrimaryArtifactID)
		apitest.ReviseDocument(t, tree.Handler, d.PrimaryArtifactID, fault.Clean, fault.Broken, 2)
		testserver.AwaitSettled(t, tree.Database, d.PrimaryArtifactID)
		apitest.StoreUnreadableVersion(t, tree.Database, d.PrimaryArtifactID, 1)
		t.Run("the refusal of the request", func(t *testing.T) {
			requireFormRefusal(t, "the request of D", apitest.RequestFormApproval(t, tree.Handler, d.PrimaryArtifactID, nil), specform.ActRequest, fault.Findings(d, 2)...)
		})
		t.Run("the refusal of the person's approval", func(t *testing.T) {
			requireFormRefusal(t, "the approval of D", apitest.ReviewFormDocument(t, tree.Handler, d.PrimaryArtifactID, "approved", ""), specform.ActApproval, fault.Findings(d, 2)...)
		})
	})
	t.Run("the reason of a reopen", func(t *testing.T) {
		t.Parallel()
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", apitest.SessionDefinition)))
		d := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "D", spec)
		apitest.ApproveFormDocument(t, tree.Handler, d.PrimaryArtifactID)
		apitest.ReviseDocument(t, tree.Handler, d.PrimaryArtifactID, fault.Clean, fault.Broken, 2)
		testserver.AwaitSettled(t, tree.Database, d.PrimaryArtifactID)
		request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, d.PrimaryArtifactID, nil)).Ask.ID
		apitest.StoreUnreadableVersion(t, tree.Database, d.PrimaryArtifactID, 1)
		apitest.ReparentFormIssue(t, tree.Handler, d.Key, tree.Root)
		seq := testserver.ReopenFormIssue(t, tree, d.Key)
		lines := append(fault.Lines(2), latestUnreadLine("spec.md", 1, d.Key))
		testserver.RequireLeftResolved(t, tree.Handler, tree.Database, d.Key, seq, request, strings.Join(lines, "\n"), model.Actor{Kind: "user", ID: "alice"})
	})
}

func TestEachCandidateInputOfTheSecondReaderOnTheRoute(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	approveTermsMd(t, tree, tree.Root, apitest.TermsMd(apitest.TermLine("session", "One conversation of an agent.")))
	for _, row := range []struct {
		name, markdown string
		want           []string
		definitions    int
	}{
		{name: "a quote", markdown: "# Spec\n\n> - **session**: One saved process.\n",
			want: []string{"term_line session term-second-definition"}},
		{name: "a callout", markdown: "# Spec\n\n:::callout{kind=\"note\"}\n- **session**: One saved process.\n:::\n",
			want: []string{"term_line session term-second-definition"}},
		{name: "a table cell", markdown: "# Spec\n\n| Term | Meaning |\n| --- | --- |\n| **session** | One saved process. |\n"},
		{name: "a code example", markdown: "# Spec\n\n~~~markdown\n## Terms\n\n- **session**: One saved process.\n~~~\n"},
		{name: "a referenced footnote", markdown: "# Spec\n\nA note.[^meaning]\n\n[^meaning]:\n    ## Terms\n\n    - **session**: One saved process.\n",
			want: []string{"definition session term-second-definition"}},
		{name: "another case", markdown: "# Spec\n\n## Terms\n\n- **Session**: One saved process.\n",
			want: []string{"definition Session term-second-definition"}},
		{name: "a linked name", markdown: "# Spec\n\n## Terms\n\n- **[session](https://example.com/session)**: One saved process.\n",
			want: []string{"definition session term-second-definition"}},
		{name: "a code-font name: the name as the page shows it, so one name with session", markdown: "# Spec\n\n## Terms\n\n- **`session`**: One saved process.\n",
			want: []string{"definition session term-second-definition"}},
		{name: "a visually similar name", markdown: "# Spec\n\n## Terms\n\n- **sessi\u043en**: One saved process.\n",
			want: []string{"definition sessi\u043en term-name"}},
		{name: "the honest control: a first definition under a bold heading Terms", markdown: "# Spec\n\n## **Terms**\n\n- **zephyr**: One warm wind.\n",
			definitions: 1},
		{name: "the honest control: a footnote that gives a source", markdown: "# Spec\n\n## Terms\n\n- **zephyr**: One warm wind.[^source]\n\n[^source]: See [source](https://example.com/source).\n",
			want: []string{"definition zephyr definition-sentences"}},
		{name: "a footnote that gives a source with a year", markdown: "# Spec\n\n## Terms\n\n- **mooring**: The rope that ties one boat to a dock.[^1]\n\n[^1]: The harbour manual of 2024 gives this meaning.\n",
			want: []string{"definition mooring definition-sentences"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, row.name, row.markdown)
			response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
			if len(row.want) == 0 {
				read := testserver.RequireFormRequestOpened(t, response)
				if read.SpecForm == nil || read.SpecForm.Texts[specform.KindDefinition] != row.definitions {
					t.Fatalf("the request opened with spec_form %#v; want %d definitions read", read.SpecForm, row.definitions)
				}
				return
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("request: status=%d body=%s, want 409 SPEC_FORM naming %q", response.Code, response.Body.String(), row.want)
			}
			var got []string
			for _, finding := range apitest.DecodeBody[core.SpecFormErrorForTest](t, response).Findings {
				got = append(got, fmt.Sprintf("%s %s %s", finding.Kind, finding.Node, finding.Rule))
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("the refusal names %q, want %q: %s", got, row.want, response.Body.String())
			}
		})
	}
}
