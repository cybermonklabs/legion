package outbox

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNoDeliveryWritesTheDeliveredLink(t *testing.T) {
	t.Parallel()
	const routed, answering, mentioned, direct, first, second, late = "ses-routed", "ses-answering", "ses-mentioned", "ses-direct", "ses-first", "ses-second", "ses-late"
	sessions := map[string]string{}
	for _, session := range []string{routed, answering, mentioned, direct, first, second} {
		sessions[session] = answersStored
	}
	rig := newRelayRig(t, newStandInListener(t, sessions, nil))
	seedExec(t, rig.database, "route the issue", `update issues set route = $2 where key = $1`, relayIssue, "session:"+routed)
	got := map[string]string{}

	lateEvent := insertUnmarkedEvent(t, rig.database, copiedComment(1))
	storetest.WriteRecipientRows(t, rig.database, lateEvent.ID, model.PersonWordsEventTypesSQL,
		[]storetest.RecipientRow{{Kind: model.RecipientKindSession, Addressee: late, Reason: model.RecipientReasonFollower, Place: 1}})
	got[late] = writeTheCommentOf(t, rig.database, lateEvent)
	publishWithoutACopy(t, rig.database, lateEvent)
	deps := New(Deps{Store: rig.database}).deps
	sent := &batchEvent{
		pendingEvent:   pendingEvent{event: lateEvent},
		destinationsOf: []destination{{subject: contracts.LegacyAgentSubject(late), reason: model.RecipientReasonFollower}},
		outcome:        outcome{reached: []string{contracts.LegacyAgentSubject(late)}},
	}
	deps.late.keep([]*batchEvent{sent}, false, nil)
	if err := deps.late.record(t.Context()); err != nil {
		t.Fatalf("record the late copy: %v", err)
	}

	got[answering] = rig.mention(t, "Answer before the send is settled.", nil, "session:"+answering)
	send := func(path string, header http.Header, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of POST %s: %v", path, err)
		}
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
		request.Header = header
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	createdID(t, "the answer", send("/api/v1/comments/"+got[answering]+"/reply", http.Header{"Authorization": {"Bearer agent-token"}},
		map[string]any{"actor": map[string]any{"kind": "session", "id": answering}, "attempt": 1, "body": "Answered."}))

	rig.runRelay(t, nil)
	got[mentioned] = rig.mention(t, "A word for you.", nil, "session:"+mentioned)
	got[routed] = got[mentioned]
	got[direct] = rig.directMessage(t, direct, "To you alone.")
	broadcast := createdID(t, "the broadcast", send("/api/v2/broadcasts",
		http.Header{"X-Dispatch-User": {"alice"}, contracts.IdempotencyKeyHeader: {uuid.NewString()}},
		map[string]any{"body": "To you both.", "delivery": "btw", "session_ids": []string{first, second}}))
	for _, session := range []string{first, second} {
		var copied string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select id from comments where broadcast_id = $1 and direct_session_id = $2`, broadcast, session).Scan(&copied); err != nil {
			t.Fatalf("read the broadcast's post to %s: %v", session, err)
		}
		got[session] = copied
	}

	testwait.Until(t, "each attempt to end and each event to be published", func() (open int, done bool) {
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select (select count(*) from comment_deliveries where state = 'pending')
			     + (select count(*) from event_delivery where published_at is null)`).Scan(&open); err != nil {
			t.Fatalf("count what is still on its way: %v", err)
		}
		return open, open == 0
	})
	for session, post := range got {
		var copied, attempted bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select exists (select from event_recipients r join event_delivery e on e.id = r.event_id
			               where r.comment_id = $1 and r.addressee_kind = $2 and r.addressee = $3 and $4 = any(e.published_destinations)),
			       exists (select from comment_deliveries where comment_id = $1 and session_id = $3 and state = $5)`,
			post, model.RecipientKindSession, session, contracts.LegacyAgentSubject(session), model.DeliveryStateSent).Scan(&copied, &attempted); err != nil {
			t.Fatalf("read what records post %s for %s: %v", post, session, err)
		}
		if byCopy := session == routed || session == late; byCopy && !copied || !byCopy && !attempted {
			t.Errorf("post %s reached %s: its event names the session %t, and an attempt is sent to it %t; want the first for a copy and the second for a send",
				post, session, copied, attempted)
		}
	}
	rows, err := rig.database.Pool.Query(t.Context(), `
		select from_kind || ' ' || from_id || ' to ' || to_kind || ' ' || to_id from graph_tuples where kind = $1 order by seq`, graphstore.TupleDeliveredTo)
	if err != nil {
		t.Fatal(err)
	}
	links, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Errorf("the deliveries wrote the links %q, want none", links)
	}
}
