package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestV2KeySpellingSharesIdentityAndEchoesTheCurrentRequest(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "KEYS", "Key spellings share one comment")
	target := "/api/v2/issues/" + issue + "/comments"
	for _, direction := range []struct {
		name   string
		quoted bool
	}{{"quoted to bare", true}, {"bare to quoted", false}} {
		for _, recovery := range []bool{false, true} {
			name := direction.name + "/stored answer"
			if recovery {
				name = direction.name + "/recovered answer"
			}
			t.Run(name, func(t *testing.T) {
				logical := strings.ReplaceAll(strings.ReplaceAll(name, " ", "-"), "/", ":")
				firstKey, repeatKey := logical, `"`+logical+`"`
				if direction.quoted {
					firstKey, repeatKey = repeatKey, firstKey
				}
				input := map[string]any{"body": "A comment for " + logical + "."}
				first := keyedRequest(t, handler, http.MethodPost, target, input, "alice", firstKey)
				if first.Code != http.StatusCreated || replayed(first) {
					t.Fatalf("first write: status=%d replayed=%v body=%s", first.Code, replayed(first), first.Body.String())
				}
				if got := first.Header().Get(contracts.IdempotencyKeyHeader); got != firstKey {
					t.Errorf("first write echoes %q, want current spelling %q", got, firstKey)
				}
				id := decodeBody[model.Comment](t, first).ID
				if recovery {
					loseAnswer(t, database, logical)
				} else if _, err := database.Pool.Exec(context.Background(),
					`update request_keys set recovery = null, headers = coalesce(headers, '{}') || $2::jsonb
					 where login = 'alice' and idempotency_key = $1`,
					logical, http.Header{"Idempotency-Key": {firstKey}}); err != nil {
					t.Fatalf("retain only the stored answer: %v", err)
				}
				for _, key := range []string{repeatKey, firstKey, repeatKey} {
					repeat := keyedRequest(t, handler, http.MethodPost, target, input, "alice", key)
					if repeat.Code != http.StatusCreated || !replayed(repeat) || decodeBody[model.Comment](t, repeat).ID != id {
						t.Fatalf("repeat under %q: status=%d replayed=%v body=%s, want the original comment %s", key, repeat.Code, replayed(repeat), repeat.Body.String(), id)
					}
					if got := repeat.Header().Get(contracts.IdempotencyKeyHeader); got != key {
						t.Errorf("repeat echoes %q, want current spelling %q", got, key)
					}
				}
				if count := countRows(t, database, `select count(*) from comments where issue_key = $1 and body = $2`, issue, input["body"]); count != 1 {
					t.Fatalf("the comment was written %d times, want once", count)
				}
			})
		}
	}
}

func TestV2RereadEchoesTheCurrentKeySpelling(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "KEYS", "A replay reads the edited comment")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
		map[string]any{"body": "Before the edit."}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", created.Code, created.Body.String())
	}
	id := decodeBody[model.Comment](t, created).ID
	target := "/api/v2/comments/" + id
	input := map[string]any{"body": "After the edit."}
	first := keyedRequest(t, handler, http.MethodPatch, target, input, "alice", `"edit-1"`)
	if first.Code != http.StatusOK || replayed(first) {
		t.Fatalf("edit comment: status=%d body=%s", first.Code, first.Body.String())
	}
	if got := first.Header().Get(contracts.IdempotencyKeyHeader); got != `"edit-1"` {
		t.Errorf("first edit echoes %q, want the quoted current key", got)
	}
	state := commentBodyState(t, handler, database, issue, id)
	for _, key := range []string{"edit-1", `"edit-1"`} {
		repeat := keyedRequest(t, handler, http.MethodPatch, target, input, "alice", key)
		comment := decodeBody[model.Comment](t, repeat)
		if repeat.Code != http.StatusOK || !replayed(repeat) || comment.ID != id || comment.Body != "After the edit." {
			t.Fatalf("repeat under %q: status=%d replayed=%v body=%s, want the edited comment", key, repeat.Code, replayed(repeat), repeat.Body.String())
		}
		if got := repeat.Header().Get(contracts.IdempotencyKeyHeader); got != key {
			t.Errorf("reread echoes %q, want current spelling %q", got, key)
		}
		if got := commentBodyState(t, handler, database, issue, id); got != state {
			t.Fatalf("reread changed the comment from %s to %s", state, got)
		}
	}
}

func TestV2KeyStringRefusalsRunNothing(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createTestIssue(t, handler, "KEYS", "Refused key strings write nothing")
	target := "/api/v2/issues/" + issue + "/comments"
	awaitBackgroundWrites(t, served)
	before := databaseFingerprint(t, database)
	for _, row := range []struct {
		name   string
		values []string
	}{
		{"empty", []string{""}},
		{"empty string", []string{`""`}},
		{"unclosed string", []string{`"press-1`}},
		{"unopened string", []string{`press-1"`}},
		{"inner quote", []string{`"pre"ss"`}},
		{"escaped quote", []string{`"pre\"ss"`}},
		{"escaped backslash", []string{`"pre\\ss"`}},
		{"invalid escape", []string{`"pre\ass"`}},
		{"bare list", []string{"press-1, press-2"}},
		{"string list", []string{`"press-1", "press-2"`}},
		{"bare parameter", []string{"press-1;a=1"}},
		{"string parameter", []string{`"press-1";a=1`}},
		{"duplicate bare", []string{"press-1", "press-1"}},
		{"duplicate strings", []string{`"press-1"`, `"press-1"`}},
		{"duplicate spellings", []string{"press-1", `"press-1"`}},
		{"space in token", []string{"press 1"}},
		{"space in string", []string{`"press 1"`}},
		{"slash", []string{`"press/1"`}},
		{"non ASCII token", []string{"prèss"}},
		{"non ASCII string", []string{`"prèss"`}},
		{"non ASCII whitespace", []string{"\u00a0press-1\u00a0"}},
		{"129 bare characters", []string{strings.Repeat("k", 129)}},
		{"129 quoted characters", []string{`"` + strings.Repeat("k", 129) + `"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := jsonRequest(t, http.MethodPost, target, map[string]any{"body": "This must not be posted."}, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			for _, value := range row.values {
				request.Header.Add(contracts.IdempotencyKeyHeader, value)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || decodeBody[struct {
				Code string `json:"code"`
			}](t, response).Code != "KEY_INVALID" {
				t.Errorf("status=%d body=%s, want 400 KEY_INVALID", response.Code, response.Body.String())
			}
		})
	}
	assertUnchanged(t, "refused key strings", before, databaseFingerprint(t, database))
	for _, key := range []string{"a", `"b"`, strings.Repeat("c", 128), `"` + strings.Repeat("d", 128) + `"`, `"A1._:-z"`} {
		response := keyedRequest(t, handler, http.MethodPost, target, map[string]any{"body": "Accepted key " + key}, "alice", key)
		if response.Code != http.StatusCreated || response.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Errorf("key %q: status=%d echo=%q body=%s, want 201 with the current key", key, response.Code, response.Header().Get(contracts.IdempotencyKeyHeader), response.Body.String())
		}
	}
}
