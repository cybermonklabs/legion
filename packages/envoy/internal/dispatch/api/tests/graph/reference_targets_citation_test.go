//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func actorName(actor *model.Actor) string {
	if actor == nil {
		return ""
	}
	return actor.Kind + "/" + actor.ID
}

func commentAs(t *testing.T, handler http.Handler, owner, body, login string) model.Comment {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/comments", map[string]any{"body": body}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("comment on %s as %s: status=%d body=%s", owner, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Comment](t, response)
}

func askPartIDs(t *testing.T, database *store.Store, askID string) map[string][]string {
	t.Helper()
	ids := map[string][]string{}
	for _, part := range askPartRows(t, database, askID) {
		ids[part.kind] = append(ids[part.kind], part.id)
	}
	if len(ids[refs.AskQuestionPart]) != 1 {
		t.Fatalf("ask %s holds the parts %v, want one question among them", askID, ids)
	}
	return ids
}

func TestReferenceTargetsNameTheAuthorThePartAndTheDocumentOfAPost(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CITE")
	issue := apitest.CreateSpecIssue(t, handler, "CITE", "First paragraph.\n")
	issueRef := "dispatch://" + issue.Key
	specBlock := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)["First paragraph."]
	if specBlock == "" {
		t.Fatalf("the spec lists no block for its paragraph")
	}

	comment := commentAs(t, handler, "/api/v1/issues/"+issue.Key, "Bob's comment on the issue.", "bob")
	specComment := apitest.DecodeBody[model.Comment](t, apitest.Created(t, "comment on the issue's spec as bob",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Bob's comment on the spec.", "anchor": map[string]any{"artifact": "spec", "quote": "First"},
		}, "bob")))
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Alice's message on the issue."}, "alice")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, "Which day do we ship?",
		map[string]string{"label": "Monday"}, map[string]string{"label": "Tuesday"})
	apitest.AnswerPartAsk(t, handler, ask, "bob", []string{"Monday"}, "Ship it then.")
	parts := askPartIDs(t, database, ask.ID)
	if len(parts[refs.AskOptionPart]) != 2 || len(parts[refs.AskAnswerPart]) != 1 {
		t.Fatalf("the answered ask holds the parts %v, want two options and one answer", parts)
	}
	removed := commentAs(t, handler, "/api/v1/issues/"+issue.Key, "Alice's comment, which she deletes.", "alice")
	apitest.DeleteThreadComment(t, handler, removed.ID, "alice")

	const runbookName = "runbook.md"
	runbook := testserver.CreateProjectDocument(t, handler, "CITE", runbookName, "# Runbook\n\nStep one.\n")
	runbookRef := "dispatch://CITE/artifact/" + runbook.Slug
	runbookBlock := testserver.BlockIDsByText(t, handler, runbook.ID)["Step one."]
	if runbook.Name != runbookName || runbookBlock == "" {
		t.Fatalf("the project document is named %q and lists the block %q for its step, want %q and a block", runbook.Name, runbookBlock, runbookName)
	}
	documentComment := commentAs(t, handler, "/api/v1/artifacts/"+runbook.ID, "Bob's comment on the runbook.", "bob")
	asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+runbook.ID+"/asks", map[string]any{
		"actor": apitest.SessionActor(), "question": "Is step one right?", "options": []map[string]string{{"label": "Yes"}},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the runbook: status=%d body=%s", asked.Code, asked.Body.String())
	}
	documentAsk := apitest.DecodeBody[model.Ask](t, asked)
	documentParts := askPartIDs(t, database, documentAsk.ID)
	if len(documentParts[refs.AskOptionPart]) != 1 {
		t.Fatalf("the runbook's ask holds the parts %v, want one option", documentParts)
	}

	const bob, alice = "user/bob", "user/alice"
	session := "session/" + apitest.SessionActor()["id"].(string)
	commentRef := issueRef + "/comment/" + comment.ID
	messageRef := issueRef + "/message/" + message.ID
	removedRef := issueRef + "/comment/" + removed.ID
	documentCommentRef := runbookRef + "/comment/" + documentComment.ID
	documentAskRef := runbookRef + "/ask/" + documentAsk.ID
	rows := []struct {
		what, ref, kind        string
		gone                   bool
		author, part, document string
	}{
		{what: "an issue", ref: issueRef, kind: "issue"},
		{what: "a document", ref: issueRef + "/spec", kind: "artifact"},
		{what: "a block of a document", ref: issueRef + "/spec#b-" + text.EncodeBlockID(specBlock), kind: "block"},
		{what: "a comment", ref: commentRef, kind: "comment", author: bob},
		{what: "a block of a comment", ref: commentRef + "#b-b1", kind: "block", author: bob},
		{what: "a comment anchored to an issue's document", ref: issueRef + "/comment/" + specComment.ID, kind: "comment", author: bob},
		{what: "a message", ref: messageRef, kind: "message", author: alice},
		{what: "a block of a message", ref: messageRef + "#b-b1", kind: "block", author: alice},
		{what: "an ask", ref: issueRef + "/ask/" + ask.ID, kind: "ask", author: session},
		{what: "the question part of an ask", ref: apitest.AskPartRef(issue.Key, ask.ID, parts[refs.AskQuestionPart][0]), kind: "block", author: session, part: "question"},
		{what: "an option part of an ask", ref: apitest.AskPartRef(issue.Key, ask.ID, parts[refs.AskOptionPart][1]), kind: "block", author: session, part: "option"},
		{what: "the answer part of an ask", ref: apitest.AskPartRef(issue.Key, ask.ID, parts[refs.AskAnswerPart][0]), kind: "block", author: bob, part: "answer"},
		{what: "a deleted comment", ref: removedRef, kind: "comment", author: alice},
		{what: "a block of a deleted comment", ref: removedRef + "#b-b1", kind: "block", gone: true},
		{what: "a comment nothing holds", ref: issueRef + "/comment/00000000-0000-4000-8000-000000000000", kind: "comment", gone: true},
		{what: "a project document", ref: runbookRef, kind: "artifact"},
		{what: "a block of a project document", ref: runbookRef + "#b-" + text.EncodeBlockID(runbookBlock), kind: "block"},
		{what: "a comment of a project document", ref: documentCommentRef, kind: "comment", author: bob, document: runbookName},
		{what: "a block of a comment of a project document", ref: documentCommentRef + "#b-b1", kind: "block", author: bob, document: runbookName},
		{what: "an ask of a project document", ref: documentAskRef, kind: "ask", author: session, document: runbookName},
		{what: "an option part of an ask of a project document", ref: documentAskRef + "#b-" + documentParts[refs.AskOptionPart][0], kind: "block", author: session, part: "option", document: runbookName},
	}
	references := make([]string, len(rows))
	for index, row := range rows {
		references[index] = row.ref
	}

	for _, route := range testserver.ReferenceTargetsRoutes {
		response, members, keys := route.Read(t, handler, references, apitest.ListReadOptions{})
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", route.Path, response.Code, response.Body.String())
		}
		for index, row := range rows {
			member := members[index]
			if member.Ref != row.ref || member.Kind != row.kind || member.Gone != row.gone {
				t.Errorf("GET %s answered %s as %#v, want the kind %s and gone %t", route.Path, row.what, member, row.kind, row.gone)
				continue
			}
			if got := actorName(member.Author); got != row.author {
				t.Errorf("GET %s answered %s the author %q, want %q", route.Path, row.what, got, row.author)
			} else if row.author != "" {
				if node := apitest.ReadNode(t, handler, row.ref); len(node.MadeBy) == 0 || !reflect.DeepEqual(*member.Author, node.MadeBy[0]) {
					t.Errorf("GET %s answered %s the author %#v, want the first maker of its node, of %#v", route.Path, row.what, *member.Author, node.MadeBy)
				}
			}
			if member.AskPart != row.part {
				t.Errorf("GET %s answered %s the ask_part %q, want %q", route.Path, row.what, member.AskPart, row.part)
			}
			if member.DocumentName != row.document {
				t.Errorf("GET %s answered %s the document_name %q, want %q", route.Path, row.what, member.DocumentName, row.document)
			}
			for key, carried := range map[string]bool{"author": row.author != "", "ask_part": row.part != "", "document_name": row.document != ""} {
				if _, present := keys[index][key]; present != carried {
					t.Errorf("GET %s answered %s with the key %s present %t, want %t", route.Path, row.what, key, present, carried)
				}
			}
		}
	}
}

func TestTheReferenceTargetsETagCoversTheAuthorThePartAndTheDocumentsName(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CITE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CITE")
	comment := commentAs(t, handler, "/api/v1/issues/"+issue.Key, "Bob's comment on the issue.", "bob")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, "Which day do we ship?", map[string]string{"label": "Monday"})
	option := askPartIDs(t, database, ask.ID)[refs.AskOptionPart]
	if len(option) != 1 {
		t.Fatalf("the ask holds the option parts %v, want one", option)
	}
	runbook := testserver.CreateProjectDocument(t, handler, "CITE", "runbook.md", "# Runbook\n\nStep one.\n")
	documentComment := commentAs(t, handler, "/api/v1/artifacts/"+runbook.ID, "Bob's comment on the runbook.", "bob")

	write := func(what, statement string, arguments ...any) {
		t.Helper()
		written, err := database.Pool.Exec(context.Background(), statement, arguments...)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if written.RowsAffected() != 1 {
			t.Fatalf("%s changed %d rows, want 1", what, written.RowsAffected())
		}
	}
	for _, row := range []struct {
		field, ref string
		of         func(displaymodel.ReferenceTarget) string
		was, now   string
		change     func()
	}{
		{
			field: "author", ref: "dispatch://" + issue.Key + "/comment/" + comment.ID,
			of:  func(member displaymodel.ReferenceTarget) string { return actorName(member.Author) },
			was: "user/bob", now: "user/carol",
			change: func() {
				facts.ExecItems(t, database.Pool,
					`update comments set author = jsonb_set(author, '{id}', '"carol"') where id = $1`, comment.ID)
			},
		},
		{
			field: "ask_part", ref: apitest.AskPartRef(issue.Key, ask.ID, option[0]),
			of:  func(member displaymodel.ReferenceTarget) string { return member.AskPart },
			was: "option", now: "question",
			change: func() {
				write("store the option part under another type",
					`update ask_blocks set type = $1 where ask_id = $2::uuid and block_id = $3`, refs.AskQuestionPart, ask.ID, option[0])
			},
		},
		{
			field: "document_name", ref: "dispatch://CITE/artifact/" + runbook.Slug + "/comment/" + documentComment.ID,
			of:  func(member displaymodel.ReferenceTarget) string { return member.DocumentName },
			was: "runbook.md", now: "handbook.md",
			change: func() { apitest.CorrectedTitle(t, handler, runbook.ID, "handbook.md") },
		},
	} {
		set := []string{row.ref}
		tags := make([]string, len(testserver.ReferenceTargetsRoutes))
		for index, route := range testserver.ReferenceTargetsRoutes {
			response, members, _ := route.Read(t, handler, set, apitest.ListReadOptions{})
			tags[index] = response.Header().Get("ETag")
			if response.Code != http.StatusOK || tags[index] == "" {
				t.Fatalf("GET %s of %s: status=%d etag=%q body=%s, want 200 under a tag", route.Path, row.ref, response.Code, tags[index], response.Body.String())
			}
			if got := row.of(members[0]); got != row.was {
				t.Fatalf("GET %s answered %s the %s %q, want %q before it changes", route.Path, row.ref, row.field, got, row.was)
			}
			if unchanged, _, _ := route.Read(t, handler, set, apitest.ListReadOptions{Etag: tags[index]}); unchanged.Code != http.StatusNotModified {
				t.Errorf("GET %s of %s, unchanged and read holding its tag, answered status=%d body=%s, want 304",
					route.Path, row.ref, unchanged.Code, unchanged.Body.String())
			}
		}
		row.change()
		for index, route := range testserver.ReferenceTargetsRoutes {
			response, members, _ := route.Read(t, handler, set, apitest.ListReadOptions{Etag: tags[index]})
			if response.Code != http.StatusOK || response.Header().Get("ETag") == tags[index] {
				t.Errorf("GET %s of %s, read holding the tag from before its %s changed, answered status=%d etag=%q (was %q), want the new answer under a new tag",
					route.Path, row.ref, row.field, response.Code, response.Header().Get("ETag"), tags[index])
				continue
			}
			if got := row.of(members[0]); got != row.now {
				t.Errorf("GET %s answered %s the %s %q once it changed, want %q", route.Path, row.ref, row.field, got, row.now)
			}
		}
	}
}

func TestTheReferenceTargetsReadCostsNoStatementForAnAuthorOrADocumentsName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &testserver.RoundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store:    traced,
		Identity: apitest.HeaderIdentity(database),
		Settle:   time.Hour,
	})
	apitest.CreateReferenceAPIProject(t, handler, "CITE")
	names := []string{"runbook.md", "handbook.md"}
	var references, documents []string
	for _, name := range names {
		document := testserver.CreateProjectDocument(t, handler, "CITE", name, "# A document\n\nStep one.\n")
		documentRef := "dispatch://CITE/artifact/" + document.Slug
		comment := commentAs(t, handler, "/api/v1/artifacts/"+document.ID, "Bob's comment on "+name+".", "bob")
		asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
			"actor": apitest.SessionActor(), "question": "Is " + name + " right?", "options": []map[string]string{{"label": "Yes"}},
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("ask on %s: status=%d body=%s", name, asked.Code, asked.Body.String())
		}
		ask := apitest.DecodeBody[model.Ask](t, asked)
		option := askPartIDs(t, database, ask.ID)[refs.AskOptionPart]
		if len(option) != 1 {
			t.Fatalf("the ask on %s holds the option parts %v, want one", name, option)
		}
		commentRef, askRef := documentRef+"/comment/"+comment.ID, documentRef+"/ask/"+ask.ID
		references = append(references, commentRef, commentRef+"#b-b1", askRef, askRef+"#b-"+option[0])
		documents = append(documents, name, name, name, name)
	}

	for _, route := range testserver.ReferenceTargetsRoutes {
		statementsOf := func(set []string) []string {
			t.Helper()
			route.Read(t, handler, set, apitest.ListReadOptions{})
			counter.Take()
			response, members, _ := route.Read(t, handler, set, apitest.ListReadOptions{Counted: true})
			counted := counter.Take()
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s of %d references: status=%d body=%s", route.Path, len(set), response.Code, response.Body.String())
			}
			for index, member := range members {
				if member.Gone || member.Author == nil || member.DocumentName != documents[index] {
					t.Errorf("GET %s answered %s as %#v, want its author and the document name %q", route.Path, member.Ref, member, documents[index])
				}
			}
			return counted
		}
		one, both := statementsOf(references[:len(references)/2]), statementsOf(references)
		if len(one) == 0 || len(one) != len(both) {
			t.Errorf("GET %s made %d statements for the items of one project document and %d for those of two, want as many and at least one:\n%s\n\n%s",
				route.Path, len(one), len(both), strings.Join(apitest.RoundTripLines(one), "\n"), strings.Join(apitest.RoundTripLines(both), "\n"))
		}
	}
}
