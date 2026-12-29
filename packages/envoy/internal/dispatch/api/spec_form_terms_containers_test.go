package api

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

func clonedSpecFormTree(t *testing.T, key string, options testServerOptions, extend func(t *testing.T, tree specFormTree)) specFormTree {
	t.Helper()
	const root, outside = "ACME-1", "ACME-2"
	if options.specRoots != root {
		t.Fatalf("a cloned spec form tree's server names the roots %q, want %s, the template's", options.specRoots, root)
	}
	options.store = storetest.OpenFilled(t, storetest.Filled{Key: key, Fill: func(_ context.Context, database *store.Store) error {
		handler, deps, _, stop := newStoppableTestServer(t, testServerOptions{specRoots: root, store: database})
		defer stop()
		tree := seedSpecFormTree(t, handler, database, deps)
		if tree.outside != outside {
			t.Fatalf("the top issue outside the root is %s, want %s", tree.outside, outside)
		}
		if extend != nil {
			extend(t, tree)
		}
		return nil
	}})
	handler, database, deps := newTestServer(t, options)
	return specFormTree{handler: handler, database: database, deps: deps, root: root, outside: outside}
}

const leaseListedKey = "ACME-3"

func leaseListedTree(t *testing.T) specFormTree {
	t.Helper()
	return clonedSpecFormTree(t, "api spec form tree under ACME-1 whose list holds lease (leaseListedTree)", testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())}, func(t *testing.T, tree specFormTree) {
		listed := createFormIssue(t, tree.handler, tree.root, "Defines lease", specWithTerms(termLine("lease", leaseDefinition)))
		if listed.Key != leaseListedKey {
			t.Fatalf("the issue that defines lease is %s, want %s", listed.Key, leaseListedKey)
		}
		approveFormDocument(t, tree.handler, listed.PrimaryArtifactID)
	})
}

func TestASecondDefinitionIsRefusedInEachPlaceOfEachDocumentOfARequest(t *testing.T) {
	t.Parallel()
	second := "- " + termLine("lease", otherLease)
	for _, container := range termContainers {
		for _, part := range []struct {
			name       string
			underTerms bool
		}{{"under Terms", true}, {"under another heading", false}} {
			t.Run(container.name+", "+part.name, func(t *testing.T) {
				t.Parallel()
				tree := leaseListedTree(t)
				where := "spec.md version 1 of " + leaseListedKey
				placed := container.place(second) + "\n"
				for _, document := range []string{"spec.md", "verification.md", "terms.md"} {
					spec := "# Spec\n\n:::requirement{#keep}\nDispatch keeps each comment.\n:::\n"
					verification := "# Verification\n\n:::check{#kept}\nThe test reads each comment.\n:::\n"
					terms := "# Terms\n\n- " + termLine("session", sessionDefinition) + "\n"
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
					if document == "terms.md" {
						artifact := uploadFormDocument(t, tree.handler, tree.root, "terms.md", terms)
						artifactID = artifact.ID
						response = requestFormApproval(t, tree.handler, artifact.ID, nil)
					} else {
						issue := createFormIssue(t, tree.handler, tree.root, "Names lease in "+document, spec)
						checks := uploadFormDocument(t, tree.handler, issue.Key, "verification.md", verification)
						artifactID = map[string]string{"spec.md": issue.PrimaryArtifactID, "verification.md": checks.ID}[document]
						response = requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, map[string]any{"include_verification": true})
					}
					var leases []specFormFinding
					if response.Code == http.StatusConflict {
						for _, finding := range decodeBody[specFormError](t, response).Findings {
							if specform.TermKey(finding.Node) == "lease" {
								leases = append(leases, finding)
							}
						}
					}
					if !container.node {
						if len(leases) != 0 {
							t.Errorf("%s: the line in %s is no block, but the refusal names lease: %#v", document, container.name, leases)
						}
						continue
					}
					closed := strings.HasPrefix(placed, "## ") && document != "terms.md"
					want := termLineFinding(document, artifactID, 1, "lease", otherLease, where)
					if part.underTerms && !closed {
						want = definitionFinding(document, artifactID, 1, "lease", otherLease, "term-second-definition", alreadyDefines(where))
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
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
	listed := createFormIssue(t, tree.handler, tree.root, "Defines lease", specWithTerms(termLine("lease", leaseDefinition)))
	approveFormDocument(t, tree.handler, listed.PrimaryArtifactID)
	requireFormRows(t, tree, []formRow{
		{name: "a heading Terms in bold", spec: "## **Terms**\n\n- " + termLine("lease", otherLease) + "\n",
			want: []string{"definition lease term-second-definition"}},
		{name: "the control: a heading Terms: in bold", spec: "## **Terms:**\n\n- " + termLine("lease", otherLease) + "\n",
			want: []string{`heading "Terms:" terms-heading`, "term_line lease term-second-definition"}},
	})
}

// If this test fails because it is brittle, delete it.
func TestASecondDefinitionFollowsThePartOfItsContainer(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
	listed := createFormIssue(t, tree.handler, tree.root, "Defines lease", specWithTerms(termLine("lease", leaseDefinition)))
	approveFormDocument(t, tree.handler, listed.PrimaryArtifactID)
	second := "- " + termLine("lease", otherLease)
	const definition, line = "definition lease term-second-definition", "term_line lease term-second-definition"
	for _, row := range []struct{ name, spec, want string }{
		{"a second definition in a block quote under Terms", "## Terms\n\n> " + second + "\n", definition},
		{"a second definition in a callout under Terms", "## Terms\n\n:::callout{kind=\"note\"}\n" + second + "\n:::\n", definition},
		{"a heading Terms inside a block quote, the line inside it", "> ## Terms\n>\n> " + second + "\n", definition},
		{"a heading Terms inside a block quote, the line after it", "> ## Terms\n\n" + second + "\n", line},
		{"a heading Terms inside a callout, the line after it", ":::callout{kind=\"note\"}\n## Terms\n:::\n\n" + second + "\n", line},
		{"a heading inside a block quote under Terms closes no outer part", "## Terms\n\n> ## Example\n>\n> A note.\n\n" + second + "\n", definition},
		{"a definition in a footnote under Terms", ":::requirement{#keep}\nDispatch keeps each comment.[^1]\n:::\n\n## Terms\n\n- " +
			termLine("sirocco", "The wind of one desert.") + "\n\n[^1]: " + second + "\n", line},
		{"a definition in a footnote under another heading", ":::requirement{#keep}\nDispatch keeps each comment.[^1]\n:::\n\n## Notes\n\n[^1]: " + second + "\n", line},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createFormIssue(t, tree.handler, tree.root, row.name, "# Spec\n\n"+row.spec)
			response := requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil)
			if response.Code != http.StatusConflict {
				t.Fatalf("request: status=%d body=%s, want 409 SPEC_FORM naming %q", response.Code, response.Body.String(), row.want)
			}
			var leases []string
			for _, finding := range decodeBody[specFormError](t, response).Findings {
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
	lease := specWithTerms(termLine("lease", leaseDefinition))
	again := specWithTerms(termLine("session", otherSession))
	t.Run("control: a readable terms.md", func(t *testing.T) {
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.root, termsMd(termLine("session", sessionDefinition)))
		requireFormRows(t, tree, []formRow{{name: "defines session again", spec: strings.TrimPrefix(again, "# Spec\n\n"),
			want: []string{"definition session term-second-definition"}}})
	})
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
	terms := approveTermsMd(t, tree, tree.root, termsMd(termLine("session", sessionDefinition)))
	storeUnreadableVersion(t, tree.database, terms.ID, 1)
	const wayOut = "Write a new version of that document and request its approval"
	for _, row := range []struct{ name, spec string }{
		{"a second definition of a term of the unreadable terms.md", again},
		{"a new term", lease},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createFormIssue(t, tree.handler, tree.root, row.name, row.spec)
			response := requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil)
			body := decodeBody[specFormError](t, response)
			var unreadable []specFormFinding
			for _, finding := range body.Findings {
				if finding.Kind == specform.KindDocument {
					unreadable = append(unreadable, finding)
				}
			}
			if response.Code != http.StatusConflict || len(unreadable) != 1 || unreadable[0].Node != "terms.md" || unreadable[0].Rule != "unreadable" ||
				unreadable[0].Where != "terms.md version 1 of ACME-1" || !strings.Contains(unreadable[0].Detail, wayOut) {
				t.Fatalf("request: status=%d body=%s, want 409 with one unreadable finding of terms.md version 1 of ACME-1", response.Code, response.Body.String())
			}
			gate := tree.deps.SpecForm.carryBreaksForm
			tx, err := tree.database.Pool.Begin(context.Background())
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
		issue := createFormIssue(t, tree.handler, tree.root, "No definition", "# Spec\n\n"+formRequirement("clean", "Dispatch shows each record."))
		requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil))
	})
}

func olderUnreadLine(document string, version int, issue string) string {
	return fmt.Sprintf("Dispatch cannot read %s version %d of %s, an older approved version of a document under the root. "+
		"So the list orders the definitions of that document as if that version held no term.", document, version, issue)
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
			tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
			a := createFormIssue(t, tree.handler, tree.root, "A", specWithTerms(termLine("lease", leaseDefinition)))
			approveFormDocument(t, tree.handler, a.PrimaryArtifactID)
			b := createFormIssue(t, tree.handler, tree.outside, "B", specWithTerms(termLine("lease", otherLease)))
			approveFormDocument(t, tree.handler, b.PrimaryArtifactID)
			if row.movesFirst {
				reparentFormIssue(t, tree.handler, b.Key, tree.root)
			}
			approveRevisionThrough(t, tree, tree.handler, a, termLine("lease", leaseDefinition), termLine("lease", second), 2)
			if !row.movesFirst {
				reparentFormIssue(t, tree.handler, b.Key, tree.root)
			}
			heldByA := specFormTerm{Term: "lease", Definition: second, Document: "spec.md", Version: 2, Issue: a.Key}
			if listed, count := listedOf(t, tree.handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != heldByA {
				t.Fatalf("control, before the unreadable version: the list holds lease %d times, as %#v; want once, as %#v", count, listed, heldByA)
			}

			storeUnreadableVersion(t, tree.database, a.PrimaryArtifactID, 1)
			want := heldByA
			if row.movesFirst {
				want = specFormTerm{Term: "lease", Definition: otherLease, Document: "spec.md", Version: 1, Issue: b.Key}
			}
			if listed, count := listedOf(t, tree.handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != want {
				t.Fatalf("the list holds lease %d times, as %#v; want once, as %#v", count, listed, want)
			}
			line := olderUnreadLine("spec.md", 1, a.Key)
			requireNewTermOpens := func(issue, term string) {
				t.Helper()
				c := createFormIssue(t, tree.handler, tree.root, issue, specWithTerms(termLine(term, "A strong wind of one coast.")))
				opened := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, c.PrimaryArtifactID, nil))
				if opened.SpecForm == nil || !slices.ContainsFunc(opened.SpecForm.Unread, func(unread specFormUnread) bool { return unread.Line == line }) {
					t.Errorf("the request of %s opened, and its spec_form = %#v; want unread to name %q", issue, opened.SpecForm, line)
				}
			}
			requireNewTermOpens("C defines gale", "gale")
			if row.movesFirst {
				reviseDocument(t, tree.handler, a.PrimaryArtifactID, termLine("lease", second), termLine("lease", third), 3)
				awaitSettled(t, tree.database, a.PrimaryArtifactID)
				refused := requestFormApproval(t, tree.handler, a.PrimaryArtifactID, nil)
				byB := func(finding specFormFinding) bool {
					return finding.Node == "lease" && finding.Rule == "term-second-definition" &&
						strings.HasPrefix(finding.Detail, "spec.md version 1 of "+b.Key+" already defines this term")
				}
				if refused.Code != http.StatusConflict || !slices.ContainsFunc(decodeBody[specFormError](t, refused).Findings, byB) {
					t.Fatalf("A's next version that keeps lease: status=%d body=%s; want 409 naming B's definition", refused.Code, refused.Body.String())
				}
				terms := uploadFormDocument(t, tree.handler, tree.root, "terms.md", termsMd(termLine("lease", third)))
				if response := requestFormApproval(t, tree.handler, terms.ID, nil); response.Code != http.StatusConflict ||
					!slices.ContainsFunc(decodeBody[specFormError](t, response).Findings, byB) {
					t.Fatalf("the root's terms.md that defines lease: status=%d body=%s; want 409 naming B's definition", response.Code, response.Body.String())
				}
				approveRevisionThrough(t, tree, tree.handler, b, termLine("lease", otherLease), termLine("gust", "A short strong wind of one coast."), 2)
				requireFormRequestOpened(t, requestFormApproval(t, tree.handler, a.PrimaryArtifactID, nil))
				if listed, count := listedOf(t, tree.handler, a.PrimaryArtifactID, "lease"); count != 1 || listed != heldByA {
					t.Fatalf("after B's version without lease: the list holds lease %d times, as %#v; want once, as %#v", count, listed, heldByA)
				}
				return
			}
			approveRevisionThrough(t, tree, tree.handler, a, termLine("lease", second), termLine("lease", third), 3)
			requireNewTermOpens("D defines sirocco", "sirocco")
		})
	}
}

func TestTheWayOutOfTwoUnreadableDocumentsIsAVersionWithNoDefinition(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
	x := createFormIssue(t, tree.handler, tree.root, "X", specWithTerms(termLine("lease", leaseDefinition)))
	approveFormDocument(t, tree.handler, x.PrimaryArtifactID)
	y := createFormIssue(t, tree.handler, tree.root, "Y", specWithTerms(termLine("gale", "A strong wind of one coast.")))
	approveFormDocument(t, tree.handler, y.PrimaryArtifactID)
	reviseDocument(t, tree.handler, x.PrimaryArtifactID, termLine("lease", leaseDefinition), termLine("lease", otherLease), 2)
	reviseDocument(t, tree.handler, y.PrimaryArtifactID, "Terms", "Winds", 2)
	awaitSettled(t, tree.database, x.PrimaryArtifactID, y.PrimaryArtifactID)
	storeUnreadableVersion(t, tree.database, x.PrimaryArtifactID, 1)
	storeUnreadableVersion(t, tree.database, y.PrimaryArtifactID, 1)

	refused := requestFormApproval(t, tree.handler, x.PrimaryArtifactID, nil)
	const wayOut = "Write a new version of that document and request its approval. " +
		"If Dispatch refuses that request for the same reason, write that version with no definition first"
	var unreadable []specFormFinding
	for _, finding := range decodeBody[specFormError](t, refused).Findings {
		if finding.Kind == specform.KindDocument {
			unreadable = append(unreadable, finding)
		}
	}
	if refused.Code != http.StatusConflict || len(unreadable) != 1 || unreadable[0].Where != "spec.md version 1 of "+y.Key ||
		!strings.HasSuffix(unreadable[0].Detail, wayOut) {
		t.Fatalf("the request of X: status=%d body=%s; want 409 with one unreadable finding of spec.md version 1 of %s that ends %q",
			refused.Code, refused.Body.String(), y.Key, wayOut)
	}
	requireFormRequestOpened(t, requestFormApproval(t, tree.handler, y.PrimaryArtifactID, nil))
	approveFormDocument(t, tree.handler, y.PrimaryArtifactID)
	requireFormRequestOpened(t, requestFormApproval(t, tree.handler, x.PrimaryArtifactID, nil))
}

func latestUnreadLine(document string, version int, issue string) string {
	return unreadLine(document, version, issue) + " The list of terms can lack the terms of that version. " +
		"To change that, write a new version of that document and request its approval."
}

func namesUnread(unread []specFormUnread, artifactID string, version int, line string) bool {
	return slices.ContainsFunc(unread, func(each specFormUnread) bool {
		return each.ArtifactID == artifactID && each.Version == version && each.Line == line
	})
}

// If this test fails because it is brittle, delete it.
func TestEachAnswerThatGivesTheListNamesEachApprovedVersionThatDispatchCannotRead(t *testing.T) {
	t.Parallel()
	fault := formFaults[0]
	spec := "# Spec\n\n" + formRequirement(fault.node, fault.clean) + "\n## Terms\n\n" + termList([]string{termLine("lease", leaseDefinition)})
	session := specFormTerm{Term: "session", Definition: sessionDefinition, Document: "terms.md", Version: 1, Issue: "ACME-1"}
	t.Run("the document itself", func(t *testing.T) {
		t.Parallel()
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.root, termsMd(termLine("session", sessionDefinition)))
		d := createFormIssue(t, tree.handler, tree.root, "D", spec)
		approveFormDocument(t, tree.handler, d.PrimaryArtifactID)
		e := createFormIssue(t, tree.handler, tree.root, "E", "# Spec\n\n"+formRequirement("clean", "Dispatch shows each record."))
		storeUnreadableVersion(t, tree.database, d.PrimaryArtifactID, 1)
		line := latestUnreadLine("spec.md", 1, d.Key)
		t.Run("control: the read of another document", func(t *testing.T) {
			if read := specFormReadOf(t, tree.handler, e.PrimaryArtifactID); !namesUnread(read.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the read of E names %#v in unread; want %q", read.Unread, line)
			}
		})
		t.Run("the read at the unreadable version", func(t *testing.T) {
			response := dispatchRequest(t, tree.handler, http.MethodGet, "/api/v1/artifacts/"+d.PrimaryArtifactID+"/spec-form?version=1", nil, "alice")
			if read := decodeBody[specFormRead](t, response); response.Code != http.StatusOK || !namesUnread(read.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the read of D at version 1: status=%d body=%s; want unread to name %q", response.Code, response.Body.String(), line)
			}
		})
		reviseDocument(t, tree.handler, d.PrimaryArtifactID, leaseDefinition, otherLease, 2)
		awaitSettled(t, tree.database, d.PrimaryArtifactID)
		t.Run("the read at the newer version, which --terms prints", func(t *testing.T) {
			read := specFormReadOf(t, tree.handler, d.PrimaryArtifactID)
			if read.Version != 2 || !slices.Equal(read.Terms, []specFormTerm{session}) || !namesUnread(read.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the read of D at version %d lists %#v and names %#v in unread; want version 2, the list without lease, and unread to name %q",
					read.Version, read.Terms, read.Unread, line)
			}
		})
		t.Run("the answer of the request, which the gate opens", func(t *testing.T) {
			opened := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, d.PrimaryArtifactID, nil))
			if opened.SpecForm == nil || opened.SpecForm.Terms != 1 || !namesUnread(opened.SpecForm.Unread, d.PrimaryArtifactID, 1, line) {
				t.Errorf("the request of D opened with spec_form %#v; want 1 term and unread to name %q", opened.SpecForm, line)
			}
		})
	})
	t.Run("a refusal", func(t *testing.T) {
		t.Parallel()
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.root, termsMd(termLine("session", sessionDefinition)))
		d := createFormIssue(t, tree.handler, tree.root, "D", spec)
		approveFormDocument(t, tree.handler, d.PrimaryArtifactID)
		reviseDocument(t, tree.handler, d.PrimaryArtifactID, fault.clean, fault.broken, 2)
		awaitSettled(t, tree.database, d.PrimaryArtifactID)
		storeUnreadableVersion(t, tree.database, d.PrimaryArtifactID, 1)
		t.Run("the refusal of the request", func(t *testing.T) {
			requireFormRefusal(t, "the request of D", requestFormApproval(t, tree.handler, d.PrimaryArtifactID, nil), specform.ActRequest, fault.findings(d, 2)...)
		})
		t.Run("the refusal of the person's approval", func(t *testing.T) {
			requireFormRefusal(t, "the approval of D", reviewFormDocument(t, tree.handler, d.PrimaryArtifactID, "approved", ""), specform.ActApproval, fault.findings(d, 2)...)
		})
	})
	t.Run("the reason of a reopen", func(t *testing.T) {
		t.Parallel()
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
		approveTermsMd(t, tree, tree.root, termsMd(termLine("session", sessionDefinition)))
		d := createFormIssue(t, tree.handler, tree.outside, "D", spec)
		approveFormDocument(t, tree.handler, d.PrimaryArtifactID)
		reviseDocument(t, tree.handler, d.PrimaryArtifactID, fault.clean, fault.broken, 2)
		awaitSettled(t, tree.database, d.PrimaryArtifactID)
		request := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, d.PrimaryArtifactID, nil)).Ask.ID
		storeUnreadableVersion(t, tree.database, d.PrimaryArtifactID, 1)
		reparentFormIssue(t, tree.handler, d.Key, tree.root)
		seq := reopenFormIssue(t, tree, d.Key)
		lines := append(fault.lines(2), latestUnreadLine("spec.md", 1, d.Key))
		requireLeftResolved(t, tree.handler, tree.database, d.Key, seq, request, strings.Join(lines, "\n"), model.Actor{Kind: "user", ID: "alice"})
	})
}

func TestEachCandidateInputOfTheSecondReaderOnTheRoute(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
	approveTermsMd(t, tree, tree.root, termsMd(termLine("session", "One conversation of an agent.")))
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
			issue := createFormIssue(t, tree.handler, tree.root, row.name, row.markdown)
			response := requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil)
			if len(row.want) == 0 {
				read := requireFormRequestOpened(t, response)
				if read.SpecForm == nil || read.SpecForm.Texts[specform.KindDefinition] != row.definitions {
					t.Fatalf("the request opened with spec_form %#v; want %d definitions read", read.SpecForm, row.definitions)
				}
				return
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("request: status=%d body=%s, want 409 SPEC_FORM naming %q", response.Code, response.Body.String(), row.want)
			}
			var got []string
			for _, finding := range decodeBody[specFormError](t, response).Findings {
				got = append(got, fmt.Sprintf("%s %s %s", finding.Kind, finding.Node, finding.Rule))
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("the refusal names %q, want %q: %s", got, row.want, response.Body.String())
			}
		})
	}
}
