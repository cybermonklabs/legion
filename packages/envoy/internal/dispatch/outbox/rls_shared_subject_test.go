package outbox

// rls_shared_subject_test.go holds the rows S1 to S6 on the event bus: a copy carries a delivery to
// a session its readers may not learn of as a delivery to a session id that does not exist
// (delivery_subjects.go), on the issue's topic, which many sessions read, and on a session's own
// subject, which carries what that session sees.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The sessions and the people of the rows. T-1's project, seedIssue's TT, is public, subjectPriv
// is private and lists alice alone, and subjectOther is public and lists nobody.
const (
	subjectPriv  = "PRIV"
	subjectOther = "OTHER"
	// subjectHidden has acted in subjectPriv, so a reader who does not see subjectPriv does not
	// see it (access.SessionClause).
	subjectHidden = "ses_subject_hidden"
	// subjectSeen has acted in TT alone, so every reader of TT sees it.
	subjectSeen = "ses_subject_seen"
	// subjectElsewhere has acted in subjectOther alone: an open viewer sees it, and a limited
	// member whom subjectOther's list does not name does not.
	subjectElsewhere = "ses_subject_elsewhere"
	// subjectNew has acted in no project, and no listener record lists it.
	subjectNew = "ses_subject_new"
	// subjectMissing is the session id that does not exist: no row of any table names it.
	subjectMissing = "ses_subject_missing"
	// subjectRouted is the session T-1 routes to in the rows that judge a session's own copy.
	subjectRouted = "ses_subject_reader"
	// subjectTitle is the title the stored receipts give a session's attempt, which no copy of a
	// hidden session's may carry.
	subjectTitle = "The agent of PRIV"
	// subjectFull is a full member no list names; subjectLimited is a limited member TT's list
	// names and subjectPriv's does not.
	subjectFull    = "full@subject.example"
	subjectLimited = "limited@subject.example"
)

// subjectWorld is a row's database and broker.
type subjectWorld struct {
	database *store.Store
	broker   *events.Broker
}

// newSubjectWorld is T-1, routed to route, with subjectPriv private and subjectOther public, the
// sessions' acts recorded, and the session ties filled, as cmd/dispatch's backfill leaves them.
func newSubjectWorld(t *testing.T, route *string) *subjectWorld {
	t.Helper()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", route)
	withholdExec(t, database,
		`insert into projects (key, name, default_assignee) values ('`+subjectPriv+`', 'Private', 'alice'), ('`+subjectOther+`', 'Other', 'alice')`,
		`update projects set visibility = 'private' where key = '`+subjectPriv+`'`,
		`insert into people (email, member_kind) values ('alice', 'full'), ('`+subjectFull+`', 'full'), ('`+subjectLimited+`', 'restricted')
			on conflict (email) do update set member_kind = excluded.member_kind`,
		`insert into project_access (project_key, principal_kind, principal, added_by)
			values ('`+subjectPriv+`', 'person', 'alice', '{"kind":"user","id":"alice"}')`,
		`insert into session_projects (session_id, project_key) values
			('`+subjectHidden+`', '`+subjectPriv+`'), ('`+subjectSeen+`', 'TT'), ('`+subjectElsewhere+`', '`+subjectOther+`')`,
		`insert into session_projects_filled default values`,
	)
	return &subjectWorld{database: database, broker: events.NewBroker()}
}

// listLimited names subjectLimited on project's list.
func (w *subjectWorld) listLimited(t *testing.T, project string) {
	t.Helper()
	withholdExec(t, w.database, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('`+project+`', 'person', '`+subjectLimited+`', '{"kind":"user","id":"alice"}')`)
}

// mentionEvents appends, for a mention of session on T-1, the comment.created whose mention row
// pins pin ("" for none) and the comment.delivery receipt of its attempt, settled in state with
// failure, as the comment handler and its sender store them.
func (w *subjectWorld) mentionEvents(t *testing.T, session, pin, state, failure string) (created, receipt model.Event) {
	t.Helper()
	body := "Over to " + session + "."
	commentID := seedComment(t, w.database, "T-1", withholdAlice, body, nil)
	seedDelivery(t, w.database, commentID, "session:"+session, pin, state)
	var pinned *string
	if pin != "" {
		pinned = &pin
	}
	mention := model.Mention{Target: "session:" + session, Delivery: "btw", SessionID: pinned}
	created = appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: withholdAlice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{mention}}}})
	receipt = appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "comment.delivery", Actor: withholdAlice,
		Payload: model.CommentDeliveryEventPayload{
			CommentID: commentID, Target: "session:" + session, Attempt: 1, Delivery: "btw", SessionID: pinned, State: state, Error: failure,
		}})
	return created, receipt
}

// messageEvents appends, for a message on T-1 to session in btw whose first attempt is stored in
// state, the message.delivery receipt titled title, and, where accepted, the session's
// message.accepted.
func (w *subjectWorld) messageEvents(t *testing.T, session, state, title string, accepted bool) (receipt model.Event, accept *model.Event) {
	t.Helper()
	messageID := seedMessage(t, w.database, "T-1", withholdAlice, "A note for "+session+".", nil)
	withholdExec(t, w.database,
		`update messages set target = 'session:`+session+`' where id = '`+messageID+`'`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			values ('`+messageID+`', 1, 'btw', '`+session+`', '`+state+`', '{"kind":"user","id":"alice"}')`,
	)
	receipt = appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "message.delivery", Actor: withholdAlice,
		Payload: model.MessageDeliveryEventPayload{
			MessageID: messageID, Attempt: 1, Delivery: "btw", SessionID: session, Target: "session:" + session, Title: title, State: state,
		}})
	if accepted {
		event := appendEvent(t, w.database, w.broker, model.Event{IssueKey: new("T-1"), Type: "message.accepted",
			Actor:   model.Actor{Kind: "session", ID: session},
			Payload: model.MessageAcceptedEventPayload{MessageID: messageID, Attempt: 1, SessionID: session, AcceptedAs: "aside", Target: "session:" + session}})
		accept = &event
	}
	return receipt, accept
}

// scan runs one batch of the outbox over the world and answers what it published.
func (w *subjectWorld) scan(t *testing.T) *recordingPublisher {
	t.Helper()
	publisher := &recordingPublisher{}
	scanOnce(t, Deps{Store: w.database, Publisher: publisher, Broker: w.broker})
	return publisher
}

// envelopesOf is the envelope of each copy publisher was given of event on a subject that keep
// admits, as it was published.
func envelopesOf(publisher *recordingPublisher, event model.Event, keep func(subject string) bool) []json.RawMessage {
	envelopes := []json.RawMessage{}
	for _, item := range publisher.all() {
		if item.SourceEventID == fmt.Sprint(event.ID) && keep(item.Topic) {
			envelopes = append(envelopes, json.RawMessage(item.Payload))
		}
	}
	return envelopes
}

// carried is the payload of each copy publisher was given of event on a subject that keep admits.
func carried(t *testing.T, publisher *recordingPublisher, event model.Event, keep func(subject string) bool) []json.RawMessage {
	t.Helper()
	payloads := []json.RawMessage{}
	for _, envelope := range envelopesOf(publisher, event, keep) {
		var copied struct {
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(envelope, &copied); err != nil {
			t.Fatalf("decode a copy of event %d: %v", event.ID, err)
		}
		payloads = append(payloads, copied.Payload)
	}
	return payloads
}

// keyOrder is every key of raw, one JSON value, in the order raw lists it, nested keys included:
// each object as {key,key{...},...} and each array as [...], with no scalar, so two copies read
// the same exactly where they list their keys alike at every depth.
func keyOrder(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) > 0 && raw[0] == '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		orders := make([]string, len(items))
		for index, item := range items {
			orders[index] = keyOrder(t, item)
		}
		return "[" + strings.Join(orders, ",") + "]"
	case len(raw) > 0 && raw[0] == '{':
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if _, err := decoder.Token(); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		keys := []string{}
		for decoder.More() {
			key, err := decoder.Token()
			var value json.RawMessage
			if err == nil {
				err = decoder.Decode(&value)
			}
			if err != nil {
				t.Fatalf("decode %s: %v", raw, err)
			}
			keys = append(keys, fmt.Sprint(key)+keyOrder(t, value))
		}
		return "{" + strings.Join(keys, ",") + "}"
	}
	return ""
}

// onTheTopic admits the issue's topic family, which every session that follows T-1 reads.
func onTheTopic(subject string) bool {
	return strings.HasPrefix(subject, "notifications.dispatch.issue.")
}

// onTheSubjectOf admits session's own subject.
func onTheSubjectOf(session string) func(string) bool {
	return func(subject string) bool { return subject == contracts.LegacyAgentSubject(session) }
}

// payloadShape is what payload tells its reader of session: every key but the post's own id and
// the time, each value with session's id written as <id>.
func payloadShape(t *testing.T, payload json.RawMessage, session string) string {
	t.Helper()
	var keys map[string]any
	if err := json.Unmarshal(payload, &keys); err != nil {
		t.Fatalf("decode payload %s: %v", payload, err)
	}
	for _, key := range []string{"id", "comment_id", "message_id", "created_at"} {
		delete(keys, key)
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	if session == "" {
		return string(encoded)
	}
	return strings.ReplaceAll(string(encoded), session, "<id>")
}

// requireCarriedAsMissing fails t unless every copy of hidden on a subject keep admits tells its
// reader of subjectHidden what the copies of missing, the same event of subjectMissing's, tell of
// it, and lists the keys of its payload and of its envelope as they do, as what names the event.
func requireCarriedAsMissing(t *testing.T, what string, publisher *recordingPublisher, hidden, missing model.Event, keep func(string) bool) {
	t.Helper()
	got, want := carried(t, publisher, hidden, keep), carried(t, publisher, missing, keep)
	if len(got) == 0 || len(got) != len(want) {
		t.Fatalf("%s: %d copies of %s's event and %d of %s's, want the same number and at least one", what, len(got), subjectHidden, len(want), subjectMissing)
	}
	for index := range got {
		if hiddenShape, missingShape := payloadShape(t, got[index], subjectHidden), payloadShape(t, want[index], subjectMissing); hiddenShape != missingShape {
			t.Errorf("%s: the copy about %s reads\n  %s\nwhere the same about %s, which does not exist, reads\n  %s", what, subjectHidden, hiddenShape, subjectMissing, missingShape)
		}
		if hiddenOrder, missingOrder := keyOrder(t, got[index]), keyOrder(t, want[index]); hiddenOrder != missingOrder {
			t.Errorf("%s: the payload of the copy about %s lists its keys\n  %s\nwhere the same about %s, which does not exist, lists them\n  %s", what, subjectHidden, hiddenOrder, subjectMissing, missingOrder)
		}
	}
	// The envelope's own keys, its payload's among them, at every depth.
	hiddenEnvelopes, missingEnvelopes := envelopesOf(publisher, hidden, keep), envelopesOf(publisher, missing, keep)
	for index := range hiddenEnvelopes {
		if hiddenOrder, missingOrder := keyOrder(t, hiddenEnvelopes[index]), keyOrder(t, missingEnvelopes[index]); hiddenOrder != missingOrder {
			t.Errorf("%s: the envelope of the copy about %s lists its keys\n  %s\nwhere the same about %s, which does not exist, lists them\n  %s", what, subjectHidden, hiddenOrder, subjectMissing, missingOrder)
		}
	}
}

// requireCarriedTrue fails t unless every copy of event on a subject keep admits carries the
// stored payload, and there is at least one.
func requireCarriedTrue(t *testing.T, what string, publisher *recordingPublisher, event model.Event, keep func(string) bool) {
	t.Helper()
	stored, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode event %d's payload: %v", event.ID, err)
	}
	copies := carried(t, publisher, event, keep)
	if len(copies) == 0 {
		t.Fatalf("%s: no copy of event %d (%s) was published: the row proves nothing", what, event.ID, event.Type)
	}
	for _, payload := range copies {
		if payloadShape(t, payload, "") != payloadShape(t, stored, "") {
			t.Errorf("%s: a copy carries %s, want the stored %s", what, payload, stored)
		}
	}
}

// requireMissingFrom fails t if publisher was given any copy of event on a subject keep admits.
func requireMissingFrom(t *testing.T, what string, publisher *recordingPublisher, event model.Event, keep func(string) bool) {
	t.Helper()
	if copies := carried(t, publisher, event, keep); len(copies) != 0 {
		t.Errorf("%s: %d copies of event %d (%s) were published, want none: %s", what, len(copies), event.ID, event.Type, copies)
	}
}

// requireNoTitle fails t if any copy publisher was given names subjectTitle.
func requireNoTitle(t *testing.T, publisher *recordingPublisher) {
	t.Helper()
	for _, item := range publisher.all() {
		if strings.Contains(item.Payload, subjectTitle) {
			t.Errorf("the copy on %s names %s's title %q: %s", item.Topic, subjectHidden, subjectTitle, item.Payload)
		}
	}
}

// requireMentionPin fails t unless every copy of created on session's own subject pins its one
// mention to pin, "" for none.
func requireMentionPin(t *testing.T, what string, publisher *recordingPublisher, created model.Event, session, pin string) {
	t.Helper()
	copies := carried(t, publisher, created, onTheSubjectOf(session))
	if len(copies) == 0 {
		t.Fatalf("%s: no copy of the comment reached %s's own subject: the row proves nothing", what, session)
	}
	for _, payload := range copies {
		var post struct {
			Mentions []model.Mention `json:"mentions"`
		}
		if err := json.Unmarshal(payload, &post); err != nil {
			t.Fatalf("%s: decode %s: %v", what, payload, err)
		}
		if len(post.Mentions) != 1 || pinOf(post.Mentions[0].SessionID) != pin {
			t.Errorf("%s: %s's own copy carries the mentions %+v, want one pinned to %q", what, session, post.Mentions, pin)
		}
	}
}

// pinOf is the session pin names, "" for none.
func pinOf(pin *string) string {
	if pin == nil {
		return ""
	}
	return *pin
}

// TestASharedSubjectCarriesAHiddenSessionsDeliveryAsAMissingOne holds the event bus's copies. The
// issue topic of a public issue carries a delivery to a session that acted in a private project as
// it carries one to a session id that does not exist, each key of a copy and of its envelope in the
// same order: the comment.created mention, the comment.delivery and message.delivery receipts, no
// title and no message.accepted (S1). A
// session every reader of the topic sees keeps its true state there (S2), every copy is the stored
// one with no private project, a limited member the project does not list beside it included (S3), and a limited member the project lists is one of the topic's
// readers, whether or not a project is private (S4). A session's own copy carries what that session sees: the hidden session as a
// missing one where a person tied to it does not see the session, a limited member among them
// (S5), and, for a session tied to nobody, where the session acted in a private project the
// reader's token does not list, truly where it does (S6).
func TestASharedSubjectCarriesAHiddenSessionsDeliveryAsAMissingOne(t *testing.T) {
	t.Parallel()
	t.Run("S1_the_issue_topic_carries_a_missing_session", func(t *testing.T) {
		t.Parallel()
		w := newSubjectWorld(t, nil)
		hiddenCreated, hiddenMention := w.mentionEvents(t, subjectHidden, subjectHidden, "sent", "")
		missingCreated, missingMention := w.mentionEvents(t, subjectMissing, "", "failed", "no live session "+subjectMissing)
		hiddenMessage, accepted := w.messageEvents(t, subjectHidden, "sent", subjectTitle, true)
		missingMessage, _ := w.messageEvents(t, subjectMissing, "queued", "", false)
		publisher := w.scan(t)
		requireCarriedAsMissing(t, "comment.created", publisher, hiddenCreated, missingCreated, onTheTopic)
		requireCarriedAsMissing(t, "comment.delivery", publisher, hiddenMention, missingMention, onTheTopic)
		requireCarriedAsMissing(t, "message.delivery", publisher, hiddenMessage, missingMessage, onTheTopic)
		requireMissingFrom(t, "message.accepted of "+subjectHidden, publisher, *accepted, func(string) bool { return true })
		requireNoTitle(t, publisher)
		if published, _ := eventOutcome(t, w.database, accepted.ID); !published {
			t.Errorf("the message.accepted of %s, carried to nobody, is not settled published", subjectHidden)
		}
	})
	t.Run("S2_a_session_every_reader_sees_keeps_its_state", func(t *testing.T) {
		t.Parallel()
		w := newSubjectWorld(t, nil)
		created, receipt := w.mentionEvents(t, subjectSeen, subjectSeen, "sent", "")
		message, _ := w.messageEvents(t, subjectSeen, "sent", subjectTitle, false)
		publisher := w.scan(t)
		requireCarriedTrue(t, "comment.created", publisher, created, onTheTopic)
		requireCarriedTrue(t, "comment.delivery", publisher, receipt, onTheTopic)
		requireCarriedTrue(t, "message.delivery", publisher, message, onTheTopic)
	})
	t.Run("S3_no_private_project_changes_nothing", func(t *testing.T) {
		t.Parallel()
		w := newSubjectWorld(t, nil)
		withholdExec(t, w.database, `update projects set visibility = 'public' where key = '`+subjectPriv+`'`,
			`update people set member_kind = 'full'`)
		created, receipt := w.mentionEvents(t, subjectHidden, subjectHidden, "sent", "")
		message, accepted := w.messageEvents(t, subjectHidden, "sent", subjectTitle, true)
		// A session that acted nowhere is one only a private project's readers may be hidden.
		_, nowhere := w.mentionEvents(t, subjectNew, subjectNew, "sent", "")
		publisher := w.scan(t)
		requireCarriedTrue(t, "comment.created", publisher, created, onTheTopic)
		requireCarriedTrue(t, "comment.delivery", publisher, receipt, onTheTopic)
		requireCarriedTrue(t, "message.delivery", publisher, message, onTheTopic)
		requireCarriedTrue(t, "message.accepted", publisher, *accepted, onTheTopic)
		requireCarriedTrue(t, "the receipt of "+subjectNew, publisher, nowhere, onTheTopic)
		// With no private project but a limited member TT's list does not name, the topic's one
		// reader is an open viewer, who sees every session while no project is private: a session
		// that acted nowhere is carried as stored too.
		w = newSubjectWorld(t, nil)
		withholdExec(t, w.database, `update projects set visibility = 'public' where key = '`+subjectPriv+`'`)
		_, fresh := w.mentionEvents(t, subjectNew, subjectNew, "sent", "")
		requireCarriedTrue(t, "the receipt of "+subjectNew+" beside an unlisted limited member", w.scan(t), fresh, onTheTopic)
	})
	t.Run("S4_a_limited_member_is_a_reader_of_the_topic", func(t *testing.T) {
		t.Parallel()
		// The limited member reads TT's topic where its list names him, with subjectPriv private
		// and with no project private at all: he sees no session that acted only in projects his
		// list does not name either way.
		for _, arm := range []struct{ listed, private bool }{{false, true}, {true, true}, {true, false}} {
			w := newSubjectWorld(t, nil)
			if arm.listed {
				w.listLimited(t, "TT")
			}
			if !arm.private {
				withholdExec(t, w.database, `update projects set visibility = 'public' where key = '`+subjectPriv+`'`)
			}
			_, elsewhere := w.mentionEvents(t, subjectElsewhere, subjectElsewhere, "sent", "")
			_, seen := w.mentionEvents(t, subjectSeen, subjectSeen, "sent", "")
			publisher := w.scan(t)
			requireCarriedTrue(t, "the receipt of "+subjectSeen, publisher, seen, onTheTopic)
			copies := carried(t, publisher, elsewhere, onTheTopic)
			if len(copies) == 0 {
				t.Fatalf("no copy of %s's receipt reached the topic: the row proves nothing", subjectElsewhere)
			}
			for _, payload := range copies {
				var receipt model.CommentDeliveryEventPayload
				if err := json.Unmarshal(payload, &receipt); err != nil {
					t.Fatalf("decode %s: %v", payload, err)
				}
				missing := receipt.State == "failed" && receipt.SessionID == nil && receipt.Error == "no live session "+subjectElsewhere
				switch {
				case arm.listed && !missing:
					t.Errorf("with %s, a limited member who does not see %s, listed on TT (a project private: %t), the topic carries %s's receipt %s, want it failed as a missing session's", subjectLimited, subjectOther, arm.private, subjectElsewhere, payload)
				case !arm.listed && (receipt.State != "sent" || pinOf(receipt.SessionID) != subjectElsewhere):
					t.Errorf("with no limited member reading TT, the topic carries %s's receipt %s, want it sent to %s: the row proves nothing", subjectElsewhere, payload, subjectElsewhere)
				}
			}
		}
	})
	t.Run("S5_a_sessions_own_copy_follows_its_persons_sight", func(t *testing.T) {
		t.Parallel()
		route := "session:" + subjectRouted
		for _, arm := range []struct {
			label  string
			people []string
			sees   bool
		}{
			{"tied to a person who sees PRIV", []string{"alice"}, true},
			{"tied to a full member who does not see PRIV", []string{subjectFull}, false},
			{"tied to alice and a limited member who does not see PRIV", []string{"alice", subjectLimited}, false},
		} {
			w := newSubjectWorld(t, &route)
			w.listLimited(t, "TT")
			for _, person := range arm.people {
				withholdExec(t, w.database, `insert into session_owners (session_id, login) values ('`+subjectRouted+`', '`+person+`')`)
			}
			created, _ := w.mentionEvents(t, subjectHidden, subjectHidden, "sent", "")
			pin := ""
			if arm.sees {
				pin = subjectHidden
			}
			requireMentionPin(t, arm.label, w.scan(t), created, subjectRouted, pin)
		}
	})
	t.Run("S6_an_untied_session_follows_its_tokens_projects", func(t *testing.T) {
		t.Parallel()
		route := "session:" + subjectRouted
		for _, arm := range []struct {
			label string
			list  string
			sees  bool
		}{
			{"a token that lists PRIV", subjectPriv, true},
			{"a token that lists another project", subjectOther, false},
		} {
			w := newSubjectWorld(t, &route)
			recordTokenListExpiring(t, w.database, subjectRouted, time.Now().Add(time.Hour), arm.list)
			created, _ := w.mentionEvents(t, subjectHidden, subjectHidden, "sent", "")
			pin := ""
			if arm.sees {
				pin = subjectHidden
			}
			requireMentionPin(t, arm.label, w.scan(t), created, subjectRouted, pin)
		}
	})
}
