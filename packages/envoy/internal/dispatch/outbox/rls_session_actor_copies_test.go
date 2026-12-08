package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const actorCopySeeing = "ses_actor_copy_seeing"
const actorCopyNarrow = "ses_actor_copy_narrow"

// actorCopyListed is the reader whose listener list decides what its own copy tells of another
// session.
const actorCopyListed = "ses_actor_copy_listed"

func copySessionActor() model.Actor {
	return model.Actor{Kind: "session", ID: subjectHidden,
		Origin: &model.ActorOrigin{SessionTitle: subjectTitle, Host: "hidden.example", Machine: "hidden-machine", Cwd: "/work/hidden", Tmux: "hidden", Pane: "2"},
		Owner:  new("alice"), Service: new("example/service"), Project: new(subjectPriv), Proven: true,
		Act: &model.ActorAct{Session: subjectHidden, TokenID: "hidden-token", TokenName: "hidden credential", Scopes: []string{"person"}, SessionProven: true}}
}

func copyPersonActor() model.Actor {
	return model.Actor{Kind: "user", ID: "alice", Proven: true, Act: copySessionActor().Act}
}

func copyHolders() []map[string]any {
	return []map[string]any{
		{"role": "tester", "session": subjectHidden, "recorded_at": fixtureTime},
		{"role": "implementer", "session": subjectSeen, "recorded_at": fixtureTime},
	}
}

// actorCopyReply follows the real ask-follower path: a session's comment does not notify the
// issue route. Both followers must receive a copy even though Notify is false.
func actorCopyReply(t *testing.T, database *store.Store, broker *events.Broker, key string, actor model.Actor, readers ...string) model.Event {
	t.Helper()
	ask := seedAsk(t, database, key, withholdAlice, "Where does the lantern go?")
	for _, reader := range readers {
		seedFollower(t, database, ask, reader)
	}
	comment := seedComment(t, database, key, actor, "The lantern goes here.", nil)
	if _, err := database.Pool.Exec(t.Context(), `update comments set ask_id = $2 where id = $1`, comment, ask); err != nil {
		t.Fatal(err)
	}
	return appendIssueCommentEvent(t, database, broker, key, "comment.created", actor,
		model.Comment{ID: comment, AskID: new(ask), Body: "The lantern goes here."})
}

func actorCopyItems(t *testing.T, publisher *recordingPublisher, event model.Event, keep func(string) bool) []contracts.Envelope {
	t.Helper()
	var items []contracts.Envelope
	for _, item := range publisher.all() {
		if item.SourceEventID == fmt.Sprint(event.ID) && keep(item.Topic) {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		t.Fatalf("event %d (%s) reached no required destination", event.ID, event.Type)
	}
	return items
}

func requireActorCopy(t *testing.T, item contracts.Envelope, event model.Event, hidden, shared bool) {
	t.Helper()
	var got struct {
		ID       int64                      `json:"id"`
		Actor    model.Actor                `json:"actor"`
		Payload  map[string]json.RawMessage `json:"payload"`
		Withheld []string                   `json:"withheld"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != event.ID {
		t.Fatalf("got event %d, want %d", got.ID, event.ID)
	}
	wantActor := event.Actor
	actorChanged := hidden && (wantActor.Kind == "session" || wantActor.Act != nil)
	if actorChanged {
		if wantActor.Kind == "session" {
			wantActor = model.Actor{Kind: "session", ID: subjectHidden}
		} else {
			wantActor.Act = &model.ActorAct{Session: subjectHidden}
		}
	}
	if !reflect.DeepEqual(got.Actor, wantActor) {
		t.Errorf("actor = %+v, want %+v: %s", got.Actor, wantActor, item.Payload)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &raw); err != nil {
		t.Fatal(err)
	}
	if hidden && event.Actor.Kind == "session" && string(raw["actor"]) != `{"kind":"session","id":"`+subjectHidden+`"}` {
		t.Errorf("hidden actor is not exactly its kind and id: %s", raw["actor"])
	}
	var wantEventMarkers, wantPayloadMarkers []string
	if shared && actorChanged {
		wantEventMarkers = []string{"actor"}
	}
	if !slices.Equal(got.Withheld, wantEventMarkers) || (wantEventMarkers == nil && raw["withheld"] != nil) {
		t.Errorf("event.withheld = %s, want %v", raw["withheld"], wantEventMarkers)
	}
	if event.Actor.Kind == "session" && item.SourceSession != event.Actor.ID {
		t.Errorf("SourceSession = %q, want opaque actor id %q", item.SourceSession, event.Actor.ID)
	}
	switch event.Type {
	case "comment.created":
		var author model.Actor
		if err := json.Unmarshal(got.Payload["author"], &author); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(author, wantActor) {
			t.Errorf("payload.author = %+v, want %+v", author, wantActor)
		}
		if hidden && event.Actor.Kind == "session" && string(got.Payload["author"]) != `{"id":"`+subjectHidden+`","kind":"session"}` {
			t.Errorf("payload.author is not exactly its id and kind: %s", got.Payload["author"])
		}
		if shared && hidden {
			wantPayloadMarkers = []string{"author"}
		}
	case "ask.edited":
		var rewrite struct {
			AskedBy model.Actor `json:"asked_by"`
		}
		if err := json.Unmarshal(got.Payload["rewrite"], &rewrite); err != nil {
			t.Fatal(err)
		}
		want := copyPersonActor()
		if hidden {
			want.Act = &model.ActorAct{Session: subjectHidden}
		}
		if !reflect.DeepEqual(rewrite.AskedBy, want) {
			t.Errorf("rewrite.asked_by = %+v, want %+v", rewrite.AskedBy, want)
		}
		if shared && hidden {
			wantPayloadMarkers = []string{"rewrite.asked_by"}
		}
	case "issue.role_holders_changed":
		for _, field := range []string{"holders", "previous_holders"} {
			var holders []map[string]any
			if err := json.Unmarshal(got.Payload[field], &holders); err != nil {
				t.Fatal(err)
			}
			want := copyHolders()
			if hidden {
				want = want[1:]
			}
			encoded, _ := json.Marshal(want)
			var wanted []map[string]any
			if err := json.Unmarshal(encoded, &wanted); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(holders, wanted) {
				t.Errorf("%s = %s, want %s", field, got.Payload[field], encoded)
			}
		}
		if shared && hidden {
			wantPayloadMarkers = []string{"holders", "previous_holders"}
		}
	}
	var markers []string
	if raw := got.Payload["withheld"]; raw != nil {
		if err := json.Unmarshal(raw, &markers); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(markers, wantPayloadMarkers) || (wantPayloadMarkers == nil && got.Payload["withheld"] != nil) {
		t.Errorf("payload.withheld = %s, want %v", got.Payload["withheld"], wantPayloadMarkers)
	}
}

func requireActorStored(t *testing.T, database *store.Store, event model.Event) {
	t.Helper()
	var actor, payload []byte
	if err := database.Pool.QueryRow(t.Context(), `select actor, payload from events where id = $1`, event.ID).Scan(&actor, &payload); err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct {
		raw  []byte
		want any
	}{{actor, event.Actor}, {payload, event.Payload}} {
		var got, want any
		encoded, err := json.Marshal(pair.want)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(pair.raw, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("stored row changed: %s, want %s", pair.raw, encoded)
		}
	}
}

func TestOutboxCopiesReduceOnlySessionsTheirReaderCannotSee(t *testing.T) {
	t.Parallel()
	for _, public := range []bool{false, true} {
		t.Run(fmt.Sprintf("all_public_%t", public), func(t *testing.T) {
			t.Parallel()
			w := newSubjectWorld(t, nil)
			if public {
				withholdExec(t, w.database, `update projects set visibility = 'public'`, `update people set member_kind = 'full'`)
			}
			recordTokenList(t, w.database, actorCopyNarrow, "TT")
			recordTokenList(t, w.database, actorCopySeeing, "TT", subjectPriv)
			withholdExec(t, w.database, `update issues set route = 'session:`+actorCopyNarrow+`' where key = 'T-1'`)
			claimIssue(t, w.database, "T-1", model.Actor{Kind: "session", ID: actorCopySeeing})
			comment := actorCopyReply(t, w.database, w.broker, "T-1", copySessionActor(), actorCopyNarrow, actorCopySeeing)
			person := actorCopyReply(t, w.database, w.broker, "T-1", copyPersonActor(), actorCopyNarrow, actorCopySeeing)
			holders := appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "issue.role_holders_changed", Actor: withholdAlice,
				Payload: map[string]any{"key": "T-1", "holders": copyHolders(), "previous_holders": copyHolders()}})
			// No actor site in this payload: a header-only change still has to rewrite the event.
			header := appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "issue.updated", Actor: copySessionActor(), Payload: map[string]any{"title": "Header only"}})
			rewrite := appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "ask.edited", Actor: withholdAlice,
				Payload: map[string]any{"id": "a-rewritten-ask", "quiet": true, "rewrite": model.AskRewriteEdit{AskedBy: copyPersonActor()}}})
			publisher := w.scan(t)
			for _, event := range []model.Event{comment, person, holders, header, rewrite} {
				for _, arm := range []struct {
					keep           func(string) bool
					hidden, shared bool
				}{
					{onTheTopic, !public, true}, {onTheSubjectOf(actorCopyNarrow), !public, false}, {onTheSubjectOf(actorCopySeeing), false, false},
				} {
					// These quiet event types publish only their owner-topic copy.
					if (event.ID == header.ID || event.ID == holders.ID || event.ID == rewrite.ID) && !arm.shared {
						continue
					}
					for _, item := range actorCopyItems(t, publisher, event, arm.keep) {
						requireActorCopy(t, item, event, arm.hidden, arm.shared)
						if public {
							var value any
							encoded, _ := json.Marshal(event.Payload)
							if err := json.Unmarshal(encoded, &value); err != nil {
								t.Fatal(err)
							}
							baseline := event
							baseline.Project, baseline.Payload = "TT", value
							want, err := envelope(baseline, "")
							if err != nil {
								t.Fatal(err)
							}
							if !bytes.Equal([]byte(item.Payload), []byte(want.Payload)) {
								t.Errorf("all-public copy changed bytes:\n%s\n%s", item.Payload, want.Payload)
							}
						}
					}
				}
				requireActorStored(t, w.database, event)
			}
		})
	}
}

// TestASessionsOwnCopyShowsASessionByItsCredentialListTiedOrNot: a session's own copy carries
// another session's whole actor only where the reader may be shown each private project that
// session acted in (access.SessionSeesProjectClause), whether a person is tied to the reader or
// not. That clause reads the listener's list while its answer has not expired, else the recorded
// token list, the one list that also decides which private keys the copy carries. subjectHidden
// acted in PRIV alone and replies to an ask on T-1, of the public TT, that the reader follows.
// Where the listener lists the reader without PRIV, the reader reads subjectHidden by kind and id
// alone: tied to nobody though its token list names PRIV, and tied to alice, who sees PRIV. Where
// the listener lists PRIV for the reader, it reads subjectHidden's whole actor: tied to nobody with
// no token list, and tied to alice.
func TestASessionsOwnCopyShowsASessionByItsCredentialListTiedOrNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// tied ties the reader to alice, a full member whom PRIV's list names.
		tied bool
		// listed is the listener's fresh list of the reader's projects; token is the reader's
		// recorded token list, none where nil.
		listed string
		token  []string
		hidden bool
	}{
		{name: "an_untied_session_listed_without_PRIV_reads_a_PRIV_session_by_kind_and_id_though_its_token_lists_PRIV",
			listed: `["TT"]`, token: []string{subjectPriv, "TT"}, hidden: true},
		{name: "an_untied_session_listed_with_PRIV_and_no_token_list_reads_a_PRIV_sessions_whole_actor",
			listed: `["` + subjectPriv + `", "TT"]`},
		{name: "a_session_tied_to_a_person_who_sees_PRIV_listed_without_PRIV_reads_a_PRIV_session_by_kind_and_id",
			tied: true, listed: `["TT"]`, hidden: true},
		{name: "a_session_tied_to_a_person_who_sees_PRIV_listed_with_PRIV_reads_a_PRIV_sessions_whole_actor",
			tied: true, listed: `["` + subjectPriv + `", "TT"]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newSubjectWorld(t, nil)
			if row.tied {
				withholdExec(t, w.database, `insert into session_owners (session_id, login) values ('`+actorCopyListed+`', 'alice')`)
			}
			if row.token != nil {
				recordTokenList(t, w.database, actorCopyListed, row.token...)
			}
			listenerRecordListing(t, w.database, actorCopyListed, row.listed, false)
			event := actorCopyReply(t, w.database, w.broker, "T-1", copySessionActor(), actorCopyListed)
			for _, item := range actorCopyItems(t, w.scan(t), event, onTheSubjectOf(actorCopyListed)) {
				requireActorCopy(t, item, event, row.hidden, false)
			}
			requireActorStored(t, w.database, event)
		})
	}
}

func TestRoleCopiesKeepSessionMasksAndMarkersAtHandover(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	busIssueWorld(t, rig.database, true)
	withholdExec(t, rig.database, `insert into session_projects (session_id, project_key) values ('`+subjectHidden+`', 'PRIV'), ('`+subjectSeen+`', 'PUBA')`, `insert into session_projects_filled default values`)
	recordTokenList(t, rig.database, actorCopySeeing, "PUBA", "PRIV")
	const role = "actor-copy-handover"
	withholdExec(t, rig.database, `update issues set route = 'role:`+role+`' where key = 'PUBA-1'`)
	comment := seedComment(t, rig.database, "PUBA-1", copyPersonActor(), "A kept reply.", nil)
	seedDelivery(t, rig.database, comment, "role:"+role, "", "failed")
	event := appendIssueCommentEvent(t, rig.database, rig.broker, "PUBA-1", "comment.created", copyPersonActor(), model.Comment{ID: comment, Body: "A kept reply.", Mentions: []model.Mention{{Target: "role:" + role, Delivery: "btw"}}})
	// The person's act names the hidden session on this real role-route copy.
	recv := rig.receiver(t, actorCopySeeing)
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() { claimed <- rig.claimUnder(role, actorCopySeeing, session.SessionEntry{SelfSubscribed: true}) })
	scanOnce(t, rig.publisherOn(publisher))
	if err := testwait.Receive(t, "the seeing holder's claim", claimed); err != nil {
		t.Fatal(err)
	}
	kept := keptCopies(t, rig.client, role)
	if len(kept) != 1 {
		t.Fatalf("kept %d copies, want one", len(kept))
	}
	for _, item := range []contracts.Envelope{kept[0], handedNow(t, recv, "the reduced actor at handover")} {
		requireActorCopy(t, item, event, true, true)
	}
	requireActorStored(t, rig.database, event)
}

func TestDelayedOutboxCopiesUseCurrentSessionSight(t *testing.T) {
	t.Parallel()
	for _, forward := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct_role_forward_%t", forward), func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			busIssueWorld(t, rig.database, false)
			withholdExec(t, rig.database, `insert into session_projects (session_id, project_key) values ('`+subjectHidden+`', 'PRIV'), ('`+subjectSeen+`', 'PUBA')`, `insert into session_projects_filled default values`)
			recordTokenList(t, rig.database, actorCopyNarrow, "PUBA")
			const role = "actor-copy-delayed"
			route := "role:" + role
			if forward {
				rig.claim(t, role, actorCopyNarrow, session.SessionEntry{SelfSubscribed: true})
			}
			withholdExec(t, rig.database, `update issues set route = '`+route+`' where key = 'PUBA-1'`)
			event := appendEvent(t, rig.database, rig.broker, model.Event{IssueKey: new("PUBA-1"), Type: "issue.updated", Actor: copyPersonActor(), Payload: map[string]any{"title": "Delayed actor"}})
			outbox := holding(t, rig.deps())
			if !forward {
				outbox.scan(context.Background(), unfenced{})
				lane := keptLane(t, rig.client, role)
				if len(lane) != 1 {
					t.Fatalf("kept %d copies, want one", len(lane))
				}
				requireActorCopy(t, envelopeOf(t, lane[0]), event, false, false)
				withholdExec(t, rig.database, `update projects set visibility = 'private' where key = 'PRIV'`)
				expire(t, rig.client, role, lane[0])
				outbox.passKeptExpiries(t.Context(), unfenced{})
				lane = keptLane(t, rig.client, role)
				if len(lane) != 2 {
					t.Fatalf("kept %d copies after expiry, want two", len(lane))
				}
				requireActorCopy(t, envelopeOf(t, lane[1]), event, true, true)
			} else {
				withholdExec(t, rig.database, `update projects set visibility = 'private' where key = 'PRIV'`)
				scanOnce(t, rig.publisherOn(holdAdvancePublisher{Publisher: rig.client, event: event.ID}))
				if published, backedOff := eventOutcome(t, rig.database, event.ID); published || !backedOff {
					t.Fatalf("refused event: published %t, backed off %t", published, backedOff)
				}
				dueNow(t, rig.database, event.ID)
				outbox.scan(t.Context(), unfenced{})
				copies := storedOn(t, rig.client, contracts.LegacyAgentSubject(actorCopyNarrow))
				if len(copies) != 1 {
					t.Fatalf("holder got %d copies, want one", len(copies))
				}
				requireActorCopy(t, envelopeOf(t, copies[0]), event, true, false)
			}
			requireActorStored(t, rig.database, event)
		})
	}
}

// Role-holder publications normally have only a topic copy. These rows deliberately seed the
// queue state, as the advances fallback tests do, to exercise its generic stored-copy path.
func TestHeldRoleHolderCopiesUseTheirActualReader(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	busIssueWorld(t, rig.database, true)
	withholdExec(t, rig.database,
		`insert into session_projects (session_id, project_key) values ('`+subjectHidden+`', 'PRIV'), ('`+subjectSeen+`', 'PUBA')`,
		`insert into session_projects_filled default values`)
	recordTokenList(t, rig.database, actorCopyNarrow, "PUBA")
	recordTokenList(t, rig.database, actorCopySeeing, "PUBA", "PRIV")
	event := appendEvent(t, rig.database, rig.broker, model.Event{IssueKey: new("PUBA-1"), Type: "issue.role_holders_changed", Actor: copySessionActor(),
		Payload: map[string]any{"key": "PUBA-1", "holders": copyHolders(), "previous_holders": copyHolders()}})
	// The real producer's topic copy is still required; no normally absent session route counts.
	scanOnce(t, rig.deps())
	topic := storedOn(t, rig.client, "notifications.dispatch.issue.PUBA-1.issue.role_holders_changed")
	if len(topic) != 1 {
		t.Fatalf("topic has %d copies, want one", len(topic))
	}
	requireActorCopy(t, envelopeOf(t, topic[0]), event, true, true)
	for _, reader := range []string{actorCopyNarrow, actorCopySeeing} {
		comment := seedComment(t, rig.database, "PUBA-1", withholdAlice, "The queue's owning comment.", nil)
		seedDelivery(t, rig.database, comment, "session:"+reader, reader, "failed")
		if _, err := rig.database.Pool.Exec(t.Context(), `insert into comment_fallback_copies
			(comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)`,
			comment, contracts.LegacyAgentSubject(reader), event.ID, reader); err != nil {
			t.Fatal(err)
		}
	}
	publisher := &recordingPublisher{}
	holding(t, rig.publisherOn(publisher)).publishFallbackCopies(t.Context(), unfenced{})
	for _, reader := range []string{actorCopyNarrow, actorCopySeeing} {
		for _, item := range actorCopyItems(t, publisher, event, onTheSubjectOf(reader)) {
			requireActorCopy(t, item, event, reader == actorCopyNarrow, false)
		}
	}
	requireActorStored(t, rig.database, event)
}

func TestCopyActorMaskPreservesEnvelopeMembersAndMergesPayloadMarkers(t *testing.T) {
	t.Parallel()
	w := newSubjectWorld(t, nil)
	actor := copySessionActor()
	event := appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: actor,
		Payload: map[string]any{
			"author": actor, "reply_block": map[string]any{"deleted_by": actor, "text": ""},
			"withheld": []string{"references_changed"},
		}})
	item, err := envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	item.Payload = item.Payload[:len(item.Payload)-1] + `,"trees":{"payload.body":{"type":"doc"}},"later":{"keeps":[3,2,1]}}`
	original := item
	masks := newCopyMasks(Deps{Store: w.database})
	masked, skip, err := masks.envelopeFor(t.Context(), item, deliverymask.SharedReader("TT"))
	if err != nil || skip {
		t.Fatalf("masked copy: skip %t, %v", skip, err)
	}
	if masked.SourceSession != subjectHidden {
		t.Errorf("SourceSession = %q", masked.SourceSession)
	}
	unchanged := masked
	unchanged.Payload = original.Payload
	if !reflect.DeepEqual(unchanged, original) {
		t.Errorf("mask changed envelope members: %+v -> %+v", original, unchanged)
	}
	var before, after map[string]json.RawMessage
	if err := json.Unmarshal([]byte(original.Payload), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(masked.Payload), &after); err != nil {
		t.Fatal(err)
	}
	for key, value := range before {
		if key != "actor" && key != "payload" && !bytes.Equal(value, after[key]) {
			t.Errorf("event member %s changed: %s -> %s", key, value, after[key])
		}
	}
	if string(after["actor"]) != `{"kind":"session","id":"`+subjectHidden+`"}` || string(after["withheld"]) != `["actor"]` {
		t.Errorf("event actor or markers: %s", masked.Payload)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(after["payload"], &payload); err != nil {
		t.Fatal(err)
	}
	if string(payload["withheld"]) != `["author","references_changed","reply_block"]` {
		t.Errorf("merged payload markers = %s", payload["withheld"])
	}
	if bytes.Contains(after["payload"], []byte(subjectTitle)) {
		t.Errorf("a nested actor kept its hidden title: %s", after["payload"])
	}
	// A handover never restores data or discards earlier markers, even for a seeing session.
	recordTokenList(t, w.database, actorCopySeeing, "TT", subjectPriv)
	again, skip, err := newCopyMasks(Deps{Store: w.database}).envelopeFor(t.Context(), masked, deliverymask.SessionReader(actorCopySeeing))
	if err != nil || skip || !reflect.DeepEqual(again, masked) {
		t.Errorf("handover changed an already reduced copy: %+v, skip %t, %v", again, skip, err)
	}
	requireActorStored(t, w.database, event)
}
