//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type openAPIDocuments map[string]map[string]any

func readOpenAPIDocuments(t *testing.T) openAPIDocuments {
	t.Helper()
	files, err := apptest.RenderedOpenAPI()
	if err != nil {
		t.Fatalf("render the OpenAPI documents: %v", err)
	}
	roots := map[string]string{
		api.OpenAPIDocumentPath:         core.VersionPrefix(core.ApiV1ForTest),
		api.OpenAPIV2DocumentPath:       core.VersionPrefix(core.ApiV2ForTest),
		api.OpenAPIInternalDocumentPath: core.InternalPrefix,
	}
	documents := openAPIDocuments{}
	for _, file := range files {
		root, described := roots[file.Path]
		if !described {
			continue
		}
		var document map[string]any
		if err := json.Unmarshal(file.Bytes, &document); err != nil {
			t.Fatalf("read the emitted %s: %v", file.Path, err)
		}
		documents[root] = document
	}
	return documents
}

func (d openAPIDocuments) of(t *testing.T, pattern string) map[string]any {
	t.Helper()
	for root, document := range d {
		if strings.HasPrefix(pattern, root+"/") {
			return document
		}
	}
	t.Fatalf("no OpenAPI document describes %s", pattern)
	return nil
}

// Every route class the dashboard reads stored text from carries that text's display tree beside
// it when, and only when, the request holds `Dispatch-Trees: 1`, and the tree is the one
// pmdoc.ReadForDisplay makes of exactly that text, and the document the route table emits
// declares that tree where the answer carries it. The routes covered here are the issue's
// comment list and one comment's thread, the issue's ask list and one ask, the answer of an ask
// the issue's Decisions read lists, the issue's message list, the issue's event log, the whole
// event log (GET /api/v1/events/log) and its /api/v2 page (GET /api/v2/events), a document's
// text, the caller's own answers, the caller's own replies (each row's subject line),
// a project's architecture, one node's references and the excerpt of each of its backlinks; the
// search snippet, whose tree is cut and marked rather than read whole, has its own test below.
func TestEveryReadCarriesItsDisplayTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const (
		commentBody  = "Please check **this** before the deploy."
		messageBody  = "The *staging* run is green."
		askQuestion  = "Ship the ~~draft~~ **release** today?"
		optionLabel  = "Yes, `ship it`"
		answerText   = "Shipping **now**."
		documentText = "# Spec\n\nThe **plan** is written here.\n"
	)
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "Display trees", documentText)

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": commentBody}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID

	message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": messageBody, "target": "session:s1", "delivery": "btw"}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := apitest.DecodeBody[model.Message](t, message).ID

	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": askQuestion,
		"options":  []map[string]string{{"label": optionLabel}},
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, ask).ID
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{optionLabel}, "text": answerText}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": commentBody, "reply_to": commentID,
	})

	documents := readOpenAPIDocuments(t)
	for _, test := range []struct{ name, pattern, target, textPath, treePath string }{
		{"the issue's comment list", "/api/v1/issues/{key}/comments",
			"/api/v1/issues/" + issue.Key + "/comments", "0.body", "0.body_tree"},
		{"the issue's comment thread page", "/api/v1/issues/{key}/comments",
			"/api/v1/issues/" + issue.Key + "/comments?order=activity", "threads.0.comment.body", "threads.0.comment.body_tree"},
		{"one comment's thread", "/api/v1/comments/{id}",
			"/api/v1/comments/" + commentID, "comment.body", "comment.body_tree"},
		{"the issue's message list", "/api/v1/issues/{key}/messages",
			"/api/v1/issues/" + issue.Key + "/messages", "0.message.body", "0.message.body_tree"},
		{"the issue's message thread page", "/api/v1/issues/{key}/messages",
			"/api/v1/issues/" + issue.Key + "/messages?order=activity", "threads.0.message.body", "threads.0.message.body_tree"},
		{"one message's thread", "/api/v1/messages/{id}",
			"/api/v1/messages/" + messageID, "message.body", "message.body_tree"},
		{"the issue's ask list", "/api/v1/issues/{key}/asks",
			"/api/v1/issues/" + issue.Key + "/asks", "0.question", "0.question_tree"},
		{"the issue's ask thread page", "/api/v1/issues/{key}/asks",
			"/api/v1/issues/" + issue.Key + "/asks?order=activity", "threads.0.question", "threads.0.question_tree"},
		{"an ask option in the list", "/api/v1/issues/{key}/asks",
			"/api/v1/issues/" + issue.Key + "/asks", "0.options.0.label", "0.options.0.label_tree"},
		{"one ask", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "ask.question", "ask.question_tree"},
		{"one ask's answer", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "ask.answer.text", "ask.answer.text_tree"},
		{"the caller's answer history", "/api/v1/me/answers",
			"/api/v1/me/answers", "rows.0.question", "rows.0.question_tree"},
		{"a thread row's subject", "/api/v1/me/replies",
			"/api/v1/me/replies", "rows.0.subject", "rows.0.subject_tree"},
		{"a document's text", "/api/v1/artifacts/{id}/text",
			"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text", "markdown", "markdown_tree"},
		{"a project's architecture", "/api/v1/projects/{key}/architecture", "", "", "components.0.prose_tree"},
		{"a node's own text", "/api/v1/references", "", "", "node.text_tree"},
		{"the text a reference pinned", "/api/v1/references", "", "", "node.pin.text_tree"},
		{"a backlink's excerpt", "/api/v1/references",
			"/api/v1/references?to=dispatch://" + issue.Key + "/comment/" + commentID + "&kind=replies_to",
			"edges.0.excerpt.text", "edges.0.excerpt.text_tree"},
		{"a decision's text", "/api/v2/issues/{key}/decisions", "", "", "items.0.text_tree"},
		{"an answered ask's entry in the Decisions read", "/api/v1/issues/{key}/decisions",
			"/api/v1/issues/" + issue.Key + "/decisions", "entries.0.answer", "entries.0.answer_tree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.target != "" {
				apitest.RequireDisplayTree(t, handler, test.target, test.textPath, test.treePath)
			}
			apitest.RequireTreeInAnswerSchema(t, documents.of(t, test.pattern), test.pattern, test.treePath)
		})
	}

	for _, log := range []struct {
		name, target string
		paged        bool
	}{
		{"the issue's event log", "/api/v1/issues/" + issue.Key + "/events", false},
		{"the whole event log", "/api/v1/events/log", false},
		{"the whole event log's /api/v2 page", "/api/v2/events?limit=100", true},
	} {
		t.Run(log.name, func(t *testing.T) {
			bare := apitest.TreesRequest(t, handler, log.target, false)
			if strings.Contains(bare.Body.String(), `"trees"`) {
				t.Errorf("GET %s without the header carries trees: %s", log.target, bare.Body.String())
			}
			type event struct {
				Type    string                     `json:"type"`
				Payload json.RawMessage            `json:"payload"`
				Trees   map[string]json.RawMessage `json:"trees"`
			}
			var events []event
			answer := apitest.TreesRequest(t, handler, log.target, true)
			if answer.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", log.target, answer.Code, answer.Body.String())
			}
			if log.paged {
				var page struct {
					Items []event `json:"items"`
				}
				if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil {
					t.Fatalf("decode %s: %v", log.target, err)
				}
				events = page.Items
			} else if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
				t.Fatalf("decode %s: %v", log.target, err)
			}
			commentTree, messageTree := pmdoc.DisplayJSONWithout(commentBody, pmdoc.DisplayLatest, nil), pmdoc.DisplayJSONWithout(messageBody, pmdoc.DisplayLatest, nil)
			seen := map[string]bool{}
			for _, event := range events {
				if event.Type == "comment.created" {
					var payload struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatalf("decode a comment.created payload %s: %v", event.Payload, err)
					}
					name, tree := "comment.created", commentTree
					if payload.ID == messageID {
						name, tree = "the message's comment.created", messageTree
					}
					seen[name] = true
					if !bytes.Equal(event.Trees["payload.body"], tree) {
						t.Errorf("%s trees[payload.body] = %s, want %s", name, event.Trees["payload.body"], tree)
					}
				}
				if event.Type == "ask.opened" || event.Type == "ask.answered" {
					if !bytes.Equal(event.Trees["payload.question"], pmdoc.DisplayJSONWithout(askQuestion, pmdoc.DisplayLatest, nil)) {
						t.Errorf("%s trees[payload.question] = %s", event.Type, event.Trees["payload.question"])
					}
					if !bytes.Equal(event.Trees["payload.options.0.label"], pmdoc.DisplayJSONWithout(optionLabel, pmdoc.DisplayLatest, nil)) {
						t.Errorf("%s trees[payload.options.0.label] = %s", event.Type, event.Trees["payload.options.0.label"])
					}
					seen[event.Type] = true
				}
				if event.Type == "ask.answered" {
					if want := pmdoc.DisplayJSONWithout(answerText, pmdoc.DisplayLatest, nil); !bytes.Equal(event.Trees["payload.answer.text"], want) {
						t.Errorf("ask.answered trees[payload.answer.text] = %s, want %s", event.Trees["payload.answer.text"], want)
					}
				}
			}
			for _, kind := range []string{"comment.created", "the message's comment.created", "ask.opened", "ask.answered"} {
				if !seen[kind] {
					t.Errorf("%s carried no %s", log.target, kind)
				}
			}
		})
	}
}

// A comment that replies to an ask carries that ask's question in its event (ask_question), which
// the Activity line "replied to …" draws, so the event log carries the question's tree beside the
// body's, under the header alone: a question is a stored text of any length, which no page
// parses. The live frame reads the payload the write built rather than the one the database
// stored, and answers the same key.
func TestACommentEventCarriesTheTreeOfTheQuestionItReplies(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const (
		question = "Ship the **release** on [Friday](https://example.com/friday)?"
		reply    = "Friday *works*."
	)
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "Reply trees", "A spec")
	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}},
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, ask).ID
	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": reply, "ask_id": askID}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the ask: status=%d body=%s", replied.Code, replied.Body.String())
	}

	target := "/api/v1/issues/" + issue.Key + "/events"
	if bare := apitest.TreesRequest(t, handler, target, false); strings.Contains(bare.Body.String(), `"trees"`) {
		t.Errorf("GET %s without the header carries trees: %s", target, bare.Body.String())
	}
	var events []struct {
		Type    string `json:"type"`
		Payload struct {
			AskQuestion string `json:"ask_question"`
		} `json:"payload"`
		Trees map[string]json.RawMessage `json:"trees"`
	}
	if err := json.Unmarshal(apitest.TreesRequest(t, handler, target, true).Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Type != "comment.created" {
			continue
		}
		found = true
		if event.Payload.AskQuestion != question {
			t.Fatalf("comment.created ask_question = %q, want the ask's question", event.Payload.AskQuestion)
		}
		if want := pmdoc.DisplayJSONWithout(question, pmdoc.DisplayLatest, nil); !bytes.Equal(event.Trees["payload.ask_question"], want) {
			t.Errorf("comment.created trees[payload.ask_question] = %s, want %s", event.Trees["payload.ask_question"], want)
		}
		if want := pmdoc.DisplayJSONWithout(reply, pmdoc.DisplayLatest, nil); !bytes.Equal(event.Trees["payload.body"], want) {
			t.Errorf("comment.created trees[payload.body] = %s, want %s", event.Trees["payload.body"], want)
		}
	}
	if !found {
		t.Fatalf("the event log carried no comment.created: %+v", events)
	}

	frame := core.EventDisplayTreesForTest(model.Event{Type: "comment.created", Payload: model.CommentEventPayload{
		Comment: model.Comment{Body: reply}, AskQuestion: question,
	}})
	if want := pmdoc.DisplayJSONWithout(question, pmdoc.DisplayLatest, nil); !bytes.Equal(frame["payload.ask_question"], want) {
		t.Errorf("a live frame's trees[payload.ask_question] = %s, want %s", frame["payload.ask_question"], want)
	}
}

func TestAnEventCarriesTheTreeOfEachTextItsPayloadHolds(t *testing.T) {
	t.Parallel()
	reason := "The **rollback** step is missing." + apitest.AgentFooter
	quoted := "\uFEFF_a_ b" + apitest.AgentFooter
	const item = "/11111111-1111-4111-8111-111111111111#b1"
	paragraph := func(content string) json.RawMessage {
		return json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[` + content + `]}]}`)
	}
	const (
		footer   = `{"type":"html","attrs":{"value":"\u003c!-- legion: {\"session\":\"s\",\"phase\":\"p\"} --\u003e"}}`
		emphasis = `{"type":"text","text":"a","marks":[{"type":"emphasis","attrs":{"marker":"*"}}]},{"type":"text","text":" b "}`
		rollback = `{"type":"text","text":"The "},{"type":"text","text":"rollback","marks":[{"type":"strong","attrs":{"marker":"*"}}]},{"type":"text","text":" step is missing. "}`
	)
	reasonTree, reasonBodyTree := paragraph(rollback+","+footer), paragraph(rollback)
	replyTree := paragraph(emphasis)
	pieceTree := paragraph(`{"type":"text","text":"` + "\uFEFF" + `_a_ b "}`)
	quotedTree := paragraph(emphasis + "," + footer)
	review := model.ArtifactReviewEventPayload{Reason: &reason}
	issue := model.IssueEventPayload{Issue: model.Issue{Components: model.IssueComponents{Mode: "none", Reason: &reason}}}
	moved := model.IssueEventPayload{Reason: &quoted}
	for _, event := range []struct {
		what, kind string
		payload    any
		want       map[string]json.RawMessage
	}{
		{"an approval", "artifact.approved", review, map[string]json.RawMessage{"payload.reason": reasonTree}},
		{"a request for changes", "artifact.changes_requested", review, map[string]json.RawMessage{"payload.reason": reasonTree}},
		{"a rename of a reviewed document", "artifact.renamed",
			map[string]any{"artifact": model.Artifact{Approval: &model.ArtifactApproval{State: "approved", Reason: &reason}}},
			map[string]json.RawMessage{"payload.artifact.approval.reason": reasonTree}},
		{"a new issue", "issue.created", issue, map[string]json.RawMessage{"payload.components.reason": reasonTree}},
		{"a changed issue", "issue.updated", issue, map[string]json.RawMessage{"payload.components.reason": reasonTree}},
		{"a closed issue", "issue.closed", issue, map[string]json.RawMessage{"payload.components.reason": reasonTree}},
		{"a recorded plan", model.PlanRecordedEventType,
			model.PlanRecordedEventPayload{PlanRecord: model.PlanRecord{Tasks: []model.PlanTask{
				{ID: "default"}, {Text: reason, RolePrompt: &reason}, {Text: quoted, RolePrompt: &reason},
			}}},
			map[string]json.RawMessage{
				"payload.tasks.1.text": reasonTree, "payload.tasks.1.role_prompt": reasonTree,
				"payload.tasks.2.text": quotedTree, "payload.tasks.2.role_prompt": reasonTree,
			}},
		{"a write of requirements, checks and moved posts", model.NodeChangedEventType,
			model.NodeChangedEventPayload{Nodes: []model.ChangedNode{
				{Kind: "requirement", Text: reason}, {Kind: "check"},
				{Kind: "check", Text: quoted, Fields: map[string]string{"negative_control": reason}},
				{Kind: "ask", Text: reason}, {Kind: "comment", Text: reason},
			}},
			map[string]json.RawMessage{
				"payload.nodes.0.text": reasonTree, "payload.nodes.2.text": quotedTree,
				"payload.nodes.3.text": reasonTree, "payload.nodes.4.text": reasonBodyTree,
			}},
		{"an issue moved with a reason", "issue.updated", moved, map[string]json.RawMessage{"payload.reason": replyTree}},
		{"an issue closed with a reason", "issue.closed", moved, map[string]json.RawMessage{"payload.reason": replyTree}},
		{"a released claim", "issue.released", model.IssueClaimEventPayload{Reason: "closed"}, nil},
		{"a reply to a whole message", "message.answered", model.MessageEventPayload{ReplyBody: quoted},
			map[string]json.RawMessage{"payload.reply_body": replyTree}},
		{"a reply to one block of a message", "message.answered",
			model.MessageEventPayload{
				Message:   model.Message{ReplyBlock: &model.ReplyBlock{Node: "message" + item, Text: quoted}},
				ReplyBody: quoted,
			},
			map[string]json.RawMessage{
				"payload.reply_body":       pieceTree,
				"payload.reply_block.text": pieceTree,
			}},
		{"a reply to one block of a comment", "comment.created",
			model.CommentEventPayload{Comment: model.Comment{ReplyBlock: &model.ReplyBlock{Node: "comment" + item, Text: quoted}}},
			map[string]json.RawMessage{"payload.reply_block.text": pieceTree}},
		{"a comment on one block of an ask", "comment.edited",
			model.CommentEventPayload{Comment: model.Comment{ReplyBlock: &model.ReplyBlock{Node: "ask" + item, Text: quoted}}},
			map[string]json.RawMessage{"payload.reply_block.text": quotedTree}},
		{"an answer that chose labels", "ask.answered",
			model.AskAnsweredEventPayload{AskEventPayload: model.AskEventPayload{Ask: model.Ask{
				Answer: &model.AskAnswer{Selected: []string{"Yes, `keep it`", "", "**No**"}},
			}}},
			map[string]json.RawMessage{
				"payload.answer.selected.0": paragraph(`{"type":"text","text":"Yes, "},{"type":"text","text":"keep it","marks":[{"type":"inlineCode"}]}`),
				"payload.answer.selected.2": paragraph(`{"type":"text","text":"No","marks":[{"type":"strong","attrs":{"marker":"*"}}]}`),
			}},
	} {
		trees := core.EventDisplayTreesForTest(model.Event{Type: event.kind, Payload: event.payload})
		if !maps.EqualFunc(trees, event.want, func(got, want json.RawMessage) bool { return bytes.Equal(got, want) }) {
			t.Errorf("%s (%s) carries the trees\n\t%s\nwant\n\t%s", event.what, event.kind, trees, event.want)
		}
	}
}

// A handoff's card draws each string of its body through the renderer: every top-level field
// that holds one, and each entry of a `proof` list that is one (handoffFields). So a read of one
// handoff with its body carries, under the header alone, the tree of each such string keyed by
// its JSON Pointer into the body (`/summary`, `/proof/0`), each the tree pmdoc.DisplayJSONWithout makes
// of exactly that string, and no tree of a value the card draws as JSON - a number, a boolean, an
// object, a proof entry that is an object - or of an empty string. A field named `proof.0` and
// the first proof entry each keep their own tree under their own pointer, and a field whose name
// holds a `/` or a `~` is keyed with them escaped (`~1`, `~0`). A body that is no JSON object,
// which only a row written before the API refused one can hold, is drawn whole, and its tree
// stands under the root's pointer "". Every route that answers a body answers the trees - the
// read of one handoff, the latest of a phase, and each entry of the bodies of an issue's
// handoffs - and the document declares them.
func TestAHandoffReadCarriesTheTreeOfEachTextItsCardDraws(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "Handoff trees", "A spec")
	const (
		summary = "Shipped the **parser**."
		notes   = "See [the run](https://example.com/run)."
		first   = "`go test ./...` passes."
		third   = "The *second* proof."
		legacy  = "A legacy **plain** handoff."
		dotted  = "A field *named* like an entry."
		entry   = "The **only** proof entry."
		escaped = "A field whose name holds a _slash_ and a tilde."
	)
	body, err := json.Marshal(map[string]any{
		"summary": summary, "notes": notes, "count": 3, "done": true, "blank": "",
		"detail": map[string]string{"step": "parse"},
		"proof":  []any{first, map[string]string{"command": "go test"}, third},
	})
	if err != nil {
		t.Fatalf("encode the handoff body: %v", err)
	}
	written := apitest.RecordedHandoff(t, handler, issue.Key, "implement", string(body))
	colliding, err := json.Marshal(map[string]any{"proof.0": dotted, "proof": []string{entry}, "a/b~c": escaped})
	if err != nil {
		t.Fatalf("encode the handoff body whose keys would collide as dotted paths: %v", err)
	}
	pointed := apitest.RecordedHandoff(t, handler, issue.Key, "review", string(colliding))
	var legacyID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into handoffs (issue_key, phase, version, body, author) values ($1, 'plan', 1, $2, $3::jsonb)
		returning id::text
	`, issue.Key, legacy, `{"kind":"session","id":"s1"}`).Scan(&legacyID); err != nil {
		t.Fatalf("seed a handoff whose body is no JSON object: %v", err)
	}

	trees := func(text string) json.RawMessage {
		return apitest.SameShape(t, pmdoc.DisplayJSONWithout(text, pmdoc.DisplayLatest, nil))
	}
	documents := readOpenAPIDocuments(t)
	byID := map[string]json.RawMessage{
		"/summary": trees(summary), "/notes": trees(notes), "/proof/0": trees(first), "/proof/2": trees(third),
	}
	pointedTrees := map[string]json.RawMessage{"/proof.0": trees(dotted), "/proof/0": trees(entry), "/a~1b~0c": trees(escaped)}
	legacyTrees := map[string]json.RawMessage{"": trees(legacy)}
	bodies := "/api/v1/issues/" + issue.Key + "/handoffs/bodies?ids=" + written.ID + "," + pointed.ID + "," + legacyID
	for _, read := range []struct {
		name, pattern, target string
		trees                 string
		want                  map[string]json.RawMessage
	}{
		{"a handoff by id", "/api/v2/handoffs/{id}", "/api/v2/handoffs/" + written.ID, "field_trees", byID},
		{"a phase's latest handoff", "/api/v1/issues/{key}/handoffs/{phase}/latest",
			"/api/v1/issues/" + issue.Key + "/handoffs/implement/latest", "field_trees", byID},
		{"a field named like a proof entry, and one whose name holds a slash and a tilde", "/api/v2/handoffs/{id}",
			"/api/v2/handoffs/" + pointed.ID, "field_trees", pointedTrees},
		{"a body that is no JSON object", "/api/v2/handoffs/{id}", "/api/v2/handoffs/" + legacyID, "field_trees", legacyTrees},
		{"the bodies of an issue's handoffs", "/api/v1/issues/{key}/handoffs/bodies", bodies, "bodies.0.field_trees", byID},
		{"the bodies of an issue's handoffs, a field named like a proof entry", "/api/v1/issues/{key}/handoffs/bodies",
			bodies, "bodies.1.field_trees", pointedTrees},
		{"the bodies of an issue's handoffs, a body that is no JSON object", "/api/v1/issues/{key}/handoffs/bodies",
			bodies, "bodies.2.field_trees", legacyTrees},
	} {
		t.Run(read.name, func(t *testing.T) {
			if bare := apitest.TreesRequest(t, handler, read.target, false); strings.Contains(bare.Body.String(), "field_trees") {
				t.Errorf("GET %s without the header carries field trees: %s", read.target, bare.Body.String())
			}
			raw, held := apitest.ValueAt(t, apitest.TreesRequest(t, handler, read.target, true), read.trees)
			if !held {
				t.Fatalf("GET %s with the header carries no %s", read.target, read.trees)
			}
			var answer map[string]json.RawMessage
			if err := json.Unmarshal(raw, &answer); err != nil {
				t.Fatalf("decode %s of GET %s: %v", read.trees, read.target, err)
			}
			got := make(map[string]json.RawMessage, len(answer))
			for path, tree := range answer {
				got[path] = apitest.SameShape(t, tree)
			}
			if !reflect.DeepEqual(got, read.want) {
				t.Errorf("GET %s %s =\n\t%s\nwant the tree of each string the card draws\n\t%s", read.target, read.trees, got, read.want)
			}
			apitest.RequireTreeInAnswerSchema(t, documents.of(t, read.pattern), read.pattern, read.trees+".summary")
		})
	}
}

// A display tree stands on the shape a read answers and never on the row the whole deployment
// shares, because an event payload carries that row (the spec's R6: the trees "are not part of
// the message-bus schemas"). A document's approval is the case that was got wrong: the
// `artifact.created` payload is the document row itself (docs.ArtifactCreatedEventPayload), so a
// `reason_tree` on model.ArtifactApproval would be a response field published on the bus. Here
// one document is reviewed, its read answers the tree of the reason, and the payload of its own
// creation - and of every other event of its issue - carries none.
func TestAnArtifactPayloadCarriesNoApprovalTreeThoughItsReadDoes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const reason = "The **rollback** step is missing."
	issue := apitest.CreateInteractionIssue(t, handler, "PAYL", "Payload trees", "# Spec\n\nThe plan.\n")
	document := testserver.UploadIssueDocument(t, handler, issue.Key, "Rollout plan.md", "# Rollout\n\nFirst.\n")
	review := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/reviews",
		map[string]any{"state": "changes_requested", "reason": reason}, "alice")
	if review.Code != http.StatusCreated && review.Code != http.StatusOK {
		t.Fatalf("request changes: status=%d body=%s", review.Code, review.Body.String())
	}

	apitest.RequireDisplayTree(t, handler, "/api/v2/artifacts/"+document.ID,
		"approval.reason", "approval.reason_tree")

	target := "/api/v1/issues/" + issue.Key + "/events"
	var events []struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(apitest.TreesRequest(t, handler, target, true).Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	carried := false
	for _, event := range events {
		payload := string(event.Payload)
		if event.Type == "artifact.created" && strings.Contains(payload, document.ID) {
			carried = true
		}
		if strings.Contains(payload, "_tree") {
			t.Errorf("the %s payload carries a display tree: %s", event.Type, payload)
		}
	}
	if !carried {
		t.Error("the issue's event log carried no artifact.created of the reviewed document, whose payload is its row")
	}
}

// Every answer says its body depends on the trees header and on the encoding the caller takes, so
// no cache between a browser and Dispatch hands a reader with trees an answer written for a reader
// without them, or a caller that takes no gzip one that was compressed.
func TestEveryAnswerVariesOnTheTreesHeaderAndTheEncoding(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "VARY", "Vary", "A spec")
	for _, target := range []string{"/api/v1/issues/" + issue.Key, "/api/v1/issues/" + issue.Key + "/comments", "/api/v2/projects"} {
		response := apitest.TreesRequest(t, handler, target, false)
		got := slices.Sorted(slices.Values(response.Header().Values("Vary")))
		if !slices.Equal(got, []string{"Accept-Encoding", "Authorization", "Cookie", "Dispatch-Trees", "X-Dispatch-User", "X-Goog-IAP-JWT-Assertion"}) {
			t.Errorf("GET %s: Vary = %v, want Dispatch-Trees, Accept-Encoding and credential headers", target, got)
		}
	}
}

// A search hit's snippet carries the tree of the headline itself, balanced as the cut left it and
// with the match marked, and carries it only under the header.
func TestASearchHitCarriesTheTreeOfItsSnippet(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateInteractionIssue(t, handler, "SNIP", "Astrolabe", "The **astrolabe** measures altitude.")
	const target = "/api/v1/search?q=astrolabe"

	var bare displaymodel.SearchResponse
	if err := json.Unmarshal(apitest.TreesRequest(t, handler, target, false).Body.Bytes(), &bare); err != nil {
		t.Fatalf("decode the search answer: %v", err)
	}
	if len(bare.Results) == 0 {
		t.Fatalf("the search found nothing: %s", apitest.TreesRequest(t, handler, target, false).Body.String())
	}
	for _, result := range bare.Results {
		if result.SnippetTree != nil {
			t.Errorf("a hit carries snippet_tree without the header: %s", result.SnippetTree)
		}
	}

	var marked displaymodel.SearchResponse
	if err := json.Unmarshal(apitest.TreesRequest(t, handler, target, true).Body.Bytes(), &marked); err != nil {
		t.Fatalf("decode the search answer: %v", err)
	}
	for _, result := range marked.Results {
		if result.SnippetTree == nil {
			t.Fatalf("hit %s carries no snippet_tree", result.ID)
		}
		highlighted := strings.Join(apitest.HighlightedText(t, json.RawMessage(result.SnippetTree)), " ")
		if !strings.Contains(strings.ToLower(highlighted), "astrolabe") {
			t.Errorf("hit %s highlights %q, want the matched word", result.ID, highlighted)
		}
		if strings.Contains(apitest.TreeText(t, json.RawMessage(result.SnippetTree)), apitest.MarkStart) {
			t.Errorf("hit %s keeps a sentinel in its tree: %s", result.ID, result.SnippetTree)
		}
	}
}

func commentsToFill() []model.Comment {
	comments := make([]model.Comment, 64)
	for index := range comments {
		number := strconv.Itoa(index)
		comments[index] = model.Comment{
			ID:   "comment-" + number,
			Body: "Comment **" + number + "** of the list.\n\n- an item\n\n> a quoted line\n",
		}
	}
	return comments
}

func builtShapedComments(comments []model.Comment, trees bool) []displaymodel.ShapedComment {
	reader := texttrees.Built(trees)
	reads := texttrees.ShapedComments(comments, reader)
	reader.Resolve()
	return reads
}

// The parallel reading answers exactly what reading each text where it stands answered: the same
// trees, each against its own row, in the order the rows came in.
func TestTheParallelFillAnswersTheTreeOfEveryRowInOrder(t *testing.T) {
	t.Parallel()
	comments := commentsToFill()
	reads := builtShapedComments(comments, true)
	if len(reads) != len(comments) {
		t.Fatalf("the read list holds %d rows, want %d", len(reads), len(comments))
	}
	for index, read := range reads {
		if read.ID != comments[index].ID {
			t.Fatalf("row %d is %s, want %s", index, read.ID, comments[index].ID)
		}
		want := pmdoc.DisplayJSONWithout(comments[index].Body, pmdoc.DisplayLatest, nil)
		if !bytes.Equal(read.BodyTree, want) {
			t.Errorf("row %d reads %s, want %s", index, read.BodyTree, want)
		}
	}
}

// Several readers of one list at once are answered the same trees: each reader's goroutines
// write only their own text's slot, and one text is built once however many readers want it
// (texttrees.latestBuilds). Run under -race, this is the check that the reading is safe.
func TestReadersOfOneListAtOnceAreAnsweredTheSameTrees(t *testing.T) {
	t.Parallel()
	comments := commentsToFill()
	want := builtShapedComments(comments, true)
	answers := make([][]displaymodel.ShapedComment, 8)
	var readers sync.WaitGroup
	for reader := range answers {
		readers.Add(1)
		go func() {
			defer readers.Done()
			answers[reader] = builtShapedComments(comments, true)
		}()
	}
	readers.Wait()
	for reader, answer := range answers {
		for index, read := range answer {
			if !bytes.Equal(read.BodyTree, want[index].BodyTree) {
				t.Fatalf("reader %d reads row %d as %s, want %s", reader, index, read.BodyTree, want[index].BodyTree)
			}
		}
	}
}
