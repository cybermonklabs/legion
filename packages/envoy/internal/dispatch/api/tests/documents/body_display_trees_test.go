//go:build testhooks

package documents_test

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const bodyTreeFooter = `<!-- legion: {"session":"s1","phase":"retro"} -->`

func footedBody(words string) string {
	return apitest.UnshownText(words) + "\n\n" + bodyTreeFooter
}

func treeStrings(t *testing.T, tree json.RawMessage) []string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(tree, &decoded); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	var held []string
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			held = append(held, value)
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(decoded)
	return held
}

func requireBodyTreeWithoutTheFooter(t *testing.T, what string, answer *httptest.ResponseRecorder, treePath string, words ...string) {
	t.Helper()
	tree, held := apitest.ValueAt(t, answer, treePath)
	if !held {
		t.Fatalf("%s carries no %s:\n\t%s", what, treePath, answer.Body.String())
	}
	requireTreeWithoutTheFooter(t, what, tree, words...)
}

func requireTreeWithoutTheFooter(t *testing.T, what string, tree json.RawMessage, words ...string) {
	t.Helper()
	found := false
	for _, text := range treeStrings(t, tree) {
		if strings.Contains(text, "<!--") || strings.Contains(text, "legion:") {
			t.Errorf("%s's body tree holds the footer as %q, want it drawn as nothing:\n\t%s", what, text, tree)
		}
		for _, word := range words {
			found = found || text == word
		}
	}
	if !found {
		t.Errorf("%s's body tree holds no text node of %q, want the body's own words kept:\n\t%s", what, words, tree)
	}
}

func requireTreeKeepsTheFooter(t *testing.T, what, want string, tree json.RawMessage) {
	t.Helper()
	for _, text := range treeStrings(t, tree) {
		if text == bodyTreeFooter {
			return
		}
	}
	t.Errorf("%s holds no %q, want %s:\n\t%s", what, bodyTreeFooter, want, tree)
}

func TestBodyTreeOfAStoredCommentMessageAndReplyDrawsTheFooterAsNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	spec := "# Spec\n\nThe plan is written here. " + bodyTreeFooter + "\n"
	issue := apitest.CreateInteractionIssue(t, handler, "BODYT", "Body trees", spec)

	commentBody := footedBody("A **stored** comment")
	commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": commentBody}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, commented)
	if comment.Body != commentBody {
		t.Fatalf("the comment stored %q, want %q", comment.Body, commentBody)
	}

	messageBody := footedBody("A **stored** message")
	messaged := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": messageBody}, "alice")
	if messaged.Code != http.StatusCreated {
		t.Fatalf("create the message: status=%d body=%s", messaged.Code, messaged.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, messaged)

	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Ship the release today?", "options": []map[string]string{{"label": "Yes"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	replyBody := footedBody("A **stored** reply")
	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": replyBody, "ask_id": apitest.DecodeBody[model.Ask](t, asked).ID}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the ask: status=%d body=%s", replied.Code, replied.Body.String())
	}

	t.Run("the write stored the body reading", func(t *testing.T) {
		stored, held := storedBodyTreeOf(t, database, commentBody)
		if !held {
			t.Fatalf("the comment's write stored no body-mode tree of %q", commentBody)
		}
		requireTreeWithoutTheFooter(t, "the comment's stored row", stored, "stored")
		if _, latest := testserver.StoredTreeOf(t, database, commentBody); latest {
			t.Errorf("the comment's write stored a latest-mode tree of %q, which no reader of a body asks for", commentBody)
		}
	})

	for _, read := range []struct{ name, target, treePath, words string }{
		{"a stored comment", "/api/v1/comments/" + comment.ID, "comment.body_tree", "stored"},
		{"the issue's comment list", "/api/v1/issues/" + issue.Key + "/comments", "0.body_tree", "stored"},
		{"a stored message", "/api/v1/messages/" + message.ID, "message.body_tree", "stored"},
		{"a reply on the Answers page", "/api/v1/me/answers", "rows.0.reply.body_tree", "stored"},
	} {
		t.Run(read.name, func(t *testing.T) {
			requireBodyTreeWithoutTheFooter(t, read.name, apitest.TreesRequest(t, handler, read.target, true), read.treePath, read.words)
		})
	}

	t.Run("a write's own answer", func(t *testing.T) {
		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": footedBody("A **written** comment")}, "alice")
		request.Header.Set(texttrees.Header, "1")
		written := httptest.NewRecorder()
		handler.ServeHTTP(written, request)
		if written.Code != http.StatusCreated {
			t.Fatalf("create the comment: status=%d body=%s", written.Code, written.Body.String())
		}
		requireBodyTreeWithoutTheFooter(t, "the comment write's answer", written, "body_tree", "written")
	})

	t.Run("the event log", func(t *testing.T) {
		var events []struct {
			Type  string                     `json:"type"`
			Trees map[string]json.RawMessage `json:"trees"`
		}
		answer := apitest.TreesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/events", true)
		if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
			t.Fatalf("decode the event log: %v", err)
		}
		posts := 0
		for _, event := range events {
			if event.Type != "comment.created" && event.Type != "message.created" {
				continue
			}
			posts++
			tree, held := event.Trees["payload.body"]
			if !held {
				t.Errorf("the event log's %s carries no trees[payload.body]", event.Type)
				continue
			}
			requireTreeWithoutTheFooter(t, "the event log's "+event.Type, tree, "stored", "written")
		}
		if posts == 0 {
			t.Fatalf("the event log carried no comment.created or message.created: %s", answer.Body.String())
		}
	})

	t.Run("a document keeps the comment", func(t *testing.T) {
		answer := apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", true)
		tree, held := apitest.ValueAt(t, answer, "markdown_tree")
		if !held {
			t.Fatalf("the document's text carries no markdown_tree:\n\t%s", answer.Body.String())
		}
		requireTreeKeepsTheFooter(t, "the document's tree", "the comment kept as its author wrote it", tree)
	})
}

func TestBodyModeReachesReplySubjectsAndAmbiguousFirstLines(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BODYCUT", "Body cuts", "# Spec\n\nA passage.")

	t.Run("an Inbox row's subject", func(t *testing.T) {
		commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "A **comment** subject " + bodyTreeFooter + "\n\nMore words."}, "alice")
		if commented.Code != http.StatusCreated {
			t.Fatalf("create root comment: status=%d body=%s", commented.Code, commented.Body.String())
		}
		rootComment := apitest.DecodeBody[model.Comment](t, commented)
		if replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "A reply from bob.", "reply_to": rootComment.ID}, "bob"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to root comment: status=%d body=%s", replied.Code, replied.Body.String())
		}

		messaged := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			map[string]any{"body": "A **message** subject " + bodyTreeFooter + "\n\nMore words."}, "alice")
		if messaged.Code != http.StatusCreated {
			t.Fatalf("create root message: status=%d body=%s", messaged.Code, messaged.Body.String())
		}
		rootMessage := apitest.DecodeBody[model.Message](t, messaged)
		if replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			map[string]any{"body": "A reply from bob.", "in_reply_to": rootMessage.ID}, "bob"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to root message: status=%d body=%s", replied.Code, replied.Body.String())
		}

		asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "An **ask** subject " + bodyTreeFooter,
			"options":  []map[string]string{{"label": "Yes"}},
		}, "alice")
		if asked.Code != http.StatusCreated {
			t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		ask := apitest.DecodeBody[model.Ask](t, asked)
		if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
			map[string]any{"text": "Yes."}, "alice"); answered.Code != http.StatusOK {
			t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
		}
		if replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "A reply from bob.", "ask_id": ask.ID}, "bob"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to ask: status=%d body=%s", replied.Code, replied.Body.String())
		}

		answer := apitest.TreesRequest(t, handler, "/api/v1/me/replies", true)
		var list displaymodel.MyRepliesResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode /api/v1/me/replies: %v", err)
		}
		subjects := map[string]string{rootComment.ID: "comment", rootMessage.ID: "message", ask.ID: "ask"}
		seen := map[string]bool{}
		for _, row := range list.Rows {
			word, held := subjects[row.ThreadID]
			if !held {
				continue
			}
			seen[row.ThreadID] = true
			switch {
			case word == "ask" && row.Kind == "ask":
				requireTreeKeepsTheFooter(t, "Inbox ask row's subject_tree", "ask subjects read in latest mode", json.RawMessage(row.SubjectTree))
			case word != "ask" && row.Kind == "comment":
				requireTreeWithoutTheFooter(t, "Inbox "+word+" thread's comment row", json.RawMessage(row.SubjectTree), word)
			default:
				t.Errorf("/api/v1/me/replies lists the %s thread as a %s row", word, row.Kind)
			}
		}
		for thread, word := range subjects {
			if !seen[thread] {
				t.Errorf("/api/v1/me/replies had no row of the %s thread: %s", word, answer.Body.String())
			}
		}
	})

	t.Run("an ambiguous prefix's first line", func(t *testing.T) {
		for nth := 1; nth <= 2; nth++ {
			apitest.SeedAsk(t, database, issue.Key, apitest.ChosenID("ab000001", nth), "An **ask** line "+bodyTreeFooter)
			apitest.SeedExec(t, database, "a comment", `
				insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
			`, apitest.ChosenID("ab000002", nth), issue.Key, apitest.IdPrefixAuthor, "A **comment** line "+bodyTreeFooter)
			apitest.SeedExec(t, database, "a message", `
				insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
			`, apitest.ChosenID("ab000003", nth), issue.Key, apitest.IdPrefixAuthor, "A **message** line "+bodyTreeFooter)
		}
		for _, route := range []struct {
			kind, path, word string
			bodyMode         bool
		}{
			{"comment", "/api/v1/comments/ab000002", "comment", true},
			{"message", "/api/v1/messages/ab000003", "message", true},
			{"ask", "/api/v1/asks/ab000001", "ask", false},
		} {
			for _, candidate := range testserver.AmbiguousCandidates(t, handler, route.path, false, true) {
				if route.bodyMode {
					requireTreeWithoutTheFooter(t, route.kind+" candidate "+candidate.ID, json.RawMessage(candidate.FirstLineTree), route.word)
					continue
				}
				requireTreeKeepsTheFooter(t, route.kind+" candidate "+candidate.ID+"'s first_line_tree", "latest mode", json.RawMessage(candidate.FirstLineTree))
			}
		}
	})
}

func TestFirstLineTreesRespectTheTextStart(t *testing.T) {
	t.Parallel()
	handler, _, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "LINEEXT", "First-line extents", "A spec.")
	for _, row := range []struct {
		name, body, line, markdown string
		piece                      bool
	}{
		{"a heading after a blank line", "\n\ufeff# Heading", "\ufeff# Heading", "\n\ufeff# Heading", true},
		{"a heading at the body's first byte", "\ufeff# Heading", "\ufeff# Heading", "\ufeff# Heading", false},
		{"a key after a blank line", "\n\ufeffCORE-1", "\ufeffCORE-1", "\n\ufeffCORE-1", true},
		{"a key at the body's first byte", "\ufeffCORE-1", "\ufeffCORE-1", "\ufeffCORE-1", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": row.body}, "alice")
			apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A reply.", "reply_to": root.ID}, "bob")
			agent, _ := apitest.AgentThread(t, handler, "btw", row.body, "An agent reply.")

			for _, route := range []struct {
				target, list, id, text string
				ids                    []string
			}{
				{"/api/v1/me/replies?kind=reply,agent", "rows", "thread_id", "subject", []string{root.ID, agent.ID}},
				{"/api/v2/me/threads?kind=reply,agent", "items", "thread_id", "subject", []string{root.ID, agent.ID}},
				{"/api/v1/people/alice/nodes", "rows", "id", "title", []string{root.ID}},
				{"/api/v2/nodes?person=alice", "items", "id", "title", []string{root.ID}},
			} {
				for _, trees := range []bool{false, true} {
					answer := apitest.TreesRequest(t, handler, route.target, trees)
					raw, present := apitest.ValueAt(t, answer, route.list)
					if !present {
						t.Fatalf("GET %s carries no %s: %s", route.target, route.list, answer.Body.String())
					}
					var rows []map[string]json.RawMessage
					if err := json.Unmarshal(raw, &rows); err != nil {
						t.Fatalf("decode GET %s's rows: %v", route.target, err)
					}
					for _, id := range route.ids {
						found := false
						for _, got := range rows {
							var gotID string
							if err := json.Unmarshal(got[route.id], &gotID); err != nil {
								t.Fatalf("decode GET %s's row id: %v", route.target, err)
							}
							if gotID != id {
								continue
							}
							found = true
							what := route.target + " row " + id
							var line string
							if err := json.Unmarshal(got[route.text], &line); err != nil {
								t.Fatalf("decode %s's %s: %v", what, route.text, err)
							}
							if line != row.line {
								t.Errorf("%s has %s %q, want %q", what, route.text, line, row.line)
							}
							piece, hasPiece := got[route.text+"_piece"]
							if want := trees && row.piece; hasPiece != want || hasPiece && string(piece) != "true" {
								t.Errorf("%s (trees=%v) has %s_piece %s (present %v), want true present %v",
									what, trees, route.text, piece, hasPiece, want)
							}
							tree, hasTree := got[route.text+"_tree"]
							if trees {
								apitest.RequireTreeOf(t, what, tree, row.markdown, pmdoc.DisplayBody)
							} else if hasTree {
								t.Errorf("%s carries %s_tree without Dispatch-Trees", what, route.text)
							}
						}
						if !found {
							t.Errorf("GET %s lists no row for %s", route.target, id)
						}
					}
				}
			}
		})
	}
}

func TestFirstLineTreesAreChosenPastTheMarkTheirTextStartsWith(t *testing.T) {
	t.Parallel()
	handler, database, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "LINEMARK", "First lines past the mark", "A spec.")
	for _, row := range []struct{ name, body, line, paragraph, prefix string }{
		{"a mark, a blank line and a line", "\ufeff\nShip it", "Ship it", "Ship it", "fe000001"},
		{"two marks, a blank line and a line", "\ufeff\ufeff\nShip it", "\ufeff\ufeff", "\ufeff", "fe000002"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireParagraph := func(what string, tree json.RawMessage) {
				t.Helper()
				if len(tree) == 0 {
					t.Errorf("%s carries no tree, want one paragraph of %q", what, row.paragraph)
					return
				}
				var drawn apitest.SnippetNode
				if err := json.Unmarshal(tree, &drawn); err != nil {
					t.Fatalf("decode %s's tree %s: %v", what, tree, err)
				}
				if len(drawn.Content) != 1 || drawn.Content[0].Type != "paragraph" || apitest.TreeText(t, tree) != row.paragraph {
					t.Errorf("%s draws\n\t%s\nwant one paragraph of %q", what, tree, row.paragraph)
				}
			}
			root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": row.body}, "alice")
			apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A reply.", "reply_to": root.ID}, "bob")
			agent, _ := apitest.AgentThread(t, handler, "btw", row.body, "An agent reply.")
			for nth := 1; nth <= 2; nth++ {
				apitest.SeedExec(t, database, "a comment", `
					insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
				`, apitest.ChosenID(row.prefix, nth), issue.Key, apitest.IdPrefixAuthor, row.body)
			}

			page := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, apitest.TreesRequest(t, handler, "/api/v1/me/replies?kind=reply,agent", true))
			for _, id := range []string{root.ID, agent.ID} {
				thread := apitest.ReplyRow(t, page, id)
				if thread.Subject != row.line {
					t.Errorf("thread %s has subject %q, want %q", id, thread.Subject, row.line)
				}
				requireParagraph("thread "+id, json.RawMessage(thread.SubjectTree))
			}

			nodes := apitest.DecodeBody[struct {
				Rows []core.PersonNodeForTest `json:"rows"`
			}](t, apitest.TreesRequest(t, handler, "/api/v1/people/alice/nodes", true))
			found := false
			for _, node := range nodes.Rows {
				if node.ID != root.ID {
					continue
				}
				found = true
				if node.Title != row.line {
					t.Errorf("node %s has title %q, want %q", root.ID, node.Title, row.line)
				}
				requireParagraph("node "+root.ID, json.RawMessage(node.TitleTree))
			}
			if !found {
				t.Fatalf("the person page lists no row for comment %s", root.ID)
			}

			for _, candidate := range testserver.AmbiguousCandidates(t, handler, "/api/v1/comments/"+row.prefix, false, true) {
				if candidate.FirstLine != row.line {
					t.Errorf("candidate %s has the first line %q, want %q", candidate.ID, candidate.FirstLine, row.line)
				}
				requireParagraph("candidate "+candidate.ID, json.RawMessage(candidate.FirstLineTree))
			}
		})
	}
}

func TestAmbiguousFirstLineTreesRespectTheTextStart(t *testing.T) {
	t.Parallel()
	const line = "\ufeff# Heading"
	for _, row := range []struct {
		name, kind, body, markdown string
		block                      bool
	}{
		{"an interior comment line", "comment", "\n" + line, "\n" + line, false},
		{"a comment line at byte zero", "comment", line, line, false},
		{"a document block's line", "block", line, "\n" + line, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			firstLine, piece := refs.FirstLine(row.body, text.Origins{})
			if row.block {
				piece = true
			}
			candidate := refs.Candidate{Kind: row.kind, ID: "candidate", FirstLine: firstLine, FirstLinePiece: piece}
			request := httptest.NewRequest(http.MethodGet, "/api/v1/comments/abcd1234", nil)
			request.Header.Set("Dispatch-Trees", "1")
			answer := httptest.NewRecorder()
			core.WriteAmbiguousIDForTest(answer, request, &refs.ErrPrefixAmbiguous{Prefix: "abcd1234", Candidates: []refs.Candidate{candidate, candidate}})
			if answer.Code != http.StatusConflict {
				t.Fatalf("writeAmbiguousID: status=%d body=%s", answer.Code, answer.Body.String())
			}
			read := apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, answer)
			if len(read.Candidates) != 2 {
				t.Fatalf("writeAmbiguousID lists %d candidates, want two", len(read.Candidates))
			}
			mode := pmdoc.DisplayBody
			if row.block {
				mode = pmdoc.DisplayLatest
			}
			for _, got := range read.Candidates {
				if got.FirstLine != line {
					t.Errorf("the candidate's first line is %q, want %q", got.FirstLine, line)
				}
				apitest.RequireTreeOf(t, row.name, json.RawMessage(got.FirstLineTree), row.markdown, mode)
			}
			for _, field := range []string{"FirstLinePiece", "first_line_piece"} {
				if _, present := apitest.ValueAt(t, answer, "candidates.0."+field); present {
					t.Errorf("the candidate exposes the internal field %s", field)
				}
			}
		})
	}
}

func TestBodyModeSearchHitSnippetsDrawTheFooterAsNothing(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const term = "sextantbody"
	spec := "# Spec\n\nA **document** citing " + term + " here. " + bodyTreeFooter + "\n"
	issue := apitest.CreateInteractionIssue(t, handler, "SRCHB", "Search body trees", spec)
	written := func(what, path, body string) string {
		t.Helper()
		res := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+path, map[string]any{"body": body}, "alice")
		if res.Code != http.StatusCreated {
			t.Fatalf("create the %s: status=%d body=%s", what, res.Code, res.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, res).ID
	}
	posts := map[string]string{
		"comment": written("comment", "/comments", "A **formatted** comment citing "+term+"\n\n"+bodyTreeFooter),
		"message": written("message", "/messages", "A **formatted** message citing "+term+"\n\n"+bodyTreeFooter),
	}

	var answer displaymodel.SearchResponse
	raw := apitest.TreesRequest(t, handler, "/api/v1/search?q="+term, true)
	if err := json.Unmarshal(raw.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the search answer: %v", err)
	}
	byKind := make(map[string]displaymodel.SearchResult, len(answer.Results))
	byID := make(map[string]displaymodel.SearchResult, len(answer.Results))
	for _, result := range answer.Results {
		byKind[result.Kind] = result
		byID[result.ID] = result
	}
	if _, ok := byKind["document"]; !ok {
		t.Fatalf("search for %q returned kinds %v, want a document: %s", term, byKind, raw.Body.String())
	}
	for what, id := range posts {
		if hit, ok := byID[id]; !ok || hit.Kind != "comment" {
			t.Fatalf("search for %q returned %v, want the %s %s as a comment hit: %s", term, byID, what, id, raw.Body.String())
		}
	}

	for _, what := range []string{"comment", "message"} {
		t.Run(what+" hit drops footer", func(t *testing.T) {
			hit := byID[posts[what]]
			if hit.SnippetTree == nil {
				t.Fatalf("%s hit carries no snippet_tree", what)
			}
			requireTreeWithoutTheFooter(t, what+" snippet", json.RawMessage(hit.SnippetTree), "formatted")
			highlighted := strings.Join(apitest.HighlightedText(t, json.RawMessage(hit.SnippetTree)), " ")
			if !strings.Contains(strings.ToLower(highlighted), term) {
				t.Errorf("%s hit highlights %q, want %q: %s", what, highlighted, term, hit.SnippetTree)
			}
		})
	}

	if comment := byID[posts["comment"]]; !strings.Contains(html.UnescapeString(comment.Snippet), bodyTreeFooter) {
		t.Errorf("comment hit's snippet = %q, want the footer kept in the raw snippet field", comment.Snippet)
	}

	t.Run("document hit keeps comment", func(t *testing.T) {
		hit := byKind["document"]
		if hit.SnippetTree == nil {
			t.Fatalf("document hit carries no snippet_tree")
		}
		requireTreeKeepsTheFooter(t, "document hit's snippet_tree", "latest mode", json.RawMessage(hit.SnippetTree))
	})
}

func referenceEdgeExcerptTree(t *testing.T, handler http.Handler, target string, picked func(model.GraphNode) bool) json.RawMessage {
	t.Helper()
	answer := apitest.TreesRequest(t, handler, target, true)
	var read struct {
		Edges []struct {
			Node    model.GraphNode `json:"node"`
			Excerpt *struct {
				TextTree json.RawMessage `json:"text_tree"`
			} `json:"excerpt"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	for _, edge := range read.Edges {
		if picked(edge.Node) && edge.Excerpt != nil && edge.Excerpt.TextTree != nil {
			return edge.Excerpt.TextTree
		}
	}
	t.Fatalf("GET %s lists no edge with an excerpt tree from the node wanted: %s", target, answer.Body.String())
	return nil
}

func referenceNameTree(t *testing.T, handler http.Handler, target, kind, id string) json.RawMessage {
	t.Helper()
	answer := apitest.TreesRequest(t, handler, target, true)
	type row struct {
		Node     model.GraphNode `json:"node"`
		NameTree json.RawMessage `json:"name_tree"`
	}
	var read struct {
		LinkedFrom []row `json:"linked_from"`
		Items      []row `json:"items"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	for _, listed := range append(read.LinkedFrom, read.Items...) {
		if listed.Node.Kind == kind && listed.Node.ID == id && listed.NameTree != nil {
			return listed.NameTree
		}
	}
	t.Fatalf("GET %s lists no %s %s with a name_tree: %s", target, kind, id, answer.Body.String())
	return nil
}

func TestBodyModeReachesEveryReferenceTextOfAComment(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "BODYREF")
	cited := apitest.CreateReferenceAPIIssue(t, handler, "BODYREF")
	footed := func(words string) string {
		return apitest.UnshownText(words+" cites dispatch://"+cited.Key+".") + " " + bodyTreeFooter
	}
	paragraph := footed("A **document** block")
	citing := apitest.CreateSpecIssue(t, handler, "BODYREF", paragraph+"\n")
	paragraphID := testserver.BlockIDsByText(t, handler, citing.PrimaryArtifactID)[paragraph]
	if paragraphID == "" {
		t.Fatalf("the spec lists no block of %q", paragraph)
	}
	spec := "dispatch://" + citing.Key + "/spec"
	documentBlock := refs.BlockRef(spec, paragraphID)
	comment := apitest.CreateReferenceAPIComment(t, handler, citing.Key, footed("A **comment** block"))
	commentBlock := "dispatch://" + citing.Key + "/comment/" + comment.ID + "#b-b1"
	ask := apitest.CreateReferenceAPIAsk(t, handler, citing.Key, footed("An **ask**"))
	reply := func(body map[string]any) string {
		t.Helper()
		replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citing.Key+"/comments", body, "alice")
		if replied.Code != http.StatusCreated {
			t.Fatalf("reply %v: status=%d body=%s", body, replied.Code, replied.Body.String())
		}
		return "/api/v1/comments/" + apitest.DecodeBody[model.Comment](t, replied).ID
	}
	commentReply := reply(map[string]any{"body": "A reply to the block.", "reply_to": comment.ID, "reply_to_block": "b1"})
	askReply := reply(map[string]any{"body": "A reply to the question.", "ask_id": ask.ID, "reply_to_block": "b1"})

	mentions := "/api/v1/references?" + url.Values{"to": {"dispatch://" + cited.Key}, "kind": {"mentions"}}.Encode()
	graph := func(to string) string { return "/api/v1/references?" + url.Values{"to": {to}}.Encode() }
	target := func(ref string) string { return "/api/v1/reference-targets?" + url.Values{"ref": {ref}}.Encode() }
	linkedFrom := "/api/v1/issues/" + cited.Key + "/references"
	linkedFromPage := "/api/v2/issues/" + cited.Key + "/references?relation=linked_from"
	for _, row := range []struct {
		name string
		body bool
		tree func(t *testing.T) json.RawMessage
	}{
		{"a Referenced-by excerpt of a comment's block draws no footer", true, func(t *testing.T) json.RawMessage {
			return referenceEdgeExcerptTree(t, handler, mentions, func(node model.GraphNode) bool { return apitest.BlockOf(node, "comment", comment.ID) })
		}},
		{"a Referenced-by excerpt of a document's block keeps the footer", false, func(t *testing.T) json.RawMessage {
			return referenceEdgeExcerptTree(t, handler, mentions, func(node model.GraphNode) bool {
				return node.Kind == "block" && node.Document == spec && node.BlockID == paragraphID
			})
		}},
		{"the text of a comment's block draws no footer", true, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, graph(commentBlock), "node.text_tree")
		}},
		{"the text of a document's block keeps the footer", false, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, graph(documentBlock), "node.text_tree")
		}},
		{"the pinned text of a comment's block draws no footer", true, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, graph(commentBlock+"@v1"), "node.pin.text_tree")
		}},
		{"the pinned text of a document's block keeps the footer", false, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, graph(documentBlock+"@v1"), "node.pin.text_tree")
		}},
		{"an issue's references name a comment with no footer", true, func(t *testing.T) json.RawMessage {
			return referenceNameTree(t, handler, linkedFrom, "comment", comment.ID)
		}},
		{"an issue's references name an ask with the footer", false, func(t *testing.T) json.RawMessage {
			return referenceNameTree(t, handler, linkedFrom, "ask", ask.ID)
		}},
		{"a page of an issue's references names a comment with no footer", true, func(t *testing.T) json.RawMessage {
			return referenceNameTree(t, handler, linkedFromPage, "comment", comment.ID)
		}},
		{"a page of an issue's references names an ask with the footer", false, func(t *testing.T) json.RawMessage {
			return referenceNameTree(t, handler, linkedFromPage, "ask", ask.ID)
		}},
		{"a reference target of a comment's block draws no footer", true, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, target(commentBlock), "targets.0.text_tree")
		}},
		{"a reference target of a document's block keeps the footer", false, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, target(documentBlock), "targets.0.text_tree")
		}},
		{"a reply's quoted block of a comment draws no footer", true, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, commentReply, "comment.reply_block.text_tree")
		}},
		{"a reply's quoted part of an ask keeps the footer", false, func(t *testing.T) json.RawMessage {
			return apitest.TreeAt(t, handler, askReply, "comment.reply_block.text_tree")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.body {
				requireTreeWithoutTheFooter(t, row.name, row.tree(t), "comment")
				return
			}
			requireTreeKeepsTheFooter(t, row.name, "the footer kept as the latest mode reads it", row.tree(t))
		})
	}
}

func TestALaterBlockKeepsTheUFEFFItOpensWith(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "MARKED")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "MARKED")
	const words, quote = "\ufeffQuoted words", "\ufeffQuoted"
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Intro\n\n"+words)
	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		apitest.WithQuote(map[string]any{"body": "On the marked words.", "reply_to": comment.ID}, "reply_to_block", "b2", quote, -1), "alice")
	reply := testserver.CreatedID(t, replied)
	apitest.RequireQuoted(t, "the reply's 201", replied.Body.Bytes(), reply, apitest.Quoting(quote, 0))
	apitest.RequireQuoted(t, "GET /api/v1/comments/{id}", apitest.GetRaw(t, handler, "/api/v1/comments/"+reply), reply, apitest.Quoting(quote, 0))
	ask := apitest.CreateReferenceAPIAsk(t, handler, issue.Key, "\ufeffWhich one ships?")

	block := "dispatch://" + issue.Key + "/comment/" + comment.ID + "#b-b2"
	part := "dispatch://" + issue.Key + "/ask/" + ask.ID + "#b-b1"
	target := func(ref string) string { return "/api/v1/reference-targets?" + url.Values{"ref": {ref}}.Encode() }
	for _, row := range []struct{ name, target, path, text string }{
		{"the text of the comment's block", "/api/v1/references?" + url.Values{"to": {block}}.Encode(), "node.text_tree", words},
		{"a reference target of the comment's block", target(block), "targets.0.text_tree", words},
		{"the reply's quoted block", "/api/v1/comments/" + reply, "comment.reply_block.text_tree", words},
		{"a reference target of the ask's question, a whole text", target(part), "targets.0.text_tree", "Which one ships?"},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree := apitest.TreeAt(t, handler, row.target, row.path)
			var root apitest.SnippetNode
			if err := json.Unmarshal(tree, &root); err != nil {
				t.Fatalf("decode %s's tree %s: %v", row.name, tree, err)
			}
			if len(root.Content) != 1 || root.Content[0].Type != "paragraph" || apitest.TreeText(t, tree) != row.text {
				t.Fatalf("%s draws\n\t%s\nwant one paragraph of %q", row.name, tree, row.text)
			}
		})
	}
}
