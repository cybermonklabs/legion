//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
)

const withdrawnDecision = "\n:::ask{#close-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

const specFormTreeTemplate = "api spec form tree under ACME-1 (clonedSpecFormTree)"

// If this test fails because it is brittle, delete it.
func TestAReopenJudgesTheVersionsThatTheRequestNamesOnceItMoves(t *testing.T) {
	t.Parallel()
	edited := func(edit string) func(document *pmdoc.Node) error {
		return func(document *pmdoc.Node) error {
			pmdoc.Walk(document, func(node *pmdoc.Node) bool {
				if node.Type != "requirement" && node.Type != "check" {
					return true
				}
				node.Children[0].Children[0].Text = edit
				return false
			})
			return nil
		}
	}
	control := testserver.FormFault{Name: "the control of v-form, two sentences of 25 words each", Node: "show-person", Kind: specform.KindStatement,
		Clean: "Dispatch shows the person each question.", Broken: twentyFiveWords}
	for _, path := range []string{"the reopen", "the repair pass"} {
		for _, fault := range append(slices.Clone(testserver.FormFaults), control) {
			broken := fault.Node != control.Node
			name := path + ", " + fault.Name + ", in an edit while the issue is closed"
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				documentClock := clocktest.New(time.Now())
				tree := clonedSpecFormTree(t, specFormTreeTemplate, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentSocket: true, DocumentClock: documentClock}, nil)
				documents := testserver.DocumentServiceIn(t, tree.Deps.Docs)
				issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, name, fault.Document(fault.Clean))
				request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
				peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
				apitest.CloseIssueThroughPatch(t, tree.Handler, tree.Database, issue.Key)
				closed := apitest.ClosedEditFixture{Handler: tree.Handler, Database: tree.Database, Documents: documents, Spec: issue.PrimaryArtifactID, Peer: peer, Clocks: []*clocktest.Fake{documentClock}}
				version := apitest.SettleClosedEdit(t, closed, edited(fault.Broken))
				if named := apitest.ReadCarriedAsk(t, tree.Handler, request).Approval.Version; version != 2 || named != 1 {
					t.Fatalf("the closed issue's settlement wrote version %d, and the request names version %d; want version 2 and a request at version 1", version, named)
				}
				if read := specFormReadAtVersion(t, tree, issue.PrimaryArtifactID, 2); read.RefusesApproval != broken {
					t.Fatalf("the read route says version 2 refuses its approval: %t, want %t", read.RefusesApproval, broken)
				}

				seq := apitest.LastIssueSeq(t, tree.Database, issue.Key)
				reviews := readFormState(t, tree.Database, issue.Key).reviews
				actor := model.Actor{Kind: "user", ID: "alice"}
				if path == "the reopen" {
					if response := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); response.Code != http.StatusOK {
						t.Fatalf("reopen %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
					}
				} else {
					repair := testserver.RepairFixture{Handler: tree.Handler, Database: tree.Database, Documents: documents, Deps: tree.Deps}
					actor = apitest.RepairActor("session-reopener")
					if _, err := tree.Database.Pool.Exec(context.Background(), `update issues set status = 'todo', closed_at = null, updated_at = now() where key = $1`, issue.Key); err != nil {
						t.Fatalf("reopen %s: %v", issue.Key, err)
					}
					testserver.AppendIssueEvent(t, repair, issue.Key, "issue.updated", "todo", actor)
					seq = apitest.LastIssueSeq(t, tree.Database, issue.Key)
					testserver.RepairNow(t, repair)
				}
				if broken {
					testserver.RequireLeftResolved(t, tree.Handler, tree.Database, issue.Key, seq, request, strings.Join(fault.Lines(2), "\n"), actor)
					testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
					if after := readFormState(t, tree.Database, issue.Key).reviews; after != reviews {
						t.Fatalf("the restore that left the request resolved wrote %d reviews", after-reviews)
					}
					return
				}
				requireRestoredOpen(t, tree, issue.Key, seq, request)
				if named := apitest.ReadCarriedAsk(t, tree.Handler, request).Approval.Version; named != 2 {
					t.Fatalf("the restored request names version %d, want version 2", named)
				}
			})
		}
	}
	fault := testserver.FormFaults[0]
	for _, owed := range []string{"a withdrawn block ask", "an edit not yet settled"} {
		for _, broken := range []bool{false, true} {
			name, edit := "a reopen that leaves "+owed+", the control: a clean edit while the issue is closed", "Dispatch indexes each comment."
			if broken {
				name, edit = "a reopen that leaves "+owed+", a broken edit while the issue is closed", fault.Broken
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				unsettled := owed == "an edit not yet settled"
				tree := clonedSpecFormTree(t, specFormTreeTemplate, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentSocket: true, DocumentClock: clocktest.New(time.Now())}, nil)
				documents := testserver.DocumentServiceIn(t, tree.Deps.Docs)
				body := fault.Document(fault.Clean)
				if !unsettled {
					body += withdrawnDecision
				}
				issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, name, body)
				if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
					t.Fatal(err)
				}
				if !unsettled {
					apitest.AwaitIndexedAskBlock(t, tree.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
					apitest.RequireBlockAsk(t, tree.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
				}
				testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
				request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
				peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
				apitest.CloseIssueThroughPatch(t, tree.Handler, tree.Database, issue.Key)
				if !unsettled {
					if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
						t.Fatal(err)
					}
					testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
				}
				// The browser's edit arms its settlement on the fake clock of the tree's server, which no
				// wait moves until the explicit settlement after the edit or, for an edit not yet settled,
				// after the reopen: the reopen finds that edit unsettled.
				stored := apitest.StoredUpdateCount(t, tree.Database, issue.PrimaryArtifactID)
				peer.Edit(t, edited(edit))
				peer.Barrier(t)
				apitest.AwaitStoredUpdates(t, tree.Database, issue.PrimaryArtifactID, stored+1)
				if !unsettled {
					if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
						t.Fatal(err)
					}
					testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
				}
				if response := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("reopen %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
				}
				// The settlement that the reopen leaves owed waits on the fake clock of the tree's server,
				// which moves only in the awaitSettled below, so the request reads as the reopen left it.
				if state, named := testserver.ReadBlockAsk(t, tree.Handler, request).State, apitest.ReadCarriedAsk(t, tree.Handler, request).Approval.Version; state != "open" || named != 1 {
					t.Fatalf("after the reopen the request is %s at version %d, want open at version 1, the clean version that the reopen judged", state, named)
				}
				if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
					t.Fatal(err)
				}
				testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
				moved := testserver.ReadBlockAsk(t, tree.Handler, request)
				named := apitest.ReadCarriedAsk(t, tree.Handler, request).Approval.Version
				latest := apitest.ReadApproval(t, tree.Handler, issue.PrimaryArtifactID).Approval.LatestVersion
				if moved.State != "open" || moved.WaitingOn != "agent" || latest <= 1 || named != latest {
					t.Fatalf("after the owed settlement the request is %s, waiting on %s, at version %d of %d; want open, waiting on its agent, at the latest version",
						moved.State, moved.WaitingOn, named, latest)
				}
				if read := specFormReadAtVersion(t, tree, issue.PrimaryArtifactID, latest); read.RefusesApproval != broken {
					t.Fatalf("the read route says version %d refuses its approval: %t, want %t", latest, read.RefusesApproval, broken)
				}
				want := map[bool]int{true: http.StatusConflict, false: http.StatusCreated}[broken]
				if review := apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", ""); review.Code != want {
					t.Fatalf("alice approves version %d: status=%d body=%s, want %d", latest, review.Code, review.Body.String(), want)
				}
			})
		}
	}
}
