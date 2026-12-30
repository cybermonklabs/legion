//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestNewQuestionBlocksOpenTheirAsksAfterTheVersionInTheDocumentsOrder(t *testing.T) {
	t.Parallel()
	const blocks = ":::ask{#zebra}\nFirst in the text?\n:::\n\nBetween.\n\n:::ask{#apple}\nSecond in the text?\n:::\n\n:::ask{#mango}\nThird in the text?\n:::\n"
	for _, write := range []struct {
		name string
		make func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue)
	}{
		{"typed in a browser", func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue) {
			peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
			peer.AppendParagraph(t, blocks)
			peer.Barrier(t)
			peer.CloseAndWait(t)
		}},
		{"uploaded", func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue) {
			apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "spec.md", "A spec.\n\n"+blocks)
		}},
		{"inserted by an edit", func(t *testing.T, rig outsideRig, issue apitest.OutsideIssue) {
			apitest.OutsideSession("session-inserts-blocks").Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", apitest.OutsideInsert(blocks), http.StatusOK)
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutsideRig(t)
			issue := apitest.CreateOutsideIssue(t, rig.handler, "ORDER", "The order of events", "A spec.\n")
			rig.Settle(t, issue.Spec)
			before := len(outsideEventsOf(t, rig.handler, issue.Key))

			write.make(t, rig, issue)
			rig.Settle(t, issue.Spec)

			lines := outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)[before:])
			if want := []string{"artifact.version", "ask.opened zebra", "ask.opened apple", "ask.opened mango"}; !slices.Equal(lines, want) {
				t.Fatalf("the events of the write = %q, want %q", lines, want)
			}
		})
	}
}

func TestAQuestionBlockBelongsToWhoeverWroteIt(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := apitest.OutsideSession("session-writes-the-first"), apitest.OutsideSession("session-writes-the-second")
	alice, settlement := apitest.OutsidePerson("alice").Actor(), apitest.OutsideActor{Kind: "system", ID: "document-settlement"}
	insert := func(t *testing.T, issue apitest.OutsideIssue, who apitest.OutsideCaller, markdown string) {
		t.Helper()
		who.Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", apitest.OutsideInsert(markdown), http.StatusOK)
	}
	for index, row := range []struct {
		name  string
		write func(t *testing.T, issue apitest.OutsideIssue)
		want  map[string]apitest.OutsideActor
	}{
		{"a browser types elsewhere after a session wrote it", func(t *testing.T, issue apitest.OutsideIssue) {
			peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
			insert(t, issue, first, apitest.OutsideAskBlock("written", "Which transport?"))
			peer.AppendParagraph(t, "Typed later.\n")
			peer.Barrier(t)
			peer.CloseAndWait(t)
		}, map[string]apitest.OutsideActor{"written": first.Actor()}},
		{"a session edits elsewhere after a browser typed it", func(t *testing.T, issue apitest.OutsideIssue) {
			peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
			peer.AppendParagraph(t, apitest.OutsideAskBlock("written", "Which transport?"))
			peer.Barrier(t)
			insert(t, issue, first, "Edited later.\n")
			peer.CloseAndWait(t)
		}, map[string]apitest.OutsideActor{"written": alice}},
		{"two sessions each wrote one", func(t *testing.T, issue apitest.OutsideIssue) {
			insert(t, issue, first, apitest.OutsideAskBlock("written", "Which transport?"))
			insert(t, issue, second, apitest.OutsideAskBlock("beside", "Which region?"))
		}, map[string]apitest.OutsideActor{"written": first.Actor(), "beside": second.Actor()}},
		{"two people typed at once, and Dispatch cannot tell which of them", func(t *testing.T, issue apitest.OutsideIssue) {
			one, other := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec), connectOutsideBrowser(t, rig, issue.Spec, "bob")
			one.AppendParagraph(t, "Alice typed.\n")
			one.Barrier(t)
			other.AppendParagraph(t, "Bob typed.\n")
			other.Barrier(t)
			one.AppendParagraph(t, apitest.OutsideAskBlock("written", "Which transport?"))
			one.Barrier(t)
			one.CloseAndWait(t)
			other.CloseAndWait(t)
		}, map[string]apitest.OutsideActor{"written": settlement}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := apitest.CreateOutsideIssue(t, rig.handler, "WRITER", fmt.Sprintf("Who wrote it %d", index), "A spec.\n")
			rig.Settle(t, issue.Spec)

			row.write(t, issue)
			rig.Settle(t, issue.Spec)

			asks, events := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"), outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "ask.opened")
			if len(asks) != len(row.want) || len(events) != len(row.want) {
				t.Fatalf("%d asks and %d ask.opened, want %d of each: %s", len(asks), len(events), len(row.want), apitest.AsJSON(t, asks))
			}
			for _, event := range events {
				if event.Actor != row.want[event.Payload.BlockID] {
					t.Errorf("ask.opened of %s is by %+v, want %+v", event.Payload.BlockID, event.Actor, row.want[event.Payload.BlockID])
				}
			}
			for block, writer := range row.want {
				ask, follows := apitest.OutsideAskOfBlock(t, asks, block), []string{}
				if writer.Kind == "session" {
					follows = append(follows, writer.ID)
				}
				if ask.Author != writer || !slices.Equal(ask.Followers(), follows) {
					t.Errorf("the ask of %s is by %+v and followed by %v, want by %+v and followed by %v", block, ask.Author, ask.Followers(), writer, follows)
				}
			}
		})
	}
}

func connectOutsideBrowser(t *testing.T, rig outsideRig, document, login string) *apitest.SyncedPeer {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
	if login != "alice" {
		peer.CloseAndWait(t)
		peer.Headers = http.Header{"X-Dispatch-User": {login}}
		peer.Connect(t)
	}
	return peer
}

func TestAQuestionBlockThatCannotBeAnAskKeepsItsReasonAndOpensOnceRepaired(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	const reason = `ask block "path" has an option without a label`
	spec := func(option string) string {
		return "A spec.\n\n" + apitest.OutsideAskBlock("path", "Which path?\n\n- Ship: Release it.\n- "+option)
	}
	issue := apitest.CreateOutsideIssue(t, rig.handler, "BROKEN", "A block with no label", spec(": No label."))
	requireOneReason := func(when string) {
		t.Helper()
		if asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
			t.Fatalf("%s a block with an option of no label has opened %s, want no ask", when, apitest.AsJSON(t, asks))
		}
		invalid := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "block.invalid")
		if len(invalid) != 1 || invalid[0].Payload.BlockID != "path" || invalid[0].Payload.Reason != reason {
			t.Fatalf("%s the block.invalid events are %+v, want one, of the block, with the reason %q", when, invalid, reason)
		}
	}
	rig.Settle(t, issue.Spec)
	requireOneReason("after its first settlement")
	peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
	peer.AppendParagraph(t, "Typed elsewhere.\n")
	peer.Barrier(t)
	peer.CloseAndWait(t)
	rig.Settle(t, issue.Spec)
	requireOneReason("after a save elsewhere")

	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "spec.md", spec("Hold: Wait."))
	rig.Settle(t, issue.Spec)
	asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all")
	if len(asks) != 1 || asks[0].State != "open" || asks[0].Question != "Which path?" ||
		apitest.AsJSON(t, asks[0].Options) != `[{"label":"Ship","description":"Release it."},{"label":"Hold","description":"Wait."}]` {
		t.Fatalf("the repaired block opened %s, want one open ask with both options", apitest.AsJSON(t, asks))
	}
}

func TestADocumentOpensQuestionBlocksPastTheLimitsOfARoutesAskAndSavesALaterEdit(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	var nine []string
	for index := range 9 {
		nine = append(nine, fmt.Sprintf("- Option %d: Number %d.", index+1, index+1))
	}
	long := strings.Repeat("w", 1000) + "?"
	issue := apitest.CreateOutsideIssue(t, rig.handler, "LIMITS", "Three question blocks", "A spec.\n\n"+
		apitest.OutsideAskBlock("nine", "Which of nine?\n\n"+strings.Join(nine, "\n"))+"\n"+
		apitest.OutsideAskBlock("equal", "Which of two?\n\n- Ship: Now.\n- Ship: Later.")+"\n"+
		apitest.OutsideAskBlock("long", long))
	rig.Settle(t, issue.Spec)

	requireThree := func(when string) {
		t.Helper()
		asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "open")
		if len(asks) != 3 {
			t.Fatalf("%s the document has the open asks %s, want three", when, apitest.AsJSON(t, asks))
		}
		for index, option := range apitest.OutsideAskOfBlock(t, asks, "nine").Options {
			if want := (apitest.OutsideOption{Label: fmt.Sprintf("Option %d", index+1), Description: fmt.Sprintf("Number %d.", index+1)}); option != want {
				t.Errorf("%s option %d of nine = %+v, want %+v", when, index+1, option, want)
			}
		}
		if options := apitest.OutsideAskOfBlock(t, asks, "nine").Options; len(options) != 9 {
			t.Errorf("%s the block of nine options asks with %d", when, len(options))
		}
		if options := apitest.AsJSON(t, apitest.OutsideAskOfBlock(t, asks, "equal").Options); options != `[{"label":"Ship","description":"Now."},{"label":"Ship","description":"Later."}]` {
			t.Errorf("%s the block of two equal labels asks with %s", when, options)
		}
		if question := apitest.OutsideAskOfBlock(t, asks, "long").Question; question != long {
			t.Errorf("%s the question of 1,001 characters has %d, want it whole", when, len(question))
		}
	}
	requireThree("once settled")

	versions := len(apitest.DocumentVersions(t, rig.handler, issue.Spec))
	peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
	peer.AppendParagraph(t, "A later edit.\n")
	peer.Barrier(t)
	peer.CloseAndWait(t)
	rig.Settle(t, issue.Spec)

	if after := len(apitest.DocumentVersions(t, rig.handler, issue.Spec)); after != versions+1 {
		t.Fatalf("the later edit left %d versions, want %d", after, versions+1)
	}
	if text := testserver.VersionMarkdown(t, rig.handler, issue.Spec, versions+1); !strings.HasSuffix(text, "\nA later edit.\n") {
		t.Fatalf("the new version ends %q, want the later edit", text[max(0, len(text)-80):])
	}
	requireThree("after a later edit")
}

func TestAPersonNamedInADocumentsQuestionOrAnApprovalsSummaryIsNotRecorded(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	apitest.SeedPeople(t, rig.database, apitest.MentionCarol)
	session := apitest.OutsideSession("session-names-carol")
	named := apitest.CreateOutsideIssue(t, rig.handler, "NAMES", "Carol is named", "A spec.\n\n"+
		apitest.OutsideAskBlock("named", "Can "+apitest.CarolLink+" check the rollout?\n\n- Yes: "+apitest.CarolLink+" can.\n- No: Later."))
	rig.Settle(t, named.Spec)
	block := apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, rig.handler, named.Key, "open"), "named")
	if block.Question != "Can @Carol check the rollout?" {
		t.Fatalf("the block's question = %q, want it to name carol", block.Question)
	}
	session.Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+named.Spec+"/edits",
		apitest.OutsideInsert(apitest.OutsideAskBlock("later", "Does "+apitest.CarolLink+" agree?")), http.StatusOK)
	rig.Settle(t, named.Spec)
	requested := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", named.Spec),
		map[string]any{"summary": "Carol, " + apitest.CarolLink + ", wrote the rollout."}, http.StatusCreated))
	if requested.Ask == nil || !strings.Contains(requested.Ask.Question, apitest.CarolLink) {
		t.Fatalf("the approval request answers %s, want a question that names carol", apitest.AsJSON(t, requested))
	}

	threads := func() []string {
		t.Helper()
		read := apitest.DecodeBody[struct {
			Items []struct {
				ThreadID string `json:"thread_id"`
			} `json:"items"`
		}](t, apitest.OutsidePerson(apitest.MentionCarol).Must(t, rig.handler, http.MethodGet, "/api/v2/me/threads?state=unread", nil, http.StatusOK))
		inbox := apitest.DecodeBody[struct {
			Counts struct {
				ThreadsUnread int `json:"threads_unread"`
			} `json:"counts"`
		}](t, apitest.OutsidePerson(apitest.MentionCarol).Must(t, rig.handler, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, http.StatusOK))
		ids := []string{}
		for _, item := range read.Items {
			ids = append(ids, item.ThreadID)
		}
		if inbox.Counts.ThreadsUnread != len(ids) {
			t.Fatalf("carol's Inbox counts %d unread threads and lists %v", inbox.Counts.ThreadsUnread, ids)
		}
		return ids
	}
	if listed := threads(); len(listed) != 0 {
		t.Fatalf("carol's Inbox lists %v, want nothing for being named in a document's question or an approval's summary", listed)
	}
	asked := apitest.DecodeBody[apitest.OutsideAsk](t, session.Must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+named.Key+"/asks",
		map[string]any{"question": "Can " + apitest.CarolLink + " check the rollout?"}, http.StatusCreated))
	if listed := threads(); !slices.Equal(listed, []string{asked.ID}) {
		t.Fatalf("carol's Inbox lists %v once a question on the issue names her, want that question %s alone", listed, asked.ID)
	}
}

func TestAnAskAnchoredInARetiredDocumentIsRefusedAndMarksNothing(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := apitest.CreateOutsideIssue(t, rig.handler, "RETIRED", "Ask on a retired document", "A spec.\n")
	notes := apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "notes.md", "The quick brown fox.\n").Artifact.ID
	design := testserver.CreateProjectDocument(t, rig.handler, "RETIRED", "Design notes", "The quick brown fox.\n")
	rig.Settle(t, notes)
	rig.Settle(t, design.ID)
	apitest.RetireTestDocument(t, rig.database, notes)
	apitest.RetireTestDocument(t, rig.database, design.ID)
	updates := func() [2]int {
		ofNotes, _, _ := apitest.DocumentMutationCounts(t, rig.database, notes)
		ofDesign, _, _ := apitest.DocumentMutationCounts(t, rig.database, design.ID)
		return [2]int{ofNotes, ofDesign}
	}
	events, stored := len(outsideEventsOf(t, rig.handler, issue.Key)), updates()

	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct{ target, artifact string }{
			{"/issues/" + issue.Key + "/asks", "notes-md"},
			{"/artifacts/" + design.ID + "/asks", design.Slug},
		} {
			requireAgreementRefusal(t, version+" ask anchored in the retired "+row.artifact,
				apitest.OutsideSession("session-asks-the-retired").Send(t, rig.handler, http.MethodPost, "/api/"+version+row.target, map[string]any{
					"question": "Why brown?", "anchor": map[string]any{"artifact": row.artifact, "quote": "brown"},
				}), http.StatusConflict, "DOCUMENT_RETIRED")
		}
	}

	if asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Errorf("the refused asks left %s on the issue, want none", apitest.AsJSON(t, asks))
	}
	if asks := apitest.OutsideRead[apitest.OutsideAskPage](t, rig.handler, "/api/v2/artifacts/"+design.ID+"/asks?state=all"); asks.Total != 0 {
		t.Errorf("the refused asks left %s on the document, want none", apitest.AsJSON(t, asks))
	}
	if after := len(outsideEventsOf(t, rig.handler, issue.Key)); after != events {
		t.Errorf("the refused asks appended %d events, want none", after-events)
	}
	if after := updates(); after != stored {
		t.Errorf("the refused asks took the stored updates of the retired documents from %v to %v, want none added: a mark is one", stored, after)
	}
	for _, document := range []string{notes, design.ID} {
		if versions := len(apitest.DocumentVersions(t, rig.handler, document)); versions != 1 {
			t.Errorf("the refused asks left the retired document %s at %d versions, want 1", document, versions)
		}
	}
}
