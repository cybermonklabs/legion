//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestRebuildingAClosedIssuesUnloadableDocumentShowsItsWithdrawnDecisionBlockResolved(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	apitest.RegisterTwoBuilds(t, f.Database)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Rebuilding a closed issue's document", "Context\n")
	uploaded := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "notes.md",
		"content": "Notes\n\n:::ask{#rebuilt-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n",
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.AwaitIndexedAskBlock(t, f.Handler, notes, "rebuilt-decision", "Ship it?")
	blockAsk := apitest.RequireBlockAsk(t, f.Handler, issue.Key, notes, "rebuilt-decision")
	open := `#rebuilt-decision urgency="med" multiple="false" state="open"`
	testserver.AwaitVersionText(t, f.Handler, notes, "the open decision in the latest version", apitest.Contains(open))
	testserver.AwaitSettled(t, f.Database, notes)

	testserver.MakeDocumentUnloadable(t, f, notes)

	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
	}
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, blockAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})

	rebuilt := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/rebuild", map[string]any{}, "alice")
	if rebuilt.Code != http.StatusOK {
		t.Fatalf("rebuild the notes: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}
	live := apitest.LiveTree(t, f.Documents, notes)
	if !strings.Contains(live, `#rebuilt-decision urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the rebuilt notes' live tree:\n%s\nwant the withdrawn ask block resolved", live)
	}
	if strings.Contains(live, open) {
		t.Fatalf("the rebuilt notes' live tree:\n%s\nshows the withdrawn ask block open on a closed issue", live)
	}
	apitest.RequireLiveText(t, f.Handler, notes, `#rebuilt-decision state="resolved"`)
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, blockAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})

	if reopened := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if got := testserver.ReadBlockAsk(t, f.Handler, blockAsk); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the reopen = %s %#v, want open with no record", blockAsk, got.State, got.Resolution)
	}
	requireLiveTree(t, f.Documents, notes, open)
	apitest.RequireLiveText(t, f.Handler, notes, `#rebuilt-decision state="open"`)
}

func TestRebuildingAClosedIssuesDocumentWritesTheAskAttributesAsTheFleetStands(t *testing.T) {
	t.Parallel()
	for _, twoBuilds := range []bool{false, true} {
		name := "a fleet of one build"
		if twoBuilds {
			name = "two builds serving"
		}
		t.Run(name, func(t *testing.T) {
			f := newRepairFixture(t)
			if twoBuilds {
				apitest.RegisterTwoBuilds(t, f.Database)
			}
			issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Rebuilding a closed issue's answered copy", apitest.CloseDecision)
			apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
			source := apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
			apitest.AnswerDecisionBlock(t, f.Handler, source, "alice", []string{"Yes"}, "Ship it this week.", nil)
			uploaded := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"actor": apitest.SessionActor(), "name": "notes.md",
				"content": "Notes\n\n:::ask{#rebuilt-decision urgency=\"med\" multiple=\"false\"}\nShip the notes?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
					strings.TrimPrefix(apitest.CloseDecision, "Context\n\n"),
			})
			if uploaded.Code != http.StatusCreated {
				t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			notes := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, uploaded).Artifact.ID
			apitest.AwaitIndexedAskBlock(t, f.Handler, notes, "rebuilt-decision", "Ship the notes?")
			own := apitest.RequireBlockAsk(t, f.Handler, issue.Key, notes, "rebuilt-decision")
			apitest.AwaitTextShows(t, f.Handler, notes, "the notes' copy of the answered decision", apitest.Contains(`copied_from="`+source+`"`), nil)
			testserver.AwaitSettled(t, f.Database, notes)

			testserver.MakeDocumentUnloadable(t, f, notes)
			if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
				t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
			}
			testserver.RequireWithdrawn(t, f.Handler, issue.Key, own, model.Actor{Kind: "user", ID: "alice", Proven: true})
			if rebuilt := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/rebuild", map[string]any{}, "alice"); rebuilt.Code != http.StatusOK {
				t.Fatalf("rebuild the notes: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
			}

			live := apitest.LiveTree(t, f.Documents, notes)
			ownRow, sourceRow := testserver.ReadBlockAsk(t, f.Handler, own), testserver.ReadBlockAsk(t, f.Handler, source)
			if !twoBuilds {
				requireAskAttributesInStep(t, live, "rebuilt-decision", ownRow, "", false)
				requireAskAttributesInStep(t, live, "close-decision", sourceRow, "dispatch://"+issue.Key+"/spec", false)
			} else {
				requireAskAttributesInStep(t, live, "rebuilt-decision", ownRow, "", true)
				requireAskAttributesInStep(t, live, "close-decision", sourceRow, "dispatch://"+issue.Key+"/spec", false)
			}
			if err := f.Documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the rebuilt notes: %v", err)
			}
			testserver.AwaitSettled(t, f.Database, notes)
			if !twoBuilds {
				_, version := testserver.DocumentTexts(t, f.Handler, notes)
				requireAskAttributesInStep(t, version, "rebuilt-decision", ownRow, "", false)
				requireAskAttributesInStep(t, version, "close-decision", sourceRow, "dispatch://"+issue.Key+"/spec", false)
			} else {
				requireAskAttributesInStep(t, apitest.LiveTree(t, f.Documents, notes), "close-decision", sourceRow, "dispatch://"+issue.Key+"/spec", true)
			}
			apitest.RequireLiveText(t, f.Handler, notes,
				`#rebuilt-decision state="resolved"`,
				`#close-decision state="answered" answered_by="alice"`,
			)
		})
	}
}

func requireAskAttributesInStep(t *testing.T, markdown, blockID string, ask model.Ask, copied string, words bool) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse the document:\n%s\n%v", markdown, err)
	}
	var block *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "ask" && node.ID() == blockID {
			block = node
		}
		return block == nil
	})
	if block == nil {
		t.Fatalf("the document holds no ask block %s:\n%s", blockID, markdown)
	}
	want := map[string]any{"state": ask.State}
	if ask.State == "answered" && ask.Answer != nil {
		want["answered_by"] = ask.Answer.User
		want["answered_at"] = asks.AnsweredAtValue(ask.Answer.At)
		if words {
			want["selected"] = ask.Answer.Selected
			if ask.Answer.Text != nil {
				want["answer"] = *ask.Answer.Text
			}
		}
	}
	if copied != "" {
		want["copied_from"] = ask.ID
		want["copied_from_document"] = copied
	}
	for _, name := range []string{"state", "answered_by", "answered_at", "selected", "answer", "copied_from", "copied_from_document"} {
		got, held := block.Attrs.Block[name]
		wanted, isWanted := want[name]
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(wanted)
		if held != isWanted || string(gotJSON) != string(wantJSON) {
			t.Errorf("ask block %s %s = %s (held %t), want %s (held %t), as its ask's row holds it", blockID, name, gotJSON, held, wantJSON, isWanted)
		}
	}
}
