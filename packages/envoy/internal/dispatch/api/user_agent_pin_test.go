package api

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func pinAgent(t *testing.T, handler http.Handler, login, sessionID string, pinned bool) userAgentState {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/"+sessionID+"/state", map[string]any{
		"pinned": pinned,
	}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("pin %v for %s/%s: status=%d body=%s, want 200", pinned, login, sessionID, response.Code, response.Body.String())
	}
	return decodeBody[userAgentState](t, response)
}

func TestUserAgentPinIsAcceptedAloneAndReadBackWithNoOtherMark(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	before := databaseNow(t, database.Pool)
	written := pinAgent(t, handler, "alice", "s1", true)
	after := databaseNow(t, database.Pool)
	if written.PinnedAt == nil || written.ClearedBefore != nil || written.ReadThrough != nil || written.UnreadReplies != 0 {
		t.Fatalf("the pin write answered %#v, want the pin alone", written)
	}
	at := parseTimestamp(t, *written.PinnedAt)
	if at.Before(before) || at.After(after) {
		t.Fatalf("pinned_at = %s, want the database's now() at the write, between %s and %s", at,
			before.UTC().Format(time.RFC3339Nano), after.UTC().Format(time.RFC3339Nano))
	}
	got := unreadReplies(t, handler, "alice", "s1")
	if got.PinnedAt == nil || !parseTimestamp(t, *got.PinnedAt).Equal(at) ||
		got.ClearedBefore != nil || got.ReadThrough != nil || got.UnreadReplies != 0 {
		t.Fatalf("the state read answers %#v, want the pin alone at %s", got, at)
	}
}

func TestUserAgentPinIsNamedByTheRefusalOfAnEmptyBody(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	empty := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{}, "alice")
	if empty.Code != http.StatusBadRequest {
		t.Fatalf("an empty body: status=%d body=%s, want 400", empty.Code, empty.Body.String())
	}
}

func TestUserAgentPinIsOnePinWhateverTheCasingOfTheirLogin(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	written := pinAgent(t, handler, "aLiCe", "s1", true)
	if written.PinnedAt == nil {
		t.Fatalf("aLiCe's pin answered %#v, want the pin", written)
	}
	for _, login := range []string{"aLiCe", "alice", "ALICE"} {
		got := unreadReplies(t, handler, login, "s1")
		if got.PinnedAt == nil || !parseTimestamp(t, *got.PinnedAt).Equal(parseTimestamp(t, *written.PinnedAt)) {
			t.Fatalf("%s reads %#v, want the one pin aLiCe wrote at %s", login, got, *written.PinnedAt)
		}
	}
	if unpinned := pinAgent(t, handler, "ALICE", "s1", false); unpinned.PinnedAt != nil {
		t.Fatalf("after ALICE unpinned it: %#v, want no pin: one person, one pin", unpinned)
	}
	if got := unreadReplies(t, handler, "alice", "s1"); got.PinnedAt != nil {
		t.Fatalf("alice reads %#v after ALICE unpinned it, want no pin", got)
	}
}

func TestUserAgentPinAndClearAreOneRecordAndNeitherWriteTouchesTheOther(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	cleanedAt := databaseNow(t, database.Pool).UTC().Add(-time.Minute).Truncate(time.Millisecond)
	cleared := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"cleared_before": cleanedAt.Format(time.RFC3339Nano),
	}, "alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	written := pinAgent(t, handler, "alice", "s1", true)
	if written.PinnedAt == nil || written.ClearedBefore == nil ||
		!parseTimestamp(t, *written.ClearedBefore).Equal(cleanedAt) {
		t.Fatalf("after the pin write: %#v, want the pin beside the Clear at %s", written, cleanedAt)
	}
	got := unreadReplies(t, handler, "alice", "s1")
	if got.PinnedAt == nil || got.ClearedBefore == nil || !parseTimestamp(t, *got.ClearedBefore).Equal(cleanedAt) {
		t.Fatalf("the state read answers %#v, want one record holding the pin and the Clear at %s", got, cleanedAt)
	}
	unpinned := pinAgent(t, handler, "alice", "s1", false)
	if unpinned.PinnedAt != nil || unpinned.ClearedBefore == nil ||
		!parseTimestamp(t, *unpinned.ClearedBefore).Equal(cleanedAt) {
		t.Fatalf("after the unpin: %#v, want the Clear at %s and no pin", unpinned, cleanedAt)
	}
	if got := unreadReplies(t, handler, "alice", "s1"); got.PinnedAt != nil || got.ClearedBefore == nil {
		t.Fatalf("the state read answers %#v after the unpin, want the Clear alone", got)
	}
}

func TestUserAgentPinWriteAnnouncesItselfToTheViewersOtherDevices(t *testing.T) {
	t.Parallel()
	for _, pinned := range []bool{true, false} {
		t.Run(map[bool]string{true: "pinned", false: "unpinned"}[pinned], func(t *testing.T) {
			handler, database := newTestHandlerWithStore(t)
			pinAgent(t, handler, "alice", "s1", pinned)
			var login, session string
			if err := database.Pool.QueryRow(context.Background(), `
				select payload->>'login', payload->>'session_id' from events where type = 'user_agent_state.updated'
			`).Scan(&login, &session); err != nil {
				t.Fatalf("read the user_agent_state.updated event: %v", err)
			}
			if login != "alice" || session != "s1" {
				t.Fatalf("event names %s/%s, want alice/s1", login, session)
			}
		})
	}
}
