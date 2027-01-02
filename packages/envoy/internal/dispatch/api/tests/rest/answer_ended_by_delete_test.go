//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

func TestAKeyedRepeatOfAnAnswerADeleteEndedGivesNoPartOfTheDeletedText(t *testing.T) {
	t.Parallel()
	_, handler, _ := testserver.BrowserDocumentService(t)
	holder := apitest.CreateInteractionIssue(t, handler, "TEST", "Posts the census deletes", "alpha bravo charlie")
	asker := testserver.CreateProjectIssue(t, handler, "TEST", "Where the census asks", "delta echo foxtrot")
	notes := testserver.CreateProjectDocument(t, handler, "TEST", "Census notes", "# Census notes\n\nGolf hotel india.\n")
	asked := func(match string) string { return "Should the " + match + " calibration change?" }

	commented := func(t *testing.T, match, phrase string) func(*httptest.ResponseRecorder) {
		comment := apitest.CreateThreadComment(t, handler, holder.Key, map[string]any{"body": match + " calibration drifted, " + phrase + "."}, "alice")
		return func(*httptest.ResponseRecorder) { apitest.DeleteThreadComment(t, handler, comment.ID, "alice") }
	}
	withdrawCreated := func(t *testing.T, path string) func(*httptest.ResponseRecorder) {
		return func(first *httptest.ResponseRecorder) {
			id := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, first).ID
			if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, path+id, nil, "alice"); deleted.Code != http.StatusOK {
				t.Fatalf("delete %s%s: status=%d body=%s", path, id, deleted.Code, deleted.Body.String())
			}
		}
	}
	decision := func(match, block string) map[string]any {
		return apitest.InsertAtEnd(":::ask{#" + block + "}\n" + asked(match) + "\n:::")
	}

	rows := []struct {
		route                      string
		recovered, carries, afresh bool
		upload, advisedAnew        bool
		write                      func(t *testing.T, letter, match, phrase string) (send func(key string) *httptest.ResponseRecorder, withdraw func(first *httptest.ResponseRecorder))
	}{
		{route: "POST /api/v1/projects/{key}/related, a comment it finds", write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/projects/TEST/related", map[string]any{"title": match + " calibration", "keywords_only": true}), withdraw
		}},
		{route: "POST /api/v1/projects/{key}/related, a message it finds", write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			message := apitest.CreateIssueMessage(t, handler, holder.Key, map[string]any{"body": match + " calibration drifted, " + phrase + "."}, "alice")
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/projects/TEST/related", map[string]any{"title": match + " calibration", "keywords_only": true}),
				func(*httptest.ResponseRecorder) { apitest.DeleteIssueMessage(t, handler, message.ID, "alice") }
		}},
		{route: "POST /api/v1/issues", write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "TEST", "title": match + " calibration review"}), withdraw
		}},
		{route: "POST /api/v1/issues/{key}/asks", recovered: true, carries: true, advisedAnew: true, write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/issues/"+asker+"/asks", map[string]any{"question": asked(match)}), withdraw
		}},
		{route: "POST /api/v1/artifacts/{id}/asks", recovered: true, carries: true, advisedAnew: true, write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/asks", map[string]any{"question": asked(match)}), withdraw
		}},
		{route: "POST /api/v2/issues/{key}/asks", recovered: true, carries: true, advisedAnew: true, write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v2/issues/"+asker+"/asks", map[string]any{"question": asked(match)}), withdraw
		}},
		{route: "POST /api/v2/artifacts/{id}/asks", recovered: true, carries: true, advisedAnew: true, write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v2/artifacts/"+notes.ID+"/asks", map[string]any{"question": asked(match)}), withdraw
		}},
		{route: "POST /api/v2/asks, on an issue", recovered: true, carries: true, advisedAnew: true, write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v2/asks", map[string]any{"issue": asker, "question": asked(match)}), withdraw
		}},
		{route: "POST /api/v2/asks, on a document", recovered: true, carries: true, advisedAnew: true, write: func(t *testing.T, _, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v2/asks", map[string]any{"artifact": notes.ID, "question": asked(match)}), withdraw
		}},
		{route: "POST /api/v1/artifacts/{id}/edits", write: func(t *testing.T, letter, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			spec := apitest.DecodeBody[struct {
				PrimaryArtifactID string `json:"primary_artifact_id"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+asker, nil, "alice")).PrimaryArtifactID
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", decision(match, "census-"+letter)), withdraw
		}},
		{route: "POST /api/v1/issues/{key}/artifacts/{slug}/edits", write: func(t *testing.T, letter, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/issues/"+asker+"/artifacts/spec/edits", decision(match, "census-"+letter)), withdraw
		}},
		{route: "POST /api/v1/projects/{key}/artifacts/{slug}/edits", write: func(t *testing.T, letter, match, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			withdraw := commented(t, match, phrase)
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/projects/TEST/artifacts/"+notes.Slug+"/edits", decision(match, "census-"+letter)), withdraw
		}},
		{route: "PATCH /api/v1/artifacts/{id}", write: func(t *testing.T, letter, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			document := testserver.UploadIssueDocument(t, handler, holder.Key, "renamed-"+letter+".md", "alpha bravo charlie")
			comment := testserver.AcceptSuggestion(t, handler, "/api/v1/issues/"+holder.Key+"/comments", document.Slug, "Say this instead, "+phrase+".", "alpha", "omega")
			return apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/artifacts/"+document.ID, map[string]any{"name": "renamed-" + letter + "-again.md"}),
				func(*httptest.ResponseRecorder) { apitest.DeleteThreadComment(t, handler, comment, "alice") }
		}},
		{route: "POST /api/v1/issues/{key}/artifacts, to an existing document", recovered: true, carries: true, upload: true, write: func(t *testing.T, letter, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			name := "uploaded-" + letter + ".md"
			document := testserver.UploadIssueDocument(t, handler, holder.Key, name, "alpha bravo charlie")
			comment := testserver.AcceptSuggestion(t, handler, "/api/v1/issues/"+holder.Key+"/comments", document.Slug, "Say this instead, "+phrase+".", "alpha", "omega")
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/issues/"+holder.Key+"/artifacts", map[string]any{"name": name, "content": "alpha bravo charlie delta", "precondition": apitest.UploadBase(t, handler, document.ID)}),
				func(*httptest.ResponseRecorder) { apitest.DeleteThreadComment(t, handler, comment, "alice") }
		}},
		{route: "POST /api/v1/projects/{key}/artifacts, to an existing document", recovered: true, carries: true, upload: true, write: func(t *testing.T, letter, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			name := "Ledger " + letter
			document := testserver.CreateProjectDocument(t, handler, "TEST", name, "# Ledger\n\nkilo lima mike\n")
			comment := testserver.AcceptSuggestion(t, handler, "/api/v1/artifacts/"+document.ID+"/comments", document.Slug, "Say this instead, "+phrase+".", "kilo", "november")
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{"name": name, "content": "# Ledger\n\nkilo lima mike oscar\n", "precondition": apitest.UploadBase(t, handler, document.ID)}),
				func(*httptest.ResponseRecorder) { apitest.DeleteThreadComment(t, handler, comment, "alice") }
		}},
		{route: "PUT /api/v2/comments/{id}/body", write: func(t *testing.T, _, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, holder.Key, map[string]any{"body": "A census comment's first words."}, "alice")
			_, etag := testserver.CommentBodyRead(t, handler, comment.ID)
			return func(key string) *httptest.ResponseRecorder {
				request := apitest.CommentBodyPutRequest(t, comment.ID, "alice", []string{etag}, map[string]any{"body": "A census comment saved over the body read, " + phrase + "."})
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}, withdrawCreated(t, "/api/v1/comments/")
		}},
		{route: "POST /api/v1/issues/{key}/comments", recovered: true, carries: true, write: func(t *testing.T, _, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/issues/"+holder.Key+"/comments", map[string]any{"body": "A census comment, " + phrase + "."}),
				withdrawCreated(t, "/api/v1/comments/")
		}},
		{route: "POST /api/v1/issues/{key}/comments, a reply to a block", recovered: true, carries: true, afresh: true, write: func(t *testing.T, _, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			parent := apitest.CreateThreadComment(t, handler, holder.Key, map[string]any{"body": "A census parent, " + phrase + "."}, "alice")
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/issues/"+holder.Key+"/comments", map[string]any{"body": "An answer.", "reply_to": parent.ID, "reply_to_block": "b1"}),
				func(*httptest.ResponseRecorder) { apitest.DeleteThreadComment(t, handler, parent.ID, "alice") }
		}},
		{route: "POST /api/v1/artifacts/{id}/comments", recovered: true, write: func(t *testing.T, _, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/comments", map[string]any{"body": "A census document comment, " + phrase + "."}),
				withdrawCreated(t, "/api/v1/comments/")
		}},
		{route: "POST /api/v1/issues/{key}/messages", recovered: true, carries: true, write: func(t *testing.T, _, _, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/issues/"+holder.Key+"/messages", map[string]any{"body": "A census message, " + phrase + "."}),
				withdrawCreated(t, "/api/v1/messages/")
		}},
	}
	for index, row := range rows {
		t.Run(row.route, func(t *testing.T) {
			letter := string(rune('a' + index))
			match, phrase := "quokkaledger"+letter, "zarquonended"+letter
			key := "ended-by-delete-" + letter
			send, withdraw := row.write(t, letter, match, phrase)
			first := send(key)
			if first.Code < 200 || first.Code > 299 || !strings.Contains(first.Body.String(), phrase) {
				t.Fatalf("the first write: status=%d body=%s, want a success holding %q, so this row can fail",
					first.Code, first.Body.String(), phrase)
			}

			withdraw(first)

			again := send(key)
			if again.Code != first.Code || again.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the repeat: status=%d %s=%q body=%s, want the first answer's %d, replayed",
					again.Code, contracts.IdempotencyReplayedHeader, again.Header().Get(contracts.IdempotencyReplayedHeader),
					again.Body.String(), first.Code)
			}
			if strings.Contains(again.Body.String(), phrase) {
				t.Fatalf("the repeat after the delete gives the deleted text %q: %s", phrase, again.Body.String())
			}
			var firstMembers, againMembers map[string]json.RawMessage
			if err := json.Unmarshal(first.Body.Bytes(), &firstMembers); err != nil {
				t.Fatalf("decode the first answer: %v", err)
			}
			if err := json.Unmarshal(again.Body.Bytes(), &againMembers); err != nil {
				t.Fatalf("decode the repeat: %v", err)
			}
			if !row.recovered {
				var refusal struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(again.Body.Bytes(), &refusal); err != nil || refusal.Code != contracts.IdempotencyAnswerNotKept {
					t.Fatalf("the repeat answers %s, want %s: the key no longer holds an answer it can give", again.Body.String(), contracts.IdempotencyAnswerNotKept)
				}
				return
			}
			if row.upload {
				landed := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, first)
				repeat := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, again)
				if repeat.Artifact.ID != landed.Artifact.ID || repeat.Version.Number != landed.Version.Number {
					t.Fatalf("the repeat answers artifact %q version %d, want %q version %d",
						repeat.Artifact.ID, repeat.Version.Number, landed.Artifact.ID, landed.Version.Number)
				}
			} else if string(againMembers["id"]) != string(firstMembers["id"]) {
				t.Fatalf("the repeat answers %s, want %s, what the write made", againMembers["id"], firstMembers["id"])
			}
			carried := false
			for _, name := range core.ReplayKeptMembersForTest {
				value, kept := firstMembers[name]
				carried = carried || kept
				switch still, present := againMembers[name]; {
				case row.advisedAnew && name == "advice":
					if !present || string(still) == string(value) {
						t.Fatalf("the repeat answers the advice %s, want advice made without the answer the delete ended, not %s", still, value)
					}
					askedWithoutTheDeleted(t, first, again)
				case row.afresh && kept && string(still) != string(value):
					t.Fatalf("the repeat answers the first answer's %s as %s, want %s: the delete withdrew nothing of it", name, still, value)
				case !row.afresh && present:
					t.Fatalf("the repeat keeps the first answer's %s (%s) from an answer the delete ended", name, still)
				}
			}
			if carried != row.carries {
				t.Fatalf("the first answer carries a member of %v: %t, want %t: %s", core.ReplayKeptMembersForTest, carried, row.carries, first.Body.String())
			}
		})
	}
}

type askAdvised struct {
	Question string `json:"question"`
	Advice   struct {
		Suggestions *struct {
			Outcome string          `json:"outcome"`
			Related json.RawMessage `json:"related"`
			Missing string          `json:"missing"`
		} `json:"suggestions"`
	} `json:"advice"`
}

func askedWithoutTheDeleted(t *testing.T, first, again *httptest.ResponseRecorder) {
	t.Helper()
	asked, repeat := apitest.DecodeBody[askAdvised](t, first), apitest.DecodeBody[askAdvised](t, again)
	var listed []struct {
		ID string `json:"id"`
	}
	if asked.Advice.Suggestions != nil {
		_ = json.Unmarshal(asked.Advice.Suggestions.Related, &listed)
	}
	if asked.Question == "" || len(listed) == 0 || listed[0].ID == "" {
		t.Fatalf("the first answer: %s, want its question and a related item, so this row can fail", first.Body.String())
	}
	if repeat.Question != asked.Question {
		t.Fatalf("the repeat asks %q, want the question asked, %q", repeat.Question, asked.Question)
	}
	made := repeat.Advice.Suggestions
	if made == nil || string(made.Related) != "[]" || made.Outcome != searchkit.RelatedNotMade || made.Missing != searchkit.ReplayedSuggestions().Missing {
		t.Fatalf("the repeat's suggestions: %s, want no related item, %q, and why none was made: %q",
			again.Body.String(), searchkit.RelatedNotMade, searchkit.ReplayedSuggestions().Missing)
	}
	for _, item := range listed {
		if strings.Contains(again.Body.String(), item.ID) {
			t.Fatalf("the repeat names %s, which its first answer listed as related and a delete ended: %s", item.ID, again.Body.String())
		}
	}
}

func TestADeleteEndsAKeptAnswerWhateverTimeItBegan(t *testing.T) {
	t.Parallel()
	_, handler, database := testserver.BrowserDocumentService(t)
	holder := apitest.CreateInteractionIssue(t, handler, "TEST", "Posts deleted before the key", "alpha bravo charlie")
	related := func(t *testing.T, match string) func(string) *httptest.ResponseRecorder {
		return func(key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/related",
				map[string]any{"title": match + " calibration", "keywords_only": true}, "alice", key)
		}
	}

	rows := []struct {
		arm   string
		write func(t *testing.T, letter, phrase string) (send func(key string) *httptest.ResponseRecorder, withdraw func() (table, id string))
	}{
		{"a comment the answer names: a related-item check that finds it", func(t *testing.T, letter, phrase string) (func(string) *httptest.ResponseRecorder, func() (string, string)) {
			match := "quokkabackdated" + letter
			comment := apitest.CreateThreadComment(t, handler, holder.Key, map[string]any{"body": match + " calibration drifted, " + phrase + "."}, "alice")
			return related(t, match), func() (string, string) {
				apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				return "comments", comment.ID
			}
		}},
		{"a message the answer names: a related-item check that finds it", func(t *testing.T, letter, phrase string) (func(string) *httptest.ResponseRecorder, func() (string, string)) {
			match := "quokkabackdated" + letter
			message := apitest.CreateIssueMessage(t, handler, holder.Key, map[string]any{"body": match + " calibration drifted, " + phrase + "."}, "alice")
			return related(t, match), func() (string, string) {
				apitest.DeleteIssueMessage(t, handler, message.ID, "alice")
				return "messages", message.ID
			}
		}},
		{"a version a delete renamed: a rename of the document an accept named a version of", func(t *testing.T, letter, phrase string) (func(string) *httptest.ResponseRecorder, func() (string, string)) {
			document := testserver.UploadIssueDocument(t, handler, holder.Key, "backdated-"+letter+".md", "alpha bravo charlie")
			comment := testserver.AcceptSuggestion(t, handler, "/api/v1/issues/"+holder.Key+"/comments", document.Slug, "Say this instead, "+phrase+".", "alpha", "omega")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+document.ID,
						map[string]any{"name": "backdated-" + letter + "-again.md"}, "alice", key)
				}, func() (string, string) {
					apitest.DeleteThreadComment(t, handler, comment, "alice")
					return "comments", comment
				}
		}},
	}
	for index, row := range rows {
		t.Run(row.arm, func(t *testing.T) {
			letter := string(rune('a' + index))
			phrase := "zarquonbackdated" + letter
			key := "backdated-delete-" + letter
			send, withdraw := row.write(t, letter, phrase)
			first := send(key)
			if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), phrase) {
				t.Fatalf("the first write: status=%d body=%s, want 200 holding %q, so this row can fail",
					first.Code, first.Body.String(), phrase)
			}

			table, id := withdraw()
			ctx := context.Background()
			moved, err := database.Pool.Exec(ctx, `update `+table+` set deleted_at = deleted_at - interval '1 hour' where id = $1`, id)
			if err != nil || moved.RowsAffected() != 1 {
				t.Fatalf("move the deleted_at of %s %s an hour back: %v (%d rows)", table, id, err, moved.RowsAffected())
			}
			var before bool
			if err := database.Pool.QueryRow(ctx, `
				select p.deleted_at < k.created_at from `+table+` p, request_keys k
				where p.id = $1 and k.idempotency_key = $2
			`, id, key).Scan(&before); err != nil || !before {
				t.Fatalf("the deleted_at of %s %s is before the key's created_at: %t (%v), want true", table, id, before, err)
			}

			again := send(key)
			if again.Code != first.Code || again.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the repeat: status=%d %s=%q body=%s, want the first answer's %d, replayed",
					again.Code, contracts.IdempotencyReplayedHeader, again.Header().Get(contracts.IdempotencyReplayedHeader),
					again.Body.String(), first.Code)
			}
			if strings.Contains(again.Body.String(), phrase) {
				t.Fatalf("the repeat after a delete that began before the key gives the deleted text %q: %s", phrase, again.Body.String())
			}
			var refusal struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(again.Body.Bytes(), &refusal); err != nil || refusal.Code != contracts.IdempotencyAnswerNotKept {
				t.Fatalf("the repeat answers %s, want %s: the key no longer holds an answer it can give", again.Body.String(), contracts.IdempotencyAnswerNotKept)
			}
		})
	}
}

func TestAConditionalReadAfterADeleteAnswersWithoutTheDeletedText(t *testing.T) {
	t.Parallel()
	_, handler, _ := testserver.BrowserDocumentService(t)
	holder := apitest.CreateInteractionIssue(t, handler, "TEST", "Posts the reads quote", "alpha bravo charlie")
	citer := testserver.CreateProjectIssue(t, handler, "TEST", "The issue that cites", "delta echo foxtrot")

	cited := func(t *testing.T, letter, phrase string) func() {
		document := testserver.UploadIssueDocument(t, handler, holder.Key, "cited-"+letter+".md", "alpha bravo charlie")
		comment := testserver.AcceptSuggestion(t, handler, "/api/v1/issues/"+holder.Key+"/comments", document.Slug, "Say this instead, "+phrase+".", "alpha", "omega")
		apitest.CreateThreadComment(t, handler, citer, map[string]any{"body": "See dispatch://" + holder.Key + "/artifact/" + document.Slug}, "alice")
		return func() { apitest.DeleteThreadComment(t, handler, comment, "alice") }
	}

	rows := []struct {
		read  string
		write func(t *testing.T, letter, phrase string) (target string, withdraw func())
	}{
		{"GET /api/v1/issues/{key}/references", func(t *testing.T, letter, phrase string) (string, func()) {
			return "/api/v1/issues/" + citer + "/references", cited(t, letter, phrase)
		}},
		{"GET /api/v1/issues/{key}/references?versions=latest", func(t *testing.T, letter, phrase string) (string, func()) {
			return "/api/v1/issues/" + citer + "/references?versions=latest", cited(t, letter, phrase)
		}},
		{"GET /api/v1/issues/{key}/comments", func(t *testing.T, _, phrase string) (string, func()) {
			comment := apitest.CreateThreadComment(t, handler, holder.Key, map[string]any{"body": "A listed comment, " + phrase + "."}, "alice")
			return "/api/v1/issues/" + holder.Key + "/comments", func() { apitest.DeleteThreadComment(t, handler, comment.ID, "alice") }
		}},
		{"GET /api/v1/artifacts/{id}/comments", func(t *testing.T, letter, phrase string) (string, func()) {
			document := testserver.CreateProjectDocument(t, handler, "TEST", "Listed "+letter, "# Listed\n\nkilo lima mike\n")
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
				map[string]any{"body": "A listed document comment, " + phrase + "."}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("comment on %s: status=%d body=%s", document.Name, created.Code, created.Body.String())
			}
			id := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, created).ID
			return "/api/v1/artifacts/" + document.ID + "/comments", func() { apitest.DeleteThreadComment(t, handler, id, "alice") }
		}},
		{"GET /api/v1/issues/{key}/events", func(t *testing.T, _, phrase string) (string, func()) {
			issue := testserver.CreateProjectIssue(t, handler, "TEST", "A feed of its own", "golf hotel india")
			comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "A logged comment, " + phrase + "."}, "alice")
			return "/api/v1/issues/" + issue + "/events", func() { apitest.DeleteThreadComment(t, handler, comment.ID, "alice") }
		}},
		{"GET /api/v2/comments/{id}/body", func(t *testing.T, _, phrase string) (string, func()) {
			comment := apitest.CreateThreadComment(t, handler, holder.Key, map[string]any{"body": "An edited comment's words, " + phrase + "."}, "alice")
			return "/api/v2/comments/" + comment.ID + "/body", func() { apitest.DeleteThreadComment(t, handler, comment.ID, "alice") }
		}},
	}
	read := func(target, etag string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for index, row := range rows {
		t.Run(row.read, func(t *testing.T) {
			letter := string(rune('a' + index))
			phrase := "zarquonconditional" + letter
			target, withdraw := row.write(t, letter, phrase)
			first := read(target, "")
			etag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || etag == "" || !strings.Contains(first.Body.String(), phrase) {
				t.Fatalf("the first read: status=%d ETag=%q body=%s, want 200 under an ETag holding %q, so this row can fail",
					first.Code, etag, first.Body.String(), phrase)
			}

			withdraw()

			again := read(target, etag)
			if again.Code != http.StatusOK || again.Header().Get("ETag") == etag {
				t.Fatalf("the read under the ETag given before the delete: status=%d ETag=%q (was %q), want 200 under a new ETag",
					again.Code, again.Header().Get("ETag"), etag)
			}
			if strings.Contains(again.Body.String(), phrase) {
				t.Fatalf("the read after the delete gives the deleted text %q: %s", phrase, again.Body.String())
			}
		})
	}
}

func TestAReferencesReadAfterACitedDocumentIsRenamedAnswersTheNewName(t *testing.T) {
	t.Parallel()
	_, handler, _ := testserver.BrowserDocumentService(t)
	holder := apitest.CreateInteractionIssue(t, handler, "TEST", "Documents the references cite", "alpha bravo charlie")
	citer := testserver.CreateProjectIssue(t, handler, "TEST", "The issue that cites", "delta echo foxtrot")
	for index, variant := range []struct{ read, query string }{
		{"GET /api/v1/issues/{key}/references", ""},
		{"GET /api/v1/issues/{key}/references?versions=latest", "versions=latest"},
	} {
		query := variant.query
		t.Run(variant.read, func(t *testing.T) {
			letter := string(rune('a' + index))
			name, renamed := "cited-"+letter+".md", "renamed-"+letter+".md"
			document := testserver.UploadIssueDocument(t, handler, holder.Key, name, "alpha bravo charlie")
			apitest.CreateThreadComment(t, handler, citer, map[string]any{"body": "See dispatch://" + holder.Key + "/artifact/" + document.Slug}, "alice")
			first := apitest.IssueReferencesQueryRequest(t, handler, citer, query, "")
			etag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || etag == "" || !strings.Contains(first.Body.String(), `"name":"`+name+`"`) {
				t.Fatalf("the first read: status=%d ETag=%q body=%s, want 200 under an ETag naming %q",
					first.Code, etag, first.Body.String(), name)
			}
			if unchanged := apitest.IssueReferencesQueryRequest(t, handler, citer, query, etag); unchanged.Code != http.StatusNotModified {
				t.Fatalf("the read under its own ETag before the rename: status=%d body=%s, want 304", unchanged.Code, unchanged.Body.String())
			}

			if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+document.ID, map[string]any{"name": renamed}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("rename %s to %s: status=%d body=%s", name, renamed, response.Code, response.Body.String())
			}

			again := apitest.IssueReferencesQueryRequest(t, handler, citer, query, etag)
			if again.Code != http.StatusOK || again.Header().Get("ETag") == "" || again.Header().Get("ETag") == etag {
				t.Fatalf("the read under the ETag given before the rename: status=%d ETag=%q (was %q), want 200 under a new ETag",
					again.Code, again.Header().Get("ETag"), etag)
			}
			if !strings.Contains(again.Body.String(), `"name":"`+renamed+`"`) {
				t.Fatalf("the read after the rename does not name the document %q: %s", renamed, again.Body.String())
			}
		})
	}
}

func TestAKeptRefusalListingAPostThatIsThenDeletedIsReplayedAsKept(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A refusal listing a parent that is then deleted", "before")
	parent := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A parent of one paragraph."}, "alice")
	target := "/api/v1/issues/" + issue.Key + "/comments"
	reply := map[string]any{"body": "A reply to a block the parent lacks.", "reply_to": parent.ID, "reply_to_block": "b9"}
	const key = "listing-refusal-then-delete"
	if first := apitest.KeyedRequest(t, handler, http.MethodPost, target, reply, "alice", key); first.Code != http.StatusBadRequest {
		t.Fatalf("the first reply: status=%d body=%s, want 400, so this row can fail", first.Code, first.Body.String())
	}
	listed := `{"code":"INVALID_COMMENT","error":"reply_to_block names no block of the parent","candidates":[{"kind":"comment","id":"` +
		parent.ID + `"}]}` + "\n"
	tag, err := database.Pool.Exec(context.Background(),
		`update request_keys set response = $2 where idempotency_key = $1 and status = 400`, key, []byte(listed))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the kept refusal list the parent: %v (%d rows)", err, tag.RowsAffected())
	}

	apitest.DeleteThreadComment(t, handler, parent.ID, "alice")

	again := apitest.KeyedRequest(t, handler, http.MethodPost, target, reply, "alice", key)
	if again.Code != http.StatusBadRequest || !apitest.Replayed(again) || again.Body.String() != listed {
		t.Fatalf("the repeat after the parent's delete: status=%d replayed=%t body=%s, want the kept refusal, 400 %s",
			again.Code, apitest.Replayed(again), again.Body.String(), listed)
	}
}

func TestAKeptAnswerHoldingNoTextOfADeletedPostIsReplayedAsKept(t *testing.T) {
	t.Parallel()
	_, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Writes beside a deleted comment", "alpha bravo charlie")
	rows := []struct {
		route string
		write func(t *testing.T, letter string) (send func(key string) *httptest.ResponseRecorder, carried, comment string)
	}{
		{"PATCH /api/v1/issues/{key}, after the delete of a plain comment anchored on its spec", func(t *testing.T, letter string) (func(string) *httptest.ResponseRecorder, string, string) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "A plain comment on the spec.", "anchor": map[string]any{"artifact": "spec", "quote": "bravo"},
			}, "alice")
			return apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": "Writes beside a deleted comment, " + letter}),
				issue.PrimaryArtifactID, comment.ID
		}},
		{"POST /api/v1/markdown/round-trip, of a text citing the deleted comment", func(t *testing.T, _ string) (func(string) *httptest.ResponseRecorder, string, string) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A cited comment."}, "alice")
			return apitest.KeyedSend(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
				"markdown": "See dispatch://" + issue.Key + "/comment/" + comment.ID + " for the reason.\n",
			}), comment.ID, comment.ID
		}},
		{"PATCH /api/v1/artifacts/{id}, of a document a deleted plain comment was anchored on", func(t *testing.T, letter string) (func(string) *httptest.ResponseRecorder, string, string) {
			document := testserver.UploadIssueDocument(t, handler, issue.Key, "plain-"+letter+".md", "alpha bravo charlie")
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "A plain comment on the document.", "anchor": map[string]any{"artifact": document.Slug, "quote": "bravo"},
			}, "alice")
			return apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/artifacts/"+document.ID, map[string]any{"name": "plain-" + letter + "-renamed.md"}),
				document.ID, comment.ID
		}},
	}
	for index, row := range rows {
		t.Run(row.route, func(t *testing.T) {
			letter := string(rune('a' + index))
			key := "kept-beside-a-delete-" + letter
			send, carried, comment := row.write(t, letter)
			first := send(key)
			if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), carried) {
				t.Fatalf("the first write: status=%d body=%s, want 200 carrying %s, so this row can fail", first.Code, first.Body.String(), carried)
			}

			apitest.DeleteThreadComment(t, handler, comment, "alice")

			again := send(key)
			if again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
				t.Fatalf("the repeat after the delete: status=%d replayed=%t body=%s, want the kept answer, %d %s",
					again.Code, apitest.Replayed(again), again.Body.String(), first.Code, first.Body.String())
			}
		})
	}
}

func TestAKeyedRequestThatWritesNothingLeavesItsKeyUncommitted(t *testing.T) {
	t.Parallel()
	_, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "What a keyed request writes", "alpha bravo charlie")
	document := testserver.UploadIssueDocument(t, handler, issue.Key, "measured.md", "alpha bravo charlie")
	for _, row := range []struct {
		route, method, target string
		body                  map[string]any
		wrote                 bool
	}{
		{"POST /api/v1/projects/{key}/related, by keywords", http.MethodPost, "/api/v1/projects/TEST/related",
			map[string]any{"title": "alpha calibration", "keywords_only": true}, false},
		{"POST /api/v1/projects/{key}/related", http.MethodPost, "/api/v1/projects/TEST/related",
			map[string]any{"title": "alpha calibration", "text": "bravo charlie"}, false},
		{"POST /api/v1/markdown/round-trip", http.MethodPost, "/api/v1/markdown/round-trip",
			map[string]any{"markdown": "1. alpha\n1. bravo\n"}, false},
		{"PATCH /api/v1/artifacts/{id}, the control", http.MethodPatch, "/api/v1/artifacts/" + document.ID,
			map[string]any{"name": "measured-renamed.md"}, true},
	} {
		t.Run(row.route, func(t *testing.T) {
			key := "measured-" + strings.NewReplacer(" ", "-", "/", "-", "{", "", "}", "", ",", "").Replace(row.route)
			if response := apitest.KeyedRequest(t, handler, row.method, row.target, row.body, "alice", key); response.Code != http.StatusOK {
				t.Fatalf("the keyed request: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			if committed := apitest.CommittedAt(t, database, key); committed != row.wrote {
				t.Fatalf("the key is marked committed: %t, want %t", committed, row.wrote)
			}
		})
	}
}

func TestARepeatOfAnAnswerADeleteEndedSaysWhetherTheRequestWrote(t *testing.T) {
	t.Parallel()
	_, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answers a delete ends", "alpha bravo charlie")
	rows := []struct {
		sentence string
		wrote    bool
		write    func(t *testing.T, letter, phrase string) (send func(key string) *httptest.ResponseRecorder, withdraw func())
	}{
		{"wrote nothing: a related-item check that finds the deleted comment", false, func(t *testing.T, letter, phrase string) (func(string) *httptest.ResponseRecorder, func()) {
			match := "quokkasentence" + letter
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": match + " calibration drifted, " + phrase + "."}, "alice")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/related",
						map[string]any{"title": match + " calibration", "keywords_only": true}, "alice", key)
				}, func() {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"wrote: a rename of a document whose version the delete renamed", true, func(t *testing.T, letter, phrase string) (func(string) *httptest.ResponseRecorder, func()) {
			document := testserver.UploadIssueDocument(t, handler, issue.Key, "sentence-"+letter+".md", "alpha bravo charlie")
			comment := testserver.AcceptSuggestion(t, handler, "/api/v1/issues/"+issue.Key+"/comments", document.Slug, "Say this instead, "+phrase+".", "alpha", "omega")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+document.ID,
						map[string]any{"name": "sentence-" + letter + "-renamed.md"}, "alice", key)
				}, func() {
					apitest.DeleteThreadComment(t, handler, comment, "alice")
				}
		}},
	}
	for index, row := range rows {
		t.Run(row.sentence, func(t *testing.T) {
			letter := string(rune('a' + index))
			phrase := "zarquonsentence" + letter
			key := "sentence-" + letter
			send, withdraw := row.write(t, letter, phrase)
			first := send(key)
			if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), phrase) {
				t.Fatalf("the first request: status=%d body=%s, want 200 holding %q, so this row can fail", first.Code, first.Body.String(), phrase)
			}
			if committed := apitest.CommittedAt(t, database, key); committed != row.wrote {
				t.Fatalf("the key is marked committed: %t, want %t", committed, row.wrote)
			}

			withdraw()

			again := send(key)
			code, text := testserver.RefusalOf(t, again)
			if again.Code != first.Code || !apitest.Replayed(again) || code != contracts.IdempotencyAnswerNotKept {
				t.Fatalf("the repeat after the delete: status=%d replayed=%t body=%s, want %d %s, replayed",
					again.Code, apitest.Replayed(again), again.Body.String(), first.Code, contracts.IdempotencyAnswerNotKept)
			}
			if strings.Contains(again.Body.String(), phrase) {
				t.Fatalf("the repeat after the delete gives the deleted text %q: %s", phrase, again.Body.String())
			}
			ran, wroteNothing := "Dispatch ran this request", "the request wrote nothing, so it may be sent again under a new "+contracts.IdempotencyKeyHeader
			says, never := wroteNothing, ran
			if row.wrote {
				says, never = ran, wroteNothing
			}
			if !strings.Contains(text, says) || strings.Contains(text, never) || !strings.Contains(text, "a comment or a message that was deleted") {
				t.Fatalf("the repeat says %q, want it to say %q and why, and never %q", text, says, never)
			}
		})
	}
}

func TestAKeptAnswerHoldsTheObjectsItsOwnIDsName(t *testing.T) {
	t.Parallel()
	const (
		comment  = "0b9e1c2e-6f4a-4d6e-9a51-1c3f6a7b8c01"
		parent   = "0b9e1c2e-6f4a-4d6e-9a51-1c3f6a7b8c02"
		message  = "0b9e1c2e-6f4a-4d6e-9a51-1c3f6a7b8c03"
		document = "0b9e1c2e-6f4a-4d6e-9a51-1c3f6a7b8c04"
	)
	for _, row := range []struct {
		shape, answer string
		ids, versions []string
	}{
		{"a comment answering a block of its parent", `{"id":"` + comment + `","body":"An answer.","author":{"kind":"user","id":"alice"},` +
			`"reply_to":"` + parent + `","answers":"` + parent + `","reply_block":{"node":"comment/` + parent + `#b1","block_id":"b1","text":"The parent's words."},` +
			`"deliveries":[{"comment_id":"` + comment + `","attempt":1,"state":"sent"}]}`, []string{comment}, nil},
		{"a related-item check", `{"outcome":"ok","related":[{"kind":"comment","id":"` + comment + `","snippet":"words"}],` +
			`"other_projects":[{"kind":"message","id":"` + message + `","snippet":"words"}]}`, []string{comment, message}, nil},
		{"a write's advice", `{"key":"TEST-1","primary_artifact_id":"` + document + `","advice":{"suggestions":{"related":[{"kind":"comment","id":"` + comment + `"}]},` +
			`"decision_block_checks":[{"block_id":"b1","suggestions":{"related":[{"kind":"message","id":"` + message + `"}]}}]}}`, []string{comment, message}, nil},
		{"the accept of a delivery", `{"message_id":"` + message + `","attempt":1,"body":"A direct message."}`, []string{message}, nil},
		{"a delivery attempt", `{"message_id":"` + message + `","attempt":1,"state":"sent"}`, nil, nil},
		{"a document", `{"id":"` + document + `","name":"notes.md","versions":[{"number":1,"summary":null},{"number":2,"summary":"Named"}]}`,
			[]string{document}, []string{document + "@1", document + "@2"}},
		{"versions of which one alone has a whole number", `{"id":"` + document + `","versions":[{"number":"1"},{"number":null},{"number":2.0},{"number":3e0},{"Number":4},null,5,{"number":6}]}`,
			[]string{document}, []string{document + "@6"}},
		{"a list whose item has a null id", ` [{"id":null,"message_id":"` + message + `","body":null},null,{"id":7}]`, []string{message}, nil},
		{"an upload", `{"artifact":{"id":"` + document + `","versions":[{"number":3}]},"version":{"number":3,"summary":"Named"}}`,
			[]string{document}, []string{document + "@3"}},
		{"a comment's body", `{"id":"` + comment + `","body":"The comment's words.","indexed":true,"blocks":[{"id":"b1","from":0,"to":20,"text":"The comment's words."}]}`,
			[]string{comment}, nil},
		{"the markdown round trip", `{"markdown":"See dispatch://TEST-1/comment/` + comment + ` for the reason.\n"}`, nil, nil},
		{"versions before the id of their document", `{"versions":[{"number":3},{"summary":null,"number":4}],"id":"` + document + `"}`,
			[]string{document}, []string{document + "@3", document + "@4"}},
		{"an item of versions that names an object of its own", `{"id":"` + document + `","versions":[{"number":3,"id":"` + comment + `","author":{"id":"` + message + `"}},[{"number":4}]]}`,
			[]string{comment, message, document}, []string{document + "@3"}},
		{"an object where a text or a number belongs", `{"id":{"id":"` + comment + `"},"message_id":[{"id":"` + message + `"}],"body":"","number":{"id":"` + document + `"}}`,
			[]string{comment, message, document}, nil},
		{"a repeated id, of which the last is the member", `{"id":"` + comment + `","id":"` + message + `"}`, []string{message}, nil},
		{"a repeated id, of which the last is null", `{"id":"` + comment + `","id":null}`, nil, nil},
		{"a repeated number, of which the last is a text", `{"id":"` + document + `","versions":[{"number":1,"number":2},{"number":3,"number":"4"}]}`,
			[]string{document}, []string{document + "@2"}},
		{"repeated versions, of which the last is the member", `{"id":"` + document + `","versions":[{"number":1,"id":"` + comment + `"}],"versions":[{"number":2}]}`,
			[]string{document}, []string{document + "@2"}},
		{"repeated versions, of which the last is null", `{"id":"` + document + `","versions":[{"number":1}],"versions":null}`, []string{document}, nil},
		{"a repeated member that holds an object each time", `{"parent":{"id":"` + comment + `"},"other":{"id":"` + document + `"},"parent":[{"id":"` + message + `"}]}`,
			[]string{message, document}, nil},
		{"a repeated member under one name written in two ways", `{"id":"` + comment + `","\u0069d":"` + message + `"}`, []string{message}, nil},
		{"an id in capital letters under a name in capital letters", `{"ID":"` + comment + `","id":"` + strings.ToUpper(message) + `"}`, []string{message}, nil},
		{"a body with an id that is no UUID", `{"id":"TEST-1","message_id":"` + message + `","body":"words"}`, []string{message}, nil},
		{"a body with an id and a message", `{"id":"` + comment + `","message_id":"` + message + `","body":"words"}`, []string{comment}, nil},
		{"a second value after the first", `{"id":"` + comment + `"}{"id":"` + message + `"}`, []string{comment}, nil},
		{"a text cut off", `[{"id":"` + comment + `"},{"id":"` + message, nil, nil},
		{"no text", ``, nil, nil},
	} {
		t.Run(row.shape, func(t *testing.T) {
			holdings := requestkit.AnswerHoldingsOfForTest([]byte(row.answer))
			versions := make([]string, len(requestkit.AnswerHoldingsVersionNumbersForTest(&holdings)))
			for index, number := range requestkit.AnswerHoldingsVersionNumbersForTest(&holdings) {
				versions[index] = fmt.Sprintf("%s@%d", requestkit.AnswerHoldingsVersionDocumentsForTest(&holdings)[index], number)
			}
			slices.Sort(requestkit.AnswerHoldingsIdsForTest(&holdings))
			slices.Sort(versions)
			if !slices.Equal(requestkit.AnswerHoldingsIdsForTest(&holdings), row.ids) || !slices.Equal(versions, row.versions) {
				t.Fatalf("%s holds ids %v and versions %v, want %v and %v", row.answer, requestkit.AnswerHoldingsIdsForTest(&holdings), versions, row.ids, row.versions)
			}
		})
	}
}

//nolint:paralleltest // it reads the whole process's heap statistics (runtime.ReadMemStats, TotalAlloc) around one read, which every goroutine's allocations move.
func TestAKeptAnswerIsReadWithoutACopyOfItsNestedValues(t *testing.T) {
	const (
		comment = "0b9e1c2e-6f4a-4d6e-9a51-1c3f6a7b8c01"
		levels  = 90
	)
	answer := []byte(strings.Repeat(`{"content":[`, levels) + `{"id":"` + comment + `","text":"` + strings.Repeat("a", core.KeyedAnswerKeptForTest-(4<<10)) + `"}` + strings.Repeat(`]}`, levels))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	holdings := requestkit.AnswerHoldingsOfForTest(answer)
	runtime.ReadMemStats(&after)
	if ids := requestkit.AnswerHoldingsIdsForTest(&holdings); !slices.Equal(ids, []string{comment}) {
		t.Fatalf("the answer holds ids %v, want %s", ids, comment)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated >= uint64(len(answer)) {
		t.Fatalf("reading an answer of %d bytes, %d levels deep, allocated %d bytes, want fewer than the answer has", len(answer), levels, allocated)
	}
}
