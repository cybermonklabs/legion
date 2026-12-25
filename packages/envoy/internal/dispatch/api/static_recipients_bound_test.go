package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Neither route validation, a role's name nor a follow bounds an addressee's length. A session's
// update notifies nobody, so only a comment exercises the route arm for an oversized stored address.
func TestARecipientWithinItsBoundGetsItsRowAndCopyAndOnePastItHoldsNothingBack(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), where the test server's broker warns.
	published := &recordingOutboxPublisher{}
	handler, database, _ := newTestServer(t, testServerOptions{outboxPublisher: published, relay: true})
	issue := createInteractionIssue(t, handler, "TEST", "A route past the bound", "A spec")
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	comment := func(body map[string]any) string {
		t.Helper()
		commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", body, "alice")
		if commented.Code != http.StatusCreated {
			t.Fatalf("a person's comment on the issue: status=%d body=%s, with the errors %.2000q",
				commented.Code, strings.TrimSpace(commented.Body.String()), logs.Lines("level=ERROR"))
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, commented).ID
	}
	routeTo := func(route string) {
		t.Helper()
		if patched := sessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": route, "actor": sessionActor(),
		}); patched.Code != http.StatusOK {
			t.Fatalf("a session routes the issue: status=%d body=%s", patched.Code, patched.Body.String())
		}
	}
	commentOn := func(route string) int64 {
		t.Helper()
		routeTo(route)
		return boundEventOf(t, database, "comment.created", comment(map[string]any{"body": "Who reads this?"}))
	}

	route := "session:" + randText(3000)
	event := commentOn(route)
	if reasons := recordedReasons(t, database, event); slices.Contains(reasons, model.RecipientReasonRoute) {
		t.Errorf("the comment's event records rows of the reasons %v, want no row of its route", reasons)
	}
	requireNoSessionPastTheBound(t, database)
	warnings := logs.Lines("level=WARN")
	for _, attribute := range []string{"event_id=" + strconv.FormatInt(event, 10), "issue=" + issue.Key, "route=" + route} {
		if !strings.Contains(warnings, attribute) {
			t.Errorf("the warnings %.300q do not hold %.300s", warnings, attribute)
		}
	}

	for _, session := range []struct {
		bytes    int
		recorded bool
	}{{native.NativeSessionIDMaxBytes, true}, {native.NativeSessionIDMaxBytes + 1, false}} {
		reasons := recordedReasons(t, database, commentOn("session:"+randText(session.bytes)))
		if slices.Contains(reasons, model.RecipientReasonRoute) != session.recorded {
			t.Errorf("routed to a session of %d bytes, the comment's event records rows of the reasons %v, want its route's %t",
				session.bytes, reasons, session.recorded)
		}
	}
	requireNoSessionPastTheBound(t, database)

	follower := randText(native.NativeSessionIDMaxBytes)
	ask := createChangeableAsk(t, handler, issue.Key)
	if followed := sessionRequest(t, handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/"+follower, map[string]any{
		"actor": map[string]any{"kind": "session", "id": follower},
	}); followed.Code != http.StatusNoContent {
		t.Fatalf("a session of %d bytes follows the ask: status=%d body=%.300s", len(follower), followed.Code, followed.Body.String())
	}
	reply := comment(map[string]any{"body": "Which pool size do you need?", "ask_id": ask.ID})
	if reason := recordedReasonOf(t, database, boundEventOf(t, database, "comment.created", reply), model.RecipientKindSession, follower); reason != model.RecipientReasonFollower {
		t.Errorf("the reply's event records the follower of %d bytes with the reason %q, want %q", len(follower), reason, model.RecipientReasonFollower)
	}
	awaitOutboxSettled(t, database, issue.Key, reply)
	if _, sent := published.copiesOf(t, "comment.created", reply)[contracts.LegacyAgentSubject(follower)]; !sent {
		t.Errorf("the reply was handed on no copy to the follower of %d bytes", len(follower))
	}
	answers := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+follower+"/answers", nil, "alice")
	if answers.Code != http.StatusOK {
		t.Fatalf("read the answers of the follower of %d bytes: status=%d body=%.300s", len(follower), answers.Code, answers.Body.String())
	}
	if listed := decodeBody[displaymodel.SessionAnswersResponse](t, answers); listed.Total != 1 || len(listed.Items) != 1 ||
		listed.Items[0].ID != reply || listed.Items[0].Relation != model.SessionAnswerRelationRepliedOnYourAsk {
		t.Errorf("the follower's answers hold %d item(s) %+v, want the reply %s on the ask it follows", listed.Total, listed.Items, reply)
	}

	// 2,696 bytes is the largest subject events_person_words_destinations takes uncompressed
	// (measured on PostgreSQL 18), and a person's comment records its role's subject there.
	atCap := randText(2696 - len(contracts.RoleTopicPrefix))
	toRole := commentOn("role:" + atCap)
	if reason := recordedReasonOf(t, database, toRole, model.RecipientKindRole, atCap); reason != model.RecipientReasonRoute {
		t.Errorf("the comment's event records the role of %d bytes with the reason %q, want %q", len(atCap), reason, model.RecipientReasonRoute)
	}
	awaitOutboxSettled(t, database, issue.Key, reply)
	if !forwardedTo(published, atCap, toRole) {
		t.Errorf("the comment's event was forwarded to no holder of the role of %d bytes", len(atCap))
	}

	overCap := randText(len(atCap) + 1)
	pastCap := commentOn("role:" + overCap)
	if reasons := recordedReasons(t, database, pastCap); slices.Contains(reasons, model.RecipientReasonRoute) {
		t.Errorf("routed to a role of %d bytes, the comment's event records rows of the reasons %v, want no row of its route", len(overCap), reasons)
	}
	warnings = logs.Lines("level=WARN")
	if !strings.Contains(warnings, "event_id="+strconv.FormatInt(pastCap, 10)) || !strings.Contains(warnings, "route=role:"+overCap) {
		t.Errorf("routed to a role of %d bytes, the warnings %.300q do not name event %d and its route", len(overCap), warnings, pastCap)
	}
	// awaitOutboxSettled waits for every event of the issue to publish, this later one included.
	commentOn("session:" + randText(32))
	awaitOutboxSettled(t, database, issue.Key, reply)
	if forwardedTo(published, overCap, pastCap) {
		t.Errorf("the comment's event was forwarded to the holder of the role of %d bytes", len(overCap))
	}
}

// events_person_words_destinations, whose entry size sets model.MaxRoleSubjectBytes, holds a
// person's events of the five word types alone, so a person's edit of a comment is no entry of it.
func TestARolePastTheSubjectBoundGetsAPersonsEditAndNotTheirComment(t *testing.T) {
	t.Parallel()
	published := &recordingOutboxPublisher{}
	handler, database, _ := newTestServer(t, testServerOptions{outboxPublisher: published, relay: true})
	issue := createInteractionIssue(t, handler, "TEST", "A role past the subject cap", "A spec")
	role := randText(2700)
	if patched := sessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "role:" + role, "actor": sessionActor(),
	}); patched.Code != http.StatusOK {
		t.Fatalf("a session routes the issue to a role of %d bytes: status=%d body=%.300s", len(role), patched.Code, patched.Body.String())
	}
	commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Who reads this?"}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("a person's comment on the issue: status=%d body=%.300s", commented.Code, commented.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID
	if edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Who reads this edit?"}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("the person edits the comment: status=%d body=%.300s", edited.Code, edited.Body.String())
	}
	created, edited := boundEventOf(t, database, "comment.created", comment), boundEventOf(t, database, "comment.edited", comment)

	if reason := recordedReasonOf(t, database, created, model.RecipientKindRole, role); reason != "" {
		t.Errorf("the comment's event records the role of %d bytes with the reason %q, want no row", len(role), reason)
	}
	if reason := recordedReasonOf(t, database, edited, model.RecipientKindRole, role); reason != model.RecipientReasonRoute {
		t.Errorf("the edit's event records the role of %d bytes with the reason %q, want %q", len(role), reason, model.RecipientReasonRoute)
	}
	awaitOutboxSettled(t, database, issue.Key, comment)
	if forwardedTo(published, role, created) {
		t.Errorf("the comment's event was forwarded to the holder of the role of %d bytes", len(role))
	}
	if !forwardedTo(published, role, edited) {
		t.Errorf("the edit's event was forwarded to no holder of the role of %d bytes", len(role))
	}
}

func forwardedTo(published *recordingOutboxPublisher, role string, event int64) bool {
	return slices.ContainsFunc(published.handedOn(contracts.RoleTopicPrefix+role), func(item contracts.Envelope) bool {
		return item.SourceEventID == strconv.FormatInt(event, 10)
	})
}

// An answer's parties are the references its text cites, and a party's target id, its name, is at
// most text.MaxTargetBytes, so the longest role an answer can name gets its row.
func TestAnAnswerNamingTheLongestRoleItsTextCanCiteRecordsItsRow(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "An answer party at the bound", "A spec")
	ask := createChangeableAsk(t, handler, issue.Key)
	role := randText(text.MaxTargetBytes)
	answerWithText(t, handler, ask.ID, "Ship it. [@Long](dispatch://role/"+role+") confirms.", nil)
	if recorded := answeredParties(t, database, ask.ID); len(recorded) != 1 || !slices.Equal(recorded[0].targets, []string{"role:" + role}) {
		t.Fatalf("the answer records the parties %.300v, want the role of %d bytes it names", recorded, len(role))
	}
	event := boundEventOf(t, database, "ask.answered", ask.ID)
	if reasons := recordedReasons(t, database, event); !slices.Contains(reasons, model.RecipientReasonAnswerParty) {
		t.Errorf("the answer's event records rows of the reasons %v, want its party's", reasons)
	}
}

func boundEventOf(t *testing.T, database *store.Store, eventType, id string) int64 {
	t.Helper()
	var event int64
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `
		select e.id, exists (select 1 from event_recipients_written w where w.event_id = e.id)
		from events e where e.type = $1 and e.payload->>'id' = $2
	`, eventType, id).Scan(&event, &marked); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, id, err)
	}
	if !marked {
		t.Fatalf("the %s event %d holds no mark, want the write's", eventType, event)
	}
	return event
}

func recordedReasons(t *testing.T, database *store.Store, event int64) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select reason from event_recipients where event_id = $1 order by place`, event)
	if err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatalf("read a row of event %d: %v", event, err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	return reasons
}

func recordedReasonOf(t *testing.T, database *store.Store, event int64, kind, addressee string) string {
	t.Helper()
	var reason string
	err := database.Pool.QueryRow(context.Background(), `
		select reason from event_recipients where event_id = $1 and addressee_kind = $2 and addressee = $3
	`, event, kind, addressee).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the row of event %d for the %s of %d bytes: %v", event, kind, len(addressee), err)
	}
	return reason
}

func requireNoSessionPastTheBound(t *testing.T, database *store.Store) {
	t.Helper()
	var long int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from event_recipients where addressee_kind = $1 and octet_length(addressee) > $2`,
		model.RecipientKindSession, native.NativeSessionIDMaxBytes).Scan(&long); err != nil {
		t.Fatalf("count the sessions past the bound: %v", err)
	}
	if long != 0 {
		t.Errorf("event_recipients holds %d session row(s) past the %d-byte bound, want none", long, native.NativeSessionIDMaxBytes)
	}
}
