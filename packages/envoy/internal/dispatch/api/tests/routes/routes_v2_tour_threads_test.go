//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// An issue's comments read through /api/v1 and then /api/v2, one after the other and then again,
// answer each version its own body - a bare array and an envelope - though the second round of each
// is the answer that version's route kept (list_answers.go): the kept answers are filed under each
// version's own route, and a validator one version gave is no validator of the other's answer.
// A missing issue's list is 404 ISSUE_NOT_FOUND under
// /api/v2, where /api/v1 answers it the empty list as it always has.
func TestTheIssueCommentListAnswersEachVersionItsOwnShape(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	comment := tour.Comment(t, issue)
	read := func(t *testing.T, version, key, validator string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/"+version+"/issues/"+key+"/comments", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if validator != "" {
			request.Header.Set("If-None-Match", validator)
		}
		response := httptest.NewRecorder()
		tour.Handler.ServeHTTP(response, request)
		return response
	}
	type listed struct {
		ID string `json:"id"`
	}
	var v1Tag, v2Tag string
	for round := range 2 {
		v1 := read(t, "v1", issue.Key, "")
		var rows []listed
		if v1.Code != http.StatusOK || json.Unmarshal(v1.Body.Bytes(), &rows) != nil || len(rows) != 1 || rows[0].ID != comment {
			t.Fatalf("round %d: GET /api/v1 answered %d %s, want a bare array of the one comment %s", round, v1.Code, v1.Body.String(), comment)
		}
		v2 := read(t, "v2", issue.Key, "")
		var envelope struct {
			Items  []listed `json:"items"`
			Total  int      `json:"total"`
			Limit  int      `json:"limit"`
			Offset int      `json:"offset"`
		}
		if v2.Code != http.StatusOK || json.Unmarshal(v2.Body.Bytes(), &envelope) != nil ||
			len(envelope.Items) != 1 || envelope.Items[0].ID != comment || envelope.Total != 1 || envelope.Limit != 50 || envelope.Offset != 0 {
			t.Fatalf("round %d: GET /api/v2 answered %d %s, want an envelope of the one comment %s, total 1, limit 50, offset 0",
				round, v2.Code, v2.Body.String(), comment)
		}
		v1Tag, v2Tag = v1.Header().Get("ETag"), v2.Header().Get("ETag")
	}
	if v1Tag == "" || v1Tag == v2Tag {
		t.Fatalf("the two versions answered the ETags %q and %q, want one of each version's own", v1Tag, v2Tag)
	}
	if crossed := read(t, "v2", issue.Key, v1Tag); crossed.Code != http.StatusOK {
		t.Fatalf("GET /api/v2 under /api/v1's validator answered %d, want 200 with its own body", crossed.Code)
	}
	if current := read(t, "v2", issue.Key, v2Tag); current.Code != http.StatusNotModified {
		t.Fatalf("GET /api/v2 under its own validator answered %d, want 304", current.Code)
	}

	missing := read(t, "v2", "NOPE-9", "")
	if code, _ := testserver.RefusalOf(t, missing); missing.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("GET /api/v2/issues/NOPE-9/comments answered %d %s, want 404 ISSUE_NOT_FOUND", missing.Code, missing.Body.String())
	}
	if v1Missing := read(t, "v1", "NOPE-9", ""); v1Missing.Code != http.StatusOK || v1Missing.Body.String() != "[]\n" {
		t.Fatalf("GET /api/v1/issues/NOPE-9/comments answered %d %s, want 200 [] as before", v1Missing.Code, v1Missing.Body.String())
	}
}

// TestV2PostCorrections holds the corrections of a comment and of an issue message, and their
// edits and deletes, to the architect's rulings of 2026-11-24 on #3512's rows: each corrections
// read is a log by edited_at,id, its before and after refused 400 POSITION_INVALID where they are
// no RFC3339 time and correction id and its after where no correction was written at or after it,
// its envelope answering the post's own deleted_at and deleted_by beside the items; two corrections
// written at one time are paged across one at a time, neither lost nor repeated; a deleted post's
// corrections answer deleted_at set and every body empty; an id no post has is the post's own 404;
// and the edit and the delete of either post refuse a caller that is not its author 403
// NOT_AUTHOR, a deleted comment's edit 410
// COMMENT_DELETED and a deleted message's 409 POST_DELETED.
func TestV2PostCorrections(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice, bob := testserver.TourPerson("alice"), testserver.TourPerson("bob")
	type corrections struct {
		DeletedAt *time.Time `json:"deleted_at"`
		DeletedBy *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"deleted_by"`
		Items []struct {
			ID       int64     `json:"id"`
			Body     string    `json:"body"`
			EditedAt time.Time `json:"edited_at"`
		} `json:"items"`
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	send := func(t *testing.T, method, pattern, id string, query url.Values, body any, as testserver.TourCaller) *httptest.ResponseRecorder {
		t.Helper()
		route := tour.RequireMounted(t, method, pattern)
		return tour.Send(t, route, testserver.TourRequest{Path: map[string]string{"id": id}, Query: query, Body: body, As: as}, "")
	}
	read := func(t *testing.T, pattern, id string, query url.Values) corrections {
		t.Helper()
		response := send(t, http.MethodGet, pattern, id, query, nil, alice)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2%s %v: %d %s, want 200", strings.Replace(pattern, "{id}", id, 1), query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[corrections](t, response)
	}
	refused := func(t *testing.T, response *httptest.ResponseRecorder, status int, want apicode.Code) {
		t.Helper()
		if code, _ := testserver.RefusalOf(t, response); response.Code != status || code != want.Name() {
			t.Fatalf("answered %d %s, want %d %s", response.Code, response.Body.String(), status, want.Name())
		}
	}
	at := func(when time.Time, id int64) string {
		return when.UTC().Format(time.RFC3339Nano) + "," + strconv.FormatInt(id, 10)
	}

	for _, post := range []struct {
		kind, pattern, corrections, column string
		make                               func(*testing.T) string
		missing, deleted                   apicode.Code
	}{
		{"comment", "/comments/{id}", "/comments/{id}/corrections", "comment_id", func(t *testing.T) string { return tour.Comment(t, tour.Issue(t)) }, apicode.CommentNotFound, apicode.CommentDeleted},
		{"message", "/messages/{id}", "/messages/{id}/corrections", "message_id", func(t *testing.T) string { return tour.TargetedMessage(t, tour.Issue(t)) }, apicode.MessageNotFound, apicode.PostDeleted},
	} {
		t.Run(post.kind, func(t *testing.T) {
			words := func(text string) map[string]any {
				if post.kind == "comment" {
					return map[string]any{"body": text, "words_revision": nil}
				}
				return map[string]any{"body": text}
			}
			id := post.make(t)
			if fresh := read(t, post.corrections, id, nil); len(fresh.Items) != 0 || fresh.Total != 0 || fresh.DeletedAt != nil {
				t.Fatalf("a %s nobody corrected: %+v, want no item, total 0 and no delete mark", post.kind, fresh)
			}
			refused(t, send(t, http.MethodGet, post.corrections, id, url.Values{"after": {at(time.Now().Add(-time.Hour), 1)}}, nil, alice),
				http.StatusBadRequest, apicode.PositionInvalid)

			refused(t, send(t, http.MethodPatch, post.pattern, id, nil, words("Bob's words."), bob),
				http.StatusForbidden, apicode.NotAuthor)
			refused(t, send(t, http.MethodDelete, post.pattern, id, nil, nil, bob), http.StatusForbidden, apicode.NotAuthor)
			for _, body := range []string{"The first correction.", "The second correction."} {
				if edited := send(t, http.MethodPatch, post.pattern, id, nil, words(body), alice); edited.Code != http.StatusOK {
					t.Fatalf("PATCH /api/v2%s by its author: %d %s", post.pattern, edited.Code, edited.Body.String())
				}
			}

			both := read(t, post.corrections, id, nil)
			if len(both.Items) != 2 || both.Total != 2 || both.Limit != 200 || both.DeletedAt != nil || both.DeletedBy != nil ||
				both.Items[0].Body != "The first correction." || !both.Items[1].EditedAt.Before(both.Items[0].EditedAt) {
				t.Fatalf("two corrections: %+v, want the two bodies they replaced newest first, total 2, limit 200, no delete mark", both)
			}
			newer, older := both.Items[0], both.Items[1]
			if after := read(t, post.corrections, id, url.Values{"after": {at(older.EditedAt, older.ID)}}); len(after.Items) != 1 ||
				after.Total != 1 || after.Items[0].ID != newer.ID {
				t.Fatalf("after the older correction: %+v, want the newer alone", after)
			}
			if before := read(t, post.corrections, id, url.Values{"before": {at(newer.EditedAt, newer.ID)}}); len(before.Items) != 1 ||
				before.Total != 1 || before.Items[0].ID != older.ID {
				t.Fatalf("before the newer correction: %+v, want the older alone", before)
			}
			if paged := read(t, post.corrections, id, url.Values{"limit": {"1"}, "offset": {"1"}}); len(paged.Items) != 1 || paged.Total != 2 ||
				paged.Items[0].ID != older.ID {
				t.Fatalf("limit 1, offset 1: %+v, want the older alone, total 2", paged)
			}
			refused(t, send(t, http.MethodGet, post.corrections, id, url.Values{"before": {"yesterday,1"}}, nil, alice),
				http.StatusBadRequest, apicode.PositionInvalid)
			refused(t, send(t, http.MethodGet, post.corrections, id, url.Values{"before": {at(newer.EditedAt, 0)}}, nil, alice),
				http.StatusBadRequest, apicode.PositionInvalid)
			refused(t, send(t, http.MethodGet, post.corrections, id, url.Values{"after": {newer.EditedAt.UTC().Format(time.RFC3339Nano)}}, nil, alice),
				http.StatusBadRequest, apicode.PositionInvalid)
			refused(t, send(t, http.MethodGet, post.corrections, id, url.Values{"after": {at(newer.EditedAt.Add(time.Minute), newer.ID)}}, nil, alice),
				http.StatusBadRequest, apicode.PositionInvalid)

			tied := newer.EditedAt.Add(time.Hour)
			if _, err := tour.Database.Pool.Exec(t.Context(), `
				insert into post_body_history (`+post.column+`, body, edited_by, edited_at)
				values ($1, 'tied one', '{"kind":"user","id":"alice"}', $2), ($1, 'tied two', '{"kind":"user","id":"alice"}', $2)
			`, id, tied); err != nil {
				t.Fatalf("write two corrections at one time: %v", err)
			}
			first := read(t, post.corrections, id, url.Values{"limit": {"1"}})
			if len(first.Items) != 1 || first.Total != 4 || first.Items[0].Body != "tied two" {
				t.Fatalf("the newest page of one: %+v, want the later tied correction, total 4", first)
			}
			second := read(t, post.corrections, id, url.Values{"limit": {"1"}, "before": {at(first.Items[0].EditedAt, first.Items[0].ID)}})
			if len(second.Items) != 1 || second.Items[0].Body != "tied one" || !second.Items[0].EditedAt.Equal(first.Items[0].EditedAt) {
				t.Fatalf("the page of one before the later tied correction: %+v, want the earlier one at the same time", second)
			}
			up := read(t, post.corrections, id, url.Values{"limit": {"1"}, "after": {at(newer.EditedAt, newer.ID)}})
			if len(up.Items) != 1 || up.Total != 2 || up.Items[0].ID != second.Items[0].ID {
				t.Fatalf("the page of one after the older edits: %+v, want the earlier tied correction, total 2", up)
			}
			if next := read(t, post.corrections, id, url.Values{"limit": {"1"}, "after": {at(up.Items[0].EditedAt, up.Items[0].ID)}}); len(next.Items) != 1 ||
				next.Total != 1 || next.Items[0].ID != first.Items[0].ID {
				t.Fatalf("the page of one after the earlier tied correction: %+v, want the later one, total 1", next)
			}

			if deleted := send(t, http.MethodDelete, post.pattern, id, nil, nil, alice); deleted.Code != http.StatusOK {
				t.Fatalf("DELETE /api/v2%s by its author: %d %s", post.pattern, deleted.Code, deleted.Body.String())
			}
			gone := read(t, post.corrections, id, nil)
			if gone.DeletedAt == nil || gone.DeletedBy == nil || gone.DeletedBy.ID != "alice" || len(gone.Items) != 5 || gone.Total != 5 {
				t.Fatalf("the deleted %s's corrections: %+v, want its delete mark, alice's, and five items", post.kind, gone)
			}
			for _, item := range gone.Items {
				if item.Body != "" {
					t.Fatalf("the deleted %s's corrections give the body %q, want every body empty", post.kind, item.Body)
				}
			}
			refused(t, send(t, http.MethodPatch, post.pattern, id, nil, words("Back again."), alice),
				post.deleted.Status(), post.deleted)

			missing := uuid.NewString()
			refused(t, send(t, http.MethodGet, post.corrections, missing, nil, nil, alice), http.StatusNotFound, post.missing)
			refused(t, send(t, http.MethodDelete, post.pattern, missing, nil, nil, alice), http.StatusNotFound, post.missing)
		})
	}
}
