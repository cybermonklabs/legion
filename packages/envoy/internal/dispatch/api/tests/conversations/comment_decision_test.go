//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	decidedWord = "zarquon"
	decidedSpec = "The " + decidedWord + " brown fox.\n\nThe second paragraph."
)

var decidedReplacements = map[string]string{"replace": "quick", "delete": "", "insert": decidedWord}

type decidedSuggestion struct {
	handler             http.Handler
	database            *store.Store
	documents           *docs.Service
	issue, artifact, id string
}

func newSuggestion(t *testing.T, kind string) decidedSuggestion {
	t.Helper()
	documents, handler, database := decisionServer(t, apptest.RegisterModules)
	return suggestionOn(t, documents, handler, database, decidedSpec, kind, decidedReplacements[kind], decidedWord)
}

func decisionServer(t *testing.T, register testserver.RegisterServer) (*docs.Service, http.Handler, *store.Store) {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true, Register: register})
	return deps.Docs.(*docs.Service), handler, database
}

func suggestionOn(t *testing.T, documents *docs.Service, handler http.Handler, database *store.Store, spec, kind, replacement string, runs ...string) decidedSuggestion {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A suggestion that is decided", spec)
	mark := "m-" + kind
	for _, run := range runs {
		apitest.WriteCraftedMark(t, database, documents, issue.PrimaryArtifactID, apitest.BrowserSuggestion(mark, "user:alice", kind), run)
	}
	f := decidedSuggestion{handler: handler, database: database, documents: documents, issue: issue.Key, artifact: issue.PrimaryArtifactID}
	f.id = f.comment(t, map[string]any{
		"body": "Change these words.", "anchor": map[string]any{"artifact": "spec", "mark_id": mark},
		"suggestion": map[string]string{"replace_with": replacement},
	})
	return f
}

func (f decidedSuggestion) comment(t *testing.T, input map[string]any) string {
	t.Helper()
	return apitest.CreateThreadComment(t, f.handler, f.issue, input, "alice").ID
}

func (f decidedSuggestion) written(t *testing.T) string {
	t.Helper()
	var held string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select concat_ws(' ', c.body, c.edited_at, c.resolved, c.resolved_at, c.deleted_at,
			'revision', (select revision from comment_block_state where comment_id = c.id),
			'events', (select count(*) from events where issue_key = c.issue_key))
		from comments c where c.id = $1::uuid
	`, f.id).Scan(&held); err != nil {
		t.Fatalf("read what comment %s holds: %v", f.id, err)
	}
	return held
}

func (f decidedSuggestion) stored(t *testing.T) string {
	t.Helper()
	var held string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select concat_ws(' ', c.body, c.edited_at is null, c.resolved, c.resolved_by, c.deleted_at is null, c.deleted_by,
			'revision', (select revision from comment_block_state where comment_id = c.id))
		from comments c where c.id = $1::uuid
	`, f.id).Scan(&held); err != nil {
		t.Fatalf("read what comment %s holds: %v", f.id, err)
	}
	return held
}

func wantWriteRecipients(t *testing.T, what string, answer map[string]any) {
	t.Helper()
	recipients, _ := answer["write_recipients"].(map[string]any)
	if events, _ := recipients["event_ids"].([]any); len(events) == 0 {
		t.Errorf("%s: write_recipients is %v, want the receivers of the event that the write made", what, answer["write_recipients"])
	}
}

func formerOf(item map[string]any) map[string]any {
	former := map[string]any{}
	for name, value := range item {
		former[name] = value
	}
	former["resolved"] = item["state"] == "resolved"
	delete(former, "state")
	return former
}

func (f decidedSuggestion) read(t *testing.T, include string) (read struct {
	Token  string                              `json:"token"`
	Blocks []apitest.DocumentPreconditionBlock `json:"blocks"`
}) {
	t.Helper()
	response := apitest.WantStatus(t, "read the document", apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/artifacts/"+f.artifact+"?include="+include, nil, "alice"), http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the document: %v", err)
	}
	return read
}

func (f decidedSuggestion) whole(t *testing.T) map[string]any {
	t.Helper()
	token := f.read(t, "text").Token
	if token == "" {
		t.Fatal("the document's read gives no token")
	}
	return map[string]any{"document": token}
}

func (f decidedSuggestion) blocks(t *testing.T, ids ...string) map[string]any {
	t.Helper()
	var named []apitest.DocumentPreconditionBlock
	for _, block := range f.read(t, "blocks").Blocks {
		if slices.Contains(ids, block.ID) {
			named = append(named, block)
		}
	}
	if len(named) != len(ids) {
		t.Fatalf("the document's read gives the blocks %v, want %v", named, ids)
	}
	return map[string]any{"blocks": named}
}

func (f decidedSuggestion) paragraphs(t *testing.T) []string {
	t.Helper()
	var ids []string
	for _, block := range f.read(t, "blocks").Blocks {
		ids = append(ids, block.ID)
	}
	return ids
}

func (f decidedSuggestion) text(t *testing.T) string {
	t.Helper()
	text, err := f.documents.Text(context.Background(), f.artifact)
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	return text
}

func (f decidedSuggestion) edit(t *testing.T, find, with string) {
	t.Helper()
	apitest.WantStatus(t, "edit "+find, apitest.EditDocument(t, f.handler, f.artifact, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": find, "with": with}},
	}), http.StatusOK)
}

func (f decidedSuggestion) decide(t *testing.T, body map[string]any, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+f.id+"/decision", body, login)
}

func (f decidedSuggestion) holds(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("%s, %d decisions, version %d, %q", f.written(t), f.decisions(t), apitest.LatestVersion(t, f.database, f.artifact).Number, f.text(t))
}

func (f decidedSuggestion) decisions(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.database.Pool.QueryRow(context.Background(), `
		select count(*) from events where payload->>'id' = $1 and type in ('suggestion.accepted', 'suggestion.rejected')
	`, f.id).Scan(&count); err != nil {
		t.Fatalf("count the decisions: %v", err)
	}
	return count
}

func (f decidedSuggestion) decided(t *testing.T, what string, body map[string]any) map[string]any {
	t.Helper()
	return apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, what, f.decide(t, body, "alice"), http.StatusOK))
}

func (f decidedSuggestion) refusedDecision(t *testing.T, what string, body map[string]any, login string, code apicode.Code) string {
	t.Helper()
	before := f.holds(t)
	response := f.decide(t, body, login)
	if got, _ := testserver.RefusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Errorf("%s: %d %s, want %d %s", what, response.Code, response.Body, code.Status(), code.Name())
	}
	if after := f.holds(t); after != before {
		t.Errorf("%s: the refused decision moved it from %q to %q", what, before, after)
	}
	return response.Body.String()
}

func acceptedOf(answer map[string]any) any {
	suggestion, _ := answer["suggestion"].(map[string]any)
	return suggestion["accepted"]
}

func decisionBody(decision string, precondition map[string]any) map[string]any {
	return map[string]any{"decision": decision, "precondition": precondition}
}

// TestADecisionNamesWhatWasReadWhereItNeedsIt decides a suggestion of each kind: with nothing that was read, with a token of
// the document as it was before an edit beside the suggestion, and with the token that it has now.
func TestADecisionNamesWhatWasReadWhereItNeedsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind, decision string
		needed         bool
		text           string
	}{
		{"replace", "accepted", true, "The quick brown fox."},
		{"delete", "accepted", true, "The  brown fox."},
		{"insert", "accepted", true, "The " + decidedWord + " brown fox."},
		{"insert", "rejected", true, "The  brown fox."},
		{"replace", "rejected", false, "The " + decidedWord + " brown fox."},
		{"delete", "rejected", false, "The " + decidedWord + " brown fox."},
	} {
		sent := map[string]func(now, before map[string]any) map[string]any{
			"the present token": func(now, _ map[string]any) map[string]any { return decisionBody(row.decision, now) },
		}
		if !row.needed {
			sent["nothing"] = func(map[string]any, map[string]any) map[string]any { return map[string]any{"decision": row.decision} }
			sent["an old token"] = func(_, before map[string]any) map[string]any { return decisionBody(row.decision, before) }
		}
		for read, body := range sent {
			t.Run(fmt.Sprintf("%s %s with %s", row.kind, row.decision, read), func(t *testing.T) {
				t.Parallel()
				f := newSuggestion(t, row.kind)
				before := f.whole(t)
				f.edit(t, "second", "other")
				now := f.whole(t)
				if row.needed {
					for what, body := range map[string]map[string]any{"nothing": {"decision": row.decision}, "null": {"decision": row.decision, "precondition": nil}} {
						said := f.refusedDecision(t, what, body, "alice", apicode.PreconditionRequired)
						for _, word := range []string{"precondition", "/api/v2/artifacts/{id}?include=text", "/api/v2/artifacts/{id}?include=blocks", "anchor.artifact_id"} {
							if !strings.Contains(said, word) {
								t.Errorf("%s: the refusal %s does not say %q", what, said, word)
							}
						}
					}
					stale := f.refusedDecision(t, "an old token", decisionBody(row.decision, before), "alice", apicode.PreconditionFailed)
					if !strings.Contains(stale, now["document"].(string)) {
						t.Errorf("the refusal %s does not give the present token %v", stale, now["document"])
					}
				}
				answer := f.decided(t, "the decision", body(now, before))
				if answer["id"] != f.id || answer["state"] != "resolved" || acceptedOf(answer) != (row.decision == "accepted") {
					t.Errorf("the decision answers %v, want the comment resolved and the suggestion %s", answer, row.decision)
				}
				if by, _ := answer["resolved_by"].(map[string]any); by["id"] != "alice" {
					t.Errorf("the thread is resolved by %v, want alice", answer["resolved_by"])
				}
				for _, member := range []string{"words_revision", "deliveries"} {
					if _, held := answer[member]; !held {
						t.Errorf("the answer has no %s", member)
					}
				}
				if _, held := answer["lost"]; held {
					t.Errorf("the answer says lost %v of a decision that stands", answer["lost"])
				}
				wantWriteRecipients(t, "the decision", answer)
				if text, want := f.text(t), row.text+"\n\nThe other paragraph.\n"; text != want {
					t.Errorf("the document reads %q, want %q", text, want)
				}
				if count := f.decisions(t); count != 1 {
					t.Errorf("%d decisions are recorded, want 1", count)
				}
			})
		}
	}
}

func TestADecisionIsHeldToTheBlocksOfItsSuggestion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, find, with string
		code             *apicode.Code
	}{
		{"a change beside the suggestion, in its block", "brown", "red", &apicode.PreconditionFailed},
		{"a change in another block", "second", "other", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newSuggestion(t, "replace")
			own := f.paragraphs(t)[0]
			read := f.blocks(t, own)
			f.edit(t, row.find, row.with)
			if row.code == nil {
				if answer := f.decided(t, "the accept", decisionBody("accepted", read)); acceptedOf(answer) != true {
					t.Errorf("the accept answers %v", answer)
				}
				return
			}
			said := f.refusedDecision(t, "the accept", decisionBody("accepted", read), "alice", *row.code)
			if now := f.blocks(t, own)["blocks"].([]apitest.DocumentPreconditionBlock)[0].Token; !strings.Contains(said, now) || !strings.Contains(said, own) {
				t.Errorf("the refusal %s does not give the block %s with its present token %s", said, own, now)
			}
		})
	}
}

// TestAnAcceptedInsertionIsHeldToItsWords changes the words of an insertion in an open editor after they were read. The accept
// takes only the mark away, and it says yes to words that its caller has not seen.
func TestAnAcceptedInsertionIsHeldToItsWords(t *testing.T) {
	t.Parallel()
	f := newSuggestion(t, "insert")
	read := f.whole(t)
	retypeSuggestedWords(t, f.documents, f.artifact, "m-insert", decidedWord, "other")
	response := f.decide(t, decisionBody("accepted", read), "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "PRECONDITION_FAILED" {
		t.Fatalf("the accept of words that changed: %d %s, want 409 PRECONDITION_FAILED", response.Code, response.Body)
	}
	if text := f.text(t); !strings.Contains(text, "other") || f.decisions(t) != 0 {
		t.Errorf("the refused accept left %q and %d decisions, want the words kept and none", text, f.decisions(t))
	}
	if answer := f.decided(t, "the accept after a second read", decisionBody("accepted", f.whole(t))); acceptedOf(answer) != true {
		t.Errorf("the accept after a second read answers %v", answer)
	}
}

// TestADecisionOverSeveralBlocksNamesEachOfThem rejects an insertion that stands in two paragraphs, which the reject joins.
func TestADecisionOverSeveralBlocksNamesEachOfThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, spec string
		spanned    []int
		left       string
	}{
		{"two paragraphs beside each other", "Intro paragraph.\n\nHelloQQ\n\nZZ world.", []int{1, 2}, "Intro paragraph.\n\nHello world.\n"},
		{"a rule between them, which holds nothing of it", "Intro paragraph.\n\nHelloQQ\n\n***\n\nZZ world.", []int{1, 3}, "Intro paragraph.\n\nHello\n\n---\n\n&#32;world.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			documents, handler, database := decisionServer(t, apptest.RegisterModules)
			f := suggestionOn(t, documents, handler, database, row.spec, "insert", "QQ ZZ", "QQ", "ZZ")
			ids := f.paragraphs(t)
			var spanned []string
			for _, index := range row.spanned {
				spanned = append(spanned, ids[index])
			}
			for index, left := range spanned {
				named := slices.Delete(slices.Clone(spanned), index, index+1)
				said := f.refusedDecision(t, "without block "+left, decisionBody("rejected", f.blocks(t, named...)), "alice", apicode.InvalidInput)
				if !strings.Contains(said, left) || !strings.Contains(said, "precondition") {
					t.Errorf("the refusal %s names neither the block %s nor the member", said, left)
				}
			}
			read := f.blocks(t, spanned...)
			f.edit(t, "world", "earth")
			if said := f.refusedDecision(t, "a change in the last block", decisionBody("rejected", read), "alice", apicode.PreconditionFailed); !strings.Contains(said, spanned[len(spanned)-1]) {
				t.Errorf("the refusal %s does not name the block that changed", said)
			}
			f.edit(t, "earth", "world")
			f.decided(t, "each block named", decisionBody("rejected", f.blocks(t, spanned...)))
			if text := f.text(t); text != row.left {
				t.Errorf("the document reads %q after the reject, want %q", text, row.left)
			}
		})
	}
}

func TestADecisionRefusesWhatItDoesNotTake(t *testing.T) {
	t.Parallel()
	f := newSuggestion(t, "replace")
	token := f.whole(t)["document"]
	block := map[string]any{"id": f.paragraphs(t)[0], "token": token}
	for what, row := range map[string]struct {
		body   map[string]any
		member string
	}{
		"no decision":                    {map[string]any{}, "decision"},
		"a state in place of a decision": {decisionBody("resolved", nil), "decision"},
		"a document and blocks":          {decisionBody("accepted", map[string]any{"document": token, "blocks": []any{block}}), "precondition"},
		"neither a document nor blocks":  {decisionBody("accepted", map[string]any{}), "precondition"},
		"a block without a token":        {decisionBody("accepted", map[string]any{"blocks": []any{map[string]any{"id": block["id"]}}}), "precondition"},
		"one block named twice":          {decisionBody("accepted", map[string]any{"blocks": []any{block, block}}), "precondition"},
	} {
		if said := f.refusedDecision(t, what, row.body, "alice", apicode.InvalidInput); !strings.Contains(said, row.member) {
			t.Errorf("%s: the refusal %s names no %s", what, said, row.member)
		}
	}

	plain, loose := f, f
	plain.id = f.comment(t, map[string]any{"body": "No suggestion."})
	for _, decision := range []string{"accepted", "rejected"} {
		plain.refusedDecision(t, decision+" on a comment without a suggestion", decisionBody(decision, f.whole(t)), "alice", apicode.InvalidInput)
	}
	direct := f
	direct.id = uuid.NewString()
	apitest.SeedSession(t, f.database, "s1", "TEST")
	apitest.SeedExec(t, f.database, "a text to an agent", `
		insert into comments (id, direct_session_id, author, body) values ($1::uuid, 's1', '{"kind":"user","id":"alice"}', 'Ready?')`, direct.id)
	for _, decision := range []string{"accepted", "rejected"} {
		direct.refusedDecision(t, decision+" on a text to an agent", decisionBody(decision, f.whole(t)), "alice", apicode.InvalidInput)
	}
	loose.id = f.comment(t, map[string]any{"body": "Say it another way.", "suggestion": map[string]string{"replace_with": "Other words."}})
	loose.refusedDecision(t, "the accept of a suggestion tied to no place", decisionBody("accepted", f.whole(t)), "alice", apicode.InvalidInput)
	if answer := loose.decided(t, "its reject", map[string]any{"decision": "rejected"}); acceptedOf(answer) != false || answer["state"] != "resolved" {
		t.Errorf("the reject of a suggestion tied to no place answers %v", answer)
	}

	deleted := f
	deleted.id = f.comment(t, map[string]any{"body": "Withdrawn.", "suggestion": map[string]string{"replace_with": "Other words."}})
	apitest.DeleteThreadComment(t, f.handler, deleted.id, "alice")
	deleted.refusedDecision(t, "a deleted suggestion", map[string]any{"decision": "rejected"}, "alice", apicode.CommentDeleted)

	for _, id := range []string{uuid.NewString(), "not-an-id"} {
		response := apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+id+"/decision", map[string]any{"decision": "accepted"}, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "COMMENT_NOT_FOUND" {
			t.Errorf("an accept of %s that names nothing that was read: %d %s, want 404 COMMENT_NOT_FOUND", id, response.Code, response.Body)
		}
	}
	unfit := apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+uuid.NewString()+"/decision", map[string]any{"decision": "postponed"}, "alice")
	if code, said := testserver.RefusalOf(t, unfit); unfit.Code != http.StatusBadRequest || code != "INVALID_INPUT" || !strings.Contains(said, "decision") {
		t.Errorf("a word that is no decision, on an id of no comment: %d %s, want 400 INVALID_INPUT of decision, before the comment is looked up", unfit.Code, unfit.Body)
	}

	apitest.WantStatus(t, "close the issue", apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v2/issues/"+f.issue, map[string]any{"status": "done"}, "alice"), http.StatusOK)
	f.refusedDecision(t, "an open suggestion on a closed issue", decisionBody("accepted", f.whole(t)), "alice", apicode.IssueClosed)
	before := loose.holds(t)
	if answer := loose.decided(t, "the same decision on a closed issue", map[string]any{"decision": "rejected"}); acceptedOf(answer) != false || loose.holds(t) != before {
		t.Errorf("the same decision on a closed issue answers %v and leaves %q, want it as it was, %q", answer, loose.holds(t), before)
	}
}

func TestADecisionWhoseDocumentIsMissingNamesTheDocument(t *testing.T) {
	t.Parallel()
	f := newSuggestion(t, "replace")
	f.id = f.comment(t, map[string]any{"body": "Say it another way.", "suggestion": map[string]string{"replace_with": "Other words."}})
	apitest.SeedExec(t, f.database, "anchor the suggestion to a document that has no row", `
		update comments set anchor = jsonb_build_object('artifact_id', $2::text, 'mark_id', 'mark-of-no-document', 'quote', 'First text.', 'version', 1, 'orphaned', false)
		where id = $1::uuid`, f.id, uuid.NewString())
	f.refusedDecision(t, "a reject", map[string]any{"decision": "rejected"}, "alice", apicode.ArtifactNotFound)
}

func TestADecisionOnWordsThatAreGoneSaysSo(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"accepted", "rejected"} {
		f := newSuggestion(t, "replace")
		if _, err := apitest.ReplaceDocumentText(f.database, f.documents, f.artifact, "Nothing of it.", model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("take the words away: %v", err)
		}
		response := f.decide(t, map[string]any{"decision": decision}, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "ANCHOR_ORPHANED" {
			t.Errorf("%s: %d %s, want 409 ANCHOR_ORPHANED", decision, response.Code, response.Body)
		}
		read := apitest.DecodeBody[map[string]any](t, apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/comments/"+f.id, nil, "alice"))
		if anchor, _ := read["anchor"].(map[string]any); anchor["orphaned"] != true || acceptedOf(read) != nil {
			t.Errorf("%s: the comment reads %v, want its anchor orphaned and the suggestion open", decision, read)
		}
	}
}

func TestADecidedSuggestionTakesTheSameDecisionFromItsDecider(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"accepted", "rejected"} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()
			f := newSuggestion(t, "replace")
			read, other := f.whole(t), map[string]string{"accepted": "rejected", "rejected": "accepted"}[decision]
			f.decided(t, "the decision", decisionBody(decision, read))
			again := func(what string) {
				t.Helper()
				before := f.holds(t)
				for _, body := range []map[string]any{{"decision": decision}, decisionBody(decision, read), decisionBody(decision, map[string]any{})} {
					if answer := f.decided(t, what, body); answer["state"] != "resolved" || acceptedOf(answer) != (decision == "accepted") {
						t.Errorf("%s: %v answers %v, want the suggestion %s", what, body, answer, decision)
					}
				}
				if after := f.holds(t); after != before {
					t.Errorf("%s: the same decision moved it from %q to %q", what, before, after)
				}
				for _, late := range []struct{ decision, login string }{{decision, "bob"}, {other, "alice"}, {other, "bob"}} {
					said := f.refusedDecision(t, what+": "+late.decision+" by "+late.login, decisionBody(late.decision, f.whole(t)), late.login, apicode.AlreadyActioned)
					if !strings.Contains(said, decision) {
						t.Errorf("%s: the refusal %s does not say that it is %s", what, said, decision)
					}
				}
			}
			again("decided")
			apitest.WantStatus(t, "open the thread again", apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+f.id+"/state", map[string]any{"state": "open"}, "alice"), http.StatusOK)
			again("its thread open again")
		})
	}
}

func TestADecisionThatNobodyIsRecordedForStands(t *testing.T) {
	t.Parallel()
	f := newSuggestion(t, "replace")
	if _, err := f.database.Pool.Exec(context.Background(), `
		update comments set resolved = true, suggestion = suggestion || '{"accepted": true}' where id = $1
	`, f.id); err != nil {
		t.Fatalf("decide with nobody recorded: %v", err)
	}
	before := f.holds(t)
	for _, login := range []string{"alice", "bob"} {
		if answer := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the same decision by "+login, f.decide(t, map[string]any{"decision": "accepted"}, login), http.StatusOK)); acceptedOf(answer) != true {
			t.Errorf("the same decision by %s answers %v", login, answer)
		}
		f.refusedDecision(t, "the other decision by "+login, map[string]any{"decision": "rejected"}, login, apicode.AlreadyActioned)
	}
	if after := f.holds(t); after != before {
		t.Errorf("the same decision moved it from %q to %q", before, after)
	}
}

func TestOneOfTwoDecisionsAtOnceStands(t *testing.T) {
	t.Parallel()
	for round := range 4 {
		for _, row := range []struct {
			name          string
			first, second struct{ decision, login string }
			both          bool
		}{
			{"an accept and the reject of somebody else", struct{ decision, login string }{"accepted", "alice"}, struct{ decision, login string }{"rejected", "bob"}, false},
			{"one accept sent twice", struct{ decision, login string }{"accepted", "alice"}, struct{ decision, login string }{"accepted", "alice"}, true},
		} {
			t.Run(fmt.Sprintf("%s, %d", row.name, round), func(t *testing.T) {
				t.Parallel()
				f := newSuggestion(t, "replace")
				read := f.whole(t)
				answers := make([]*httptest.ResponseRecorder, 2)
				var sent sync.WaitGroup
				for index, decision := range []struct{ decision, login string }{row.first, row.second} {
					sent.Go(func() { answers[index] = f.decide(t, decisionBody(decision.decision, read), decision.login) })
				}
				sent.Wait()
				taken := 0
				for _, answer := range answers {
					code, _ := testserver.RefusalOf(t, answer)
					switch {
					case answer.Code == http.StatusOK:
						taken++
					case answer.Code != http.StatusConflict || code != "ALREADY_ACTIONED":
						t.Errorf("one of the two answers %d %s, want 200 or 409 ALREADY_ACTIONED", answer.Code, answer.Body)
					}
				}
				if want := map[bool]int{true: 2, false: 1}[row.both]; taken != want {
					t.Errorf("%d of the two are taken, want %d", taken, want)
				}
				if count := f.decisions(t); count != 1 {
					t.Errorf("%d decisions are recorded, want 1", count)
				}
				if read := apitest.DecodeBody[map[string]any](t, apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/comments/"+f.id, nil, "alice")); (acceptedOf(read) == true) != strings.Contains(f.text(t), "quick") {
					t.Errorf("the suggestion reads accepted %v, and the document %q", acceptedOf(read), f.text(t))
				}
			})
		}
	}
}

type textTakenOnceWritten struct {
	testserver.ContentWriteRecorder
	take func()
}

func (d *textTakenOnceWritten) Join(ctx context.Context, tx pgx.Tx) (context.Context, *docs.Ledger) {
	joined, ledger := d.Service.Join(ctx, tx)
	if d.take != nil {
		ledger.AfterPublish(d.take)
		d.take = nil
	}
	return joined, ledger
}

// TestAnAcceptWhoseTextIsGoneAgainSaysSo takes the paragraph away in an open editor, after the accept is written and before
// Dispatch looks whether the document still holds its text.
func TestAnAcceptWhoseTextIsGoneAgainSaysSo(t *testing.T) {
	t.Parallel()
	taking := &textTakenOnceWritten{}
	documents, handler, database := decisionServer(t, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		taking.ContentWriteRecorder = deps.Docs.(testserver.ContentWriteRecorder)
		deps.Docs = taking
		return apptest.RegisterModules(mux, lifetime, deps)
	})
	f := suggestionOn(t, documents, handler, database, decidedSpec, "replace", "quick", decidedWord)
	peer := apitest.ConnectBrowserPeer(t, documents, f.artifact)
	testcleanup.Add(t, peer.Close)
	taking.take = func() {
		peer.Edit(t, func(tree *pmdoc.Node) error {
			tree.Children = slices.Delete(tree.Children, 0, 1)
			return nil
		})
		peer.Barrier(t)
	}
	key, body := uuid.NewString(), decisionBody("accepted", f.whole(t))
	for _, what := range []string{"the accept", "the accept sent again under its key"} {
		answer := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, what,
			apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/comments/"+f.id+"/decision", body, "alice", key), http.StatusOK))
		if answer["lost"] != true || acceptedOf(answer) != true {
			t.Errorf("%s answers lost %v and accepted %v, want both true", what, answer["lost"], acceptedOf(answer))
		}
	}
	if text := f.text(t); strings.Contains(text, "quick") {
		t.Errorf("the document reads %q, want the accepted text gone", text)
	}
}

func TestADecisionAnswersItsKeyAgainWithTheCommentAsItIs(t *testing.T) {
	t.Parallel()
	f := newSuggestion(t, "replace")
	key, body := uuid.NewString(), decisionBody("accepted", f.whole(t))
	send := func(body map[string]any) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+f.id+"/decision", body, "alice", key)
	}
	apitest.WantStatus(t, "the accept", send(body), http.StatusOK)
	apitest.WantStatus(t, "a later text", apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/comments/"+f.id, map[string]any{"body": "Changed since."}, "alice"), http.StatusOK)
	before := f.holds(t)
	again := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the accept again", send(body), http.StatusOK))
	if again["id"] != f.id || again["body"] != "Changed since." || acceptedOf(again) != true {
		t.Errorf("the repeat answers %v, want the comment as it is now", again)
	}
	if after := f.holds(t); after != before {
		t.Errorf("the repeat moved it from %q to %q", before, after)
	}
	other := send(map[string]any{"decision": "rejected"})
	if code, _ := testserver.RefusalOf(t, other); other.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Errorf("the key with another decision answers %d %s, want 422 KEY_REUSED", other.Code, other.Body)
	}

	apitest.DeleteThreadComment(t, f.handler, f.id, "alice")
	before = f.holds(t)
	late := send(body)
	if code, _ := testserver.RefusalOf(t, late); code != "ANSWER_NOT_KEPT" {
		t.Errorf("the repeat after the comment was deleted answers %d %s, want ANSWER_NOT_KEPT", late.Code, late.Body)
	}
	if after := f.holds(t); after != before {
		t.Errorf("the repeat after the delete moved it from %q to %q", before, after)
	}
}

// TestADecisionThatAnInstallOvertakesIsWrittenOnce installs another block schema at the first commit of an accept. The accept
// is written again under that schema, and leaves one version and one event.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestADecisionThatAnInstallOvertakesIsWrittenOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	f := newSuggestion(t, "replace")
	read, version := f.whole(t), apitest.LatestVersion(t, f.database, f.artifact).Number
	commits := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	answer := f.decided(t, "the accept", decisionBody("accepted", read))
	if commits.Load() < 2 {
		t.Errorf("the accept asked for a commit %d times, want the one that the install overtook and another", commits.Load())
	}
	if acceptedOf(answer) != true || f.decisions(t) != 1 || !strings.Contains(f.text(t), "quick") {
		t.Errorf("the accept answers %v and leaves %d decisions and %q", answer, f.decisions(t), f.text(t))
	}
	if now := apitest.LatestVersion(t, f.database, f.artifact).Number; now != version+1 {
		t.Errorf("the document stands at version %d, want the one after %d", now, version)
	}
}

func (f decidedSuggestion) leaves(t *testing.T) string {
	t.Helper()
	var events, versions string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select (select string_agg(type, ' ' order by id) from events where issue_key = $1),
			(select string_agg(concat_ws(':', number, summary, accepted_from is null), ' ' order by number) from artifact_versions where artifact_id = $2)
	`, f.issue, f.artifact).Scan(&events, &versions); err != nil {
		t.Fatalf("read the events and the versions: %v", err)
	}
	return fmt.Sprintf("%s\n %s\n %s\n %q", f.stored(t), events, versions, f.text(t))
}

// TestADecisionDiffersFromTheOlderAddressesAsNamed decides one suggestion at an older address and its copy at this one. What is
// stored is the same. The answers differ in the members that are named here, and in the refusals at the end.
func TestADecisionDiffersFromTheOlderAddressesAsNamed(t *testing.T) {
	t.Parallel()
	state := func(state string) map[string]any { return map[string]any{"state": state} }
	for _, row := range []struct {
		name, kind, method, path string
		body                     map[string]any
		decision                 string
	}{
		{"accept at /api/v1", "replace", http.MethodPost, "/api/v1/comments/%/accept", nil, "accepted"},
		{"accept of an insertion at /api/v1", "insert", http.MethodPost, "/api/v1/comments/%/accept", nil, "accepted"},
		{"accepted as a state", "replace", http.MethodPut, "/api/v2/comments/%/state", state("accepted"), "accepted"},
		{"reject at /api/v1", "replace", http.MethodPost, "/api/v1/comments/%/reject", nil, "rejected"},
		{"reject of an insertion at /api/v1", "insert", http.MethodPost, "/api/v1/comments/%/reject", nil, "rejected"},
		{"rejected as a state", "delete", http.MethodPut, "/api/v2/comments/%/state", state("rejected"), "rejected"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			former, f := newSuggestion(t, row.kind), newSuggestion(t, row.kind)
			old := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, row.name, apitest.DispatchRequest(t, former.handler, row.method,
				strings.ReplaceAll(row.path, "%", former.id), row.body, "alice"), http.StatusOK))
			now := formerOf(f.decided(t, "the decision", decisionBody(row.decision, f.whole(t))))
			for _, member := range []string{"author", "body", "reply_to", "ask_id", "resolved", "resolved_by", "deleted_at", "deleted_by", "suggestion"} {
				if got, want := fmt.Sprint(now[member]), fmt.Sprint(old[member]); got != want {
					t.Errorf("%s is %s now, and %s at the older address", member, got, want)
				}
			}
			if lost, told := old["lost"]; told != (row.decision == "accepted") || told && lost != false {
				t.Errorf("the older address answers lost %v (told %v), want false of each accept", lost, told)
			}
			if got, want := strings.ReplaceAll(f.leaves(t), f.issue, former.issue), former.leaves(t); got != want {
				t.Errorf("the decision leaves\n %s\nand the older address\n %s", got, want)
			}
		})
	}

	f := newSuggestion(t, "replace")
	apitest.WantStatus(t, "the accept", apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+f.id+"/accept", nil, "alice"), http.StatusOK)
	f.decided(t, "the same accept here", map[string]any{"decision": "accepted"})
	for name, row := range map[string]struct {
		input     map[string]any
		withdrawn bool
		old, now  apicode.Code
	}{
		"no suggestion": {map[string]any{"body": "Plain."}, false, apicode.InvalidSuggestion, apicode.InvalidInput},
		"deleted":       {map[string]any{"body": "Gone.", "suggestion": map[string]string{"replace_with": "Other."}}, true, apicode.PostDeleted, apicode.CommentDeleted},
	} {
		id := f.comment(t, row.input)
		if row.withdrawn {
			apitest.DeleteThreadComment(t, f.handler, id, "alice")
		}
		old := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+id+"/reject", nil, "alice")
		now := apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+id+"/decision", map[string]any{"decision": "rejected"}, "alice")
		was, _ := testserver.RefusalOf(t, old)
		is, _ := testserver.RefusalOf(t, now)
		if old.Code != row.old.Status() || was != row.old.Name() || now.Code != row.now.Status() || is != row.now.Name() {
			t.Errorf("%s: %d %s at the older address and %d %s here, want %s and %s", name, old.Code, was, now.Code, is, row.old.Name(), row.now.Name())
		}
	}
	twice := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+f.id+"/accept", nil, "alice")
	if code, _ := testserver.RefusalOf(t, twice); twice.Code != http.StatusConflict || code != "ALREADY_ACTIONED" {
		t.Errorf("/api/v1 answers the same accept again %d %s, want its 409 ALREADY_ACTIONED kept", twice.Code, twice.Body)
	}
}
