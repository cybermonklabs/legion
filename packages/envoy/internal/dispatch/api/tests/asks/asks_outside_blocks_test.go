//go:build testhooks

package asks_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

func TestAQuestionBlockPutBackInOtherWordsHasTheLinksOfANewOne(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session := apitest.OutsideSession("session-puts-it-back")
	named := apitest.CreateOutsideIssue(t, rig.handler, "BACK", "The issue that the words name", "Named.\n")
	reworded := apitest.OutsideAskBlock("way", "Does dispatch://"+named.Key+" come first?")
	links := func(t *testing.T, title string, write func(issue apitest.OutsideIssue)) []string {
		t.Helper()
		issue := apitest.CreateOutsideIssue(t, rig.handler, "BACK", title, "A spec.\n")
		write(issue)
		asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "open")
		if len(asks) != 1 || !strings.Contains(asks[0].Question, named.Key) {
			t.Fatalf("%s: the open asks are %s, want one that names %s", title, apitest.AsJSON(t, asks), named.Key)
		}
		var links []string
		for _, edge := range apitest.GraphEdges(t, rig.handler, url.Values{"to": {"dispatch://" + named.Key}}).Edges {
			if edge.Node.ID == asks[0].ID || strings.HasPrefix(edge.Node.Ref, "dispatch://"+issue.Key+"/") {
				links = append(links, edge.Kind+" from "+edge.Node.Kind)
			}
		}
		slices.Sort(links)
		return links
	}
	insert := func(issue apitest.OutsideIssue, block string) {
		session.Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", apitest.OutsideInsert(block), http.StatusOK)
		rig.Settle(t, issue.Spec)
	}

	fresh := links(t, "A new block", func(issue apitest.OutsideIssue) { insert(issue, reworded) })
	back := links(t, "A block put back", func(issue apitest.OutsideIssue) {
		insert(issue, apitest.OutsideAskBlock("way", "Which way?"))
		apitest.RemoveBlockAsABrowserDoes(t, rig.documents, issue.Spec, "way")
		rig.Settle(t, issue.Spec)
		peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
		peer.AppendParagraph(t, reworded)
		peer.Barrier(t)
		peer.CloseAndWait(t)
		rig.Settle(t, issue.Spec)
	})

	if len(fresh) == 0 || !slices.Equal(back, fresh) {
		t.Fatalf("the question put back in other words links to the issue by %q, want %q, as a new question does", back, fresh)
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

func TestAQuestionBlockAsksNobodyWhoDoesNotReadItsProject(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	rig := newOutsideRig(t)
	f := testserver.AccessFixture{Handler: rig.handler, Database: rig.database, Deps: rig.deps}
	for _, login := range []string{apitest.AccessOwner, outsider} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	key := f.Project(t, "VEILED")
	f.MakePrivate(t, "VEILED")
	send := func(what, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		answer := f.Send(t, method, path, body, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, what, answer, http.StatusOK)
		return answer
	}
	spec := apitest.DecodeBody[apitest.OutsideIssue](t, send("read the issue", http.MethodGet, "/api/v2/issues/"+key, nil)).Spec
	assign := func(login string) {
		t.Helper()
		send("assign the issue to "+login, http.MethodPatch, "/api/v2/issues/"+key, map[string]string{"assignee": login})
	}
	insert := func(markdown string) {
		t.Helper()
		send("edit the spec", http.MethodPost, "/api/v2/artifacts/"+spec+"/edits", apitest.OutsideInsert(markdown))
		rig.Settle(t, spec)
	}
	requireBlocks := func(when string, asked []string, reasons int) {
		t.Helper()
		page := apitest.DecodeBody[apitest.OutsideAskPage](t, send("list the asks", http.MethodGet, "/api/v2/issues/"+key+"/asks?limit=20&include=thread&state=open", nil))
		var blocks []string
		for _, ask := range page.Items {
			blocks = append(blocks, ask.BlockID)
		}
		slices.Sort(blocks)
		if !slices.Equal(blocks, asked) {
			t.Errorf("%s the blocks %q have an open ask, want %q", when, blocks, asked)
		}
		const reason = `ask block "late" asks nobody yet, because the person it would wait on can't read this project: assign the issue to somebody who can, then edit this document again`
		var marked int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from events where type = 'block.invalid' and issue_key = $1 and payload->>'block_id' = 'late' and payload->>'reason' = $2
		`, key, reason).Scan(&marked); err != nil {
			t.Fatalf("read the marks of the block: %v", err)
		}
		if marked != reasons {
			t.Errorf("%s the block says %d times why it asks nobody, want %d", when, marked, reasons)
		}
	}
	assign(apitest.AccessOwner)
	insert(apitest.OutsideAskBlock("early", "Which path?"))
	assign(outsider)
	insert(apitest.OutsideAskBlock("late", "Which transport?"))
	requireBlocks("with an assignee off the project's list", []string{"early"}, 1)
	insert("Typed elsewhere.\n")
	requireBlocks("after a save elsewhere", []string{"early"}, 1)
	assign(apitest.AccessOwner)
	insert("Typed once more.\n")
	requireBlocks("with an assignee on the list", []string{"early", "late"}, 1)
}

func TestAnAskWhoseBlockCannotBeReadStatesEachReasonOnceInTheGraph(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	const noQuestion, noLabel = `ask block "path" has an empty question`, `ask block "path" has an option without a label`
	issue := apitest.CreateOutsideIssue(t, rig.handler, "REASONS", "A block that a browser breaks", "A spec.\n\n"+apitest.OutsideAskBlock("path", "Which path?\n\n- Ship: Release it."))
	rig.Settle(t, issue.Spec)
	ask := apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"), "path").ID
	write := func(question, option string) func(*pmdoc.Node) error {
		return func(tree *pmdoc.Node) error {
			for _, block := range tree.Children {
				if block.ID() != "path" {
					continue
				}
				block.Children[0].Children = nil
				if question != "" {
					block.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: question}}
				}
				block.Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: option}}
				return nil
			}
			return errors.New("the document holds no block path")
		}
	}

	for _, step := range []struct {
		name   string
		change func(*pmdoc.Node) error
		want   []string
	}{
		{"the question taken out", write("", "Ship: Release it."), []string{"states " + noQuestion}},
		{"a save elsewhere", func(tree *pmdoc.Node) error {
			tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Typed elsewhere."}}})
			return nil
		}, []string{"states " + noQuestion}},
		{"the question back and the label taken out", write("Which path?", ": Release it."), []string{"states " + noQuestion, "states " + noLabel}},
		{"the label back", write("Which path?", "Ship: Release it."), []string{"states " + noQuestion, "states " + noLabel, "takes back " + noLabel}},
	} {
		peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
		peer.Edit(t, step.change)
		peer.Barrier(t)
		peer.CloseAndWait(t)
		rig.Settle(t, issue.Spec)

		rows, err := rig.database.Pool.Query(t.Context(), `
			select case when asserted then 'states ' else 'takes back ' end || to_id
			from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'invalid' order by seq
		`, ask)
		if err != nil {
			t.Fatalf("after %s read the reasons in the graph: %v", step.name, err)
		}
		reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("after %s read the reasons in the graph: %v", step.name, err)
		}
		if !slices.Equal(reasons, step.want) {
			t.Fatalf("after %s the graph has the reasons %q, want %q", step.name, reasons, step.want)
		}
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
			response := apitest.OutsideSession("session-asks-the-retired").Send(t, rig.handler, http.MethodPost, "/api/"+version+row.target, map[string]any{
				"question": "Why brown?", "anchor": map[string]any{"artifact": row.artifact, "quote": "brown"},
			})
			t.Run(version+" ask anchored in the retired "+row.artifact, func(t *testing.T) {
				apitest.RequireRefused(t, response, http.StatusConflict, "DOCUMENT_RETIRED")
			})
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

func TestAReopenedIssueShowsACopyOfAnEarlierWordingAsBeforeItsClose(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		method, member string
		path           func(key string) string
	}{
		{http.MethodPatch, "status", func(key string) string { return "/api/v2/issues/" + key }},
		{http.MethodPut, "state", apitest.IssueStatePath},
	} {
		t.Run(route.method, func(t *testing.T) {
			t.Parallel()
			rig := newOutsideRig(t)
			alice := apitest.OutsidePerson("alice")
			issue := apitest.CreateOutsideIssue(t, rig.handler, "EARLIER", "A copy of a reworded question", "A spec.\n\n"+apitest.OutsideAskBlock("way", "Which way?"))
			rig.Settle(t, issue.Spec)
			upload := apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "copy.md", "A copy.\n\n"+apitest.OutsideAskBlock("way", "Which way?")).Artifact
			copied := upload.ID
			rig.Settle(t, copied)
			alice.Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
				map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Which way?", "with": "Which way now?"}}}, http.StatusOK)
			rig.Settle(t, issue.Spec)
			source := apitest.RequireBlockAsk(t, rig.handler, issue.Key, issue.Spec, "way")
			directive := apitest.AskDirective(t, apitest.LiveTree(t, rig.documents, copied), "way")
			shown := func() string {
				t.Helper()
				if written := apitest.AskDirective(t, apitest.LiveTree(t, rig.documents, copied), "way"); written != directive || apitest.AskServerAttribute.MatchString(written) {
					t.Fatalf("the copy's block opens with %s, want %s with no state and no source", written, directive)
				}
				_, asks, _ := strings.Cut(apitest.AgentText(t, rig.handler, copied), "\nasks:\n")
				return asks
			}
			before := shown()
			if !strings.Contains(before, `copied_from="`+source+`"`) {
				t.Fatalf("the copy's questions read %s before the close, want the source %s named", before, source)
			}

			move := func(status string) {
				t.Helper()
				alice.Must(t, rig.handler, route.method, route.path(issue.Key), map[string]any{route.member: status}, http.StatusOK)
			}
			peer := apitest.ConnectBrowserPeer(t, rig.documents, copied)
			move("done")
			stored := apitest.StoredUpdateCount(t, rig.database, copied)
			peer.Edit(t, apitest.ReplaceFirstParagraph("A copy.", "A copy, edited while closed."))
			peer.Barrier(t)
			apitest.AwaitStoredUpdates(t, rig.database, copied, stored+1)
			rig.Settle(t, copied)
			if closed := shown(); strings.Contains(closed, "copied_from=") {
				t.Errorf("the copy's questions read %s while its issue is closed, want no closed question named as its source", closed)
			}
			move("todo")
			if after := shown(); after != before {
				t.Errorf("the copy's questions read %s once its issue opened again, want %s as before the close", after, before)
			}
			rig.Settle(t, copied)
			if after := shown(); after != before {
				t.Errorf("the copy's questions read %s once the reopen settled, want %s as before the close", after, before)
			}
			if own := apitest.FindBlockAsk(t, rig.handler, issue.Key, copied, "way"); own != "" {
				t.Errorf("the copy asks the question %s of its own after the reopen, want only its source %s", own, source)
			}
			ties := apitest.CurrentTies(t, rig.database, refs.BlockAddress(upload.RefKey, "way"), graphstore.TupleCopiedFrom)
			if len(ties) != 1 || ties[0].ToID != source {
				t.Errorf("the copy's block holds the sources %+v after the reopen, want %s alone", ties, source)
			}
		})
	}
}

func TestAReopenedIssueOpensItsRequestInTurnWithItsQuestions(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	alice, session := apitest.OutsidePerson("alice"), apitest.OutsideSession("session-asks")
	// Asks open again in the order of their ids, which are random. An issue shows the turn only
	// where the request's id stands between those of its questions, as in half of all issues.
	const issues = 20
	var issue apitest.OutsideIssue
	var request string
	var asks []string
	for tried := 0; request == "" || slices.Max(asks) == request || slices.Min(asks) == request; tried++ {
		if tried == issues {
			t.Fatalf("none of %d issues has its request between its questions", issues)
		}
		issue = apitest.CreateOutsideIssue(t, rig.handler, "TURN", fmt.Sprintf("A request between questions, %d", tried), "A spec.\n")
		request = apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), nil, http.StatusCreated)).Ask.ID
		asks = []string{request}
		for _, question := range []string{"Which way?", "Which day?", "Which crew?"} {
			asks = append(asks, apitest.DecodeBody[apitest.OutsideAsk](t, session.Must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
				map[string]any{"question": question}, http.StatusCreated)).ID)
		}
	}
	slices.Sort(asks)
	alice.Must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
	closed := len(outsideEventsOf(t, rig.handler, issue.Key))

	alice.Must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "todo"}, http.StatusOK)

	var opened []string
	for _, event := range outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key)[closed:], "ask.opened") {
		opened = append(opened, event.Payload.ID)
	}
	if !slices.Equal(opened, asks) {
		t.Errorf("the reopening opened %v, want %v: the request %s between the questions", opened, asks, request)
	}
}

func TestACloseEndsTheQuestionThatIsOpenInItsRowAlone(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	alice := apitest.OutsidePerson("alice")
	issue := apitest.CreateOutsideIssue(t, rig.handler, "SWEEP", "Closed with its rows and its graph at odds",
		"A spec.\n\n"+apitest.OutsideAskBlock("way", "Which way?")+"\n\n"+apitest.OutsideAskBlock("day", "Which day?"))
	rig.Settle(t, issue.Spec)
	asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all")
	answered, open := apitest.OutsideAskOfBlock(t, asks, "way").ID, apitest.OutsideAskOfBlock(t, asks, "day").ID
	alice.Must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+answered+"/state",
		map[string]any{"state": "answered", "text": "North.", "expected_edited_at": nil}, http.StatusOK)
	apitest.PutAsksAtOdds(t, rig.database, answered, open)
	before := len(outsideEventsOf(t, rig.handler, issue.Key))

	alice.Must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)

	if lines, want := outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)[before:]), []string{"ask.resolved day", "issue.closed"}; !slices.Equal(lines, want) {
		t.Errorf("the close appends %q, want %q: the question answered in its row keeps its answer", lines, want)
	}
}
