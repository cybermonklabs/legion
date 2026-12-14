package outbox

// rls_shared_subject_test.go holds the rows S1 to S6 on the event bus: a copy carries a delivery to
// a session its readers may not learn of as a delivery to a session id that does not exist
// (delivery_subjects.go), on the issue's topic, which many sessions read, and on a session's own
// subject, which carries what that session sees.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/keyordertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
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
		if hiddenOrder, missingOrder := keyordertest.Of(t, got[index]), keyordertest.Of(t, want[index]); hiddenOrder != missingOrder {
			t.Errorf("%s: the payload of the copy about %s lists its keys\n  %s\nwhere the same about %s, which does not exist, lists them\n  %s", what, subjectHidden, hiddenOrder, subjectMissing, missingOrder)
		}
	}
	// The envelope's own keys, its payload's among them, at every depth.
	hiddenEnvelopes, missingEnvelopes := envelopesOf(publisher, hidden, keep), envelopesOf(publisher, missing, keep)
	for index := range hiddenEnvelopes {
		if hiddenOrder, missingOrder := keyordertest.Of(t, hiddenEnvelopes[index]), keyordertest.Of(t, missingEnvelopes[index]); hiddenOrder != missingOrder {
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
// reader's token does not list, truly where it does (S6). One credential list decides which
// sessions a reader may learn of, whether a person is tied to it or not
// (deliverymask.Readers.ownSight), so S5's reader holds a token list
// that names PRIV in every arm: the credential limit then covers PRIV, and its persons alone
// decide.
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
			// The reader's one credential list, here its token's with no listener list beside it,
			// covers PRIV in every arm, so only the persons tied to the reader decide whether it
			// learns of subjectHidden (v120's one credential rule).
			recordTokenListExpiring(t, w.database, subjectRouted, time.Now().Add(time.Hour), subjectPriv)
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

// busIssueWorld holds the projects and issues used by the issue-copy rows.
func busIssueWorld(t *testing.T, database *store.Store, private bool) {
	t.Helper()
	withholdExec(t, database,
		`insert into projects (key, name, default_assignee) values
			('PUBA', 'Public A', 'alice'), ('PUBB', 'Public B', 'alice'),
			('PRIV', 'Private', 'alice'), ('PRIX', 'Other private', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('PUBA-1', 'PUBA', 1, 'Public root', '{"kind":"user","id":"alice"}', 'U'),
			('PUBA-2', 'PUBA', 2, 'Public child', '{"kind":"user","id":"alice"}', 'V'),
			('PUBA-3', 'PUBA', 3, 'Public blocker', '{"kind":"user","id":"alice"}', 'W'),
			('PUBB-1', 'PUBB', 1, 'Other public issue', '{"kind":"user","id":"alice"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'Private parent', '{"kind":"user","id":"alice"}', 'U'),
			('PRIV-2', 'PRIV', 2, 'Private blocker', '{"kind":"user","id":"alice"}', 'V'),
			('PRIV-3', 'PRIV', 3, 'Private child', '{"kind":"user","id":"alice"}', 'W'),
			('PRIX-1', 'PRIX', 1, 'Other private issue', '{"kind":"user","id":"alice"}', 'U')`,
		`update issues set parent_key = 'PRIV-1' where key = 'PUBA-2'`,
		`update issues set priority = 1 where key = 'PRIV-1'`,
	)
	if private {
		withholdExec(t, database, `update projects set visibility = 'private' where key in ('PRIV', 'PRIX')`)
	}
}

func busIssuePayload() map[string]any {
	return map[string]any{
		"key": "PUBA-2", "title": "Public child", "parent": "PRIV-1", "ancestors": []string{"PRIV-1"},
		"blocked_by": []string{"PRIV-2", "PUBA-3"}, "priority_from": "PRIV-1", "resolved_priority": 1,
		"changed": []string{"title"},
	}
}

func requireBusIssueMask(t *testing.T, payload []byte, hidden string, withheld []string) map[string]json.RawMessage {
	t.Helper()
	if hidden != "" && bytes.Contains(payload, []byte(hidden)) {
		t.Errorf("the copy names %s: %s", hidden, payload)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("decode the copy: %v", err)
	}
	var got []string
	if raw, held := fields["withheld"]; held {
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("decode withheld: %v", err)
		}
		if withheld == nil {
			t.Errorf("a session's copy carries withheld: %s", payload)
		}
	}
	if !slices.Equal(got, withheld) {
		t.Errorf("withheld = %v, want %v: %s", got, withheld, payload)
	}
	return fields
}

func TestBusCopiesNameOnlyIssuesTheirReaderSees(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	busIssueWorld(t, database, true)
	const narrow, seeing = "ses_bus_narrow", "ses_bus_seeing"
	recordTokenList(t, database, narrow, "PUBA")
	recordTokenList(t, database, seeing, "PUBA", "PRIV")
	for _, reader := range []string{narrow, seeing} {
		withholdExec(t, database, `update issues set route = 'session:`+reader+`' where key = 'PUBA-2'`)
		event := appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new("PUBA-2"), Type: "issue.updated", Actor: withholdAlice, Payload: busIssuePayload(),
		})
		publisher := &recordingPublisher{}
		scanOnce(t, Deps{Store: database, Publisher: publisher})
		topic := carried(t, publisher, event, onTheTopic)
		own := carried(t, publisher, event, onTheSubjectOf(reader))
		if len(topic) != 2 || len(own) != 1 {
			t.Fatalf("topic copies %d, session copies %d, want both issue subjects and one session copy", len(topic), len(own))
		}
		for _, payload := range topic {
			fields := requireBusIssueMask(t, payload, "PRIV-", []string{"ancestors", "blocked_by", "parent", "priority_from", "resolved_priority"})
			if string(fields["blocked_by"]) != `["PUBA-3"]` {
				t.Errorf("the topic's blockers = %s, want PUBA-3 alone", fields["blocked_by"])
			}
		}
		if reader == narrow {
			requireBusIssueMask(t, own[0], "PRIV-", nil)
		} else {
			fields := requireBusIssueMask(t, own[0], "", nil)
			if string(fields["parent"]) != `"PRIV-1"` || string(fields["resolved_priority"]) != "1" ||
				string(fields["priority_from"]) != `"PRIV-1"` || string(fields["ancestors"]) != `["PRIV-1"]` ||
				string(fields["blocked_by"]) != `["PRIV-2","PUBA-3"]` {
				t.Errorf("the seeing session lost an issue field: %s", own[0])
			}
		}
		var stored []byte
		if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, event.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(stored, []byte("PRIV-1")) || bytes.Contains(stored, []byte("withheld")) {
			t.Errorf("masking changed the stored payload: %s", stored)
		}
	}
}

func TestAPrivateIssueTopicKeepsPublicReferencesAndWithholdsOtherPrivateReferences(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	busIssueWorld(t, rig.database, true)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("PRIV-3"), Type: "issue.updated", Actor: withholdAlice,
		Payload: map[string]any{"key": "PRIV-3", "blocked_by": []string{"PRIX-1", "PUBA-1"}},
	})
	scanOnce(t, rig.deps())
	for _, subject := range []string{
		"notifications.dispatch.issue.PRIV-3.issue.updated",
		"notifications.dispatch.issue.PRIV.PRIV-3.issue.updated",
	} {
		stored := storedOn(t, rig.client, "private.PRIV."+subject)
		if len(stored) != 1 {
			t.Fatalf("the private topic holds %d copies on %s, want one", len(stored), subject)
		}
		item := envelopeOf(t, stored[0])
		copied, ok := readEnvelopeEvent(item)
		if !ok || copied.ID != event.ID {
			t.Fatalf("the private topic holds no copy of event %d: %+v", event.ID, item)
		}
		fields := requireBusIssueMask(t, copied.Payload, "PRIX-", []string{"blocked_by"})
		if string(fields["blocked_by"]) != `["PUBA-1"]` {
			t.Errorf("the private topic's blockers = %s, want PUBA-1 alone", fields["blocked_by"])
		}
		if plain := storedOn(t, rig.client, subject); len(plain) != 0 {
			t.Errorf("the plain topic holds %d copies of a private event on %s", len(plain), subject)
		}
	}
}

func TestBusCopiesMaskChangedReferencesAndTheVisibleAncestorChain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	busIssueWorld(t, database, true)
	const reader = "ses_bus_references"
	recordTokenList(t, database, reader, "PUBA")
	withholdExec(t, database, `update issues set route = 'session:`+reader+`' where key = 'PUBA-2'`)
	payload := busIssuePayload()
	payload["parent"] = "PUBA-1"
	payload["ancestors"] = []string{"PUBA-1", "PRIV-1", "PUBB-1"}
	payload["references_changed"] = []model.ChangedReference{{Kind: "issue", ID: "PRIV-2"}, {Kind: "issue", ID: "PUBA-3"}}
	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("PUBA-2"), Type: "issue.updated", Actor: withholdAlice, Payload: payload,
	})
	publisher := &recordingPublisher{}
	scanOnce(t, Deps{Store: database, Publisher: publisher})
	for _, keep := range []func(string) bool{onTheTopic, onTheSubjectOf(reader)} {
		copies := carried(t, publisher, event, keep)
		if len(copies) == 0 {
			t.Fatal("the row produced no copy")
		}
		for _, copy := range copies {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(copy, &fields); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(copy, []byte("PRIV-")) || string(fields["ancestors"]) != `["PUBA-1"]` ||
				string(fields["priority_from"]) != "null" || string(fields["resolved_priority"]) != "null" ||
				string(fields["references_changed"]) != `[{"id":"PUBA-3","kind":"issue"}]` {
				t.Errorf("the copy did not keep only the visible chain and references: %s", copy)
			}
		}
	}
}

func TestAllPublicBusCopiesKeepTheirBytesAndStatementCount(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	busIssueWorld(t, database, false)
	withholdExec(t, database, `update issues set route = 'session:ses_bus_public' where key = 'PUBA-2'`)
	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("PUBA-2"), Type: "issue.updated", Actor: withholdAlice, Payload: busIssuePayload(),
	})
	counter := &storetest.StatementCounter{}
	traced := storetest.TracedStore(t, database, counter)
	publisher := &recordingPublisher{}
	outbox := holding(t, Deps{Store: traced, Publisher: publisher})
	before := counter.Count()
	outbox.scan(context.Background(), unfenced{})
	t.Logf("the all-public scan sent %d statements", counter.Count()-before)
	if got := counter.Count() - before; got != 5 {
		t.Errorf("the all-public scan sent %d statements, want the recorded five", got)
	}
	var stored []byte
	if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, event.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(stored, &value); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	event.Payload, event.Project = value, "PUBA"
	wantEnvelope, err := envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range publisher.all() {
		if item.SourceEventID == fmt.Sprint(event.ID) && item.Payload != wantEnvelope.Payload {
			t.Errorf("the all-public event envelope changed its bytes:\ngot  %s\nwant %s", item.Payload, wantEnvelope.Payload)
		}
	}
	copies := carried(t, publisher, event, func(string) bool { return true })
	if len(copies) != 3 {
		t.Fatalf("the all-public event produced %d copies, want both topic copies and the session copy", len(copies))
	}
	for _, copy := range copies {
		if !bytes.Equal(copy, want) {
			t.Errorf("the all-public copy changed its bytes:\ngot  %s\nwant %s", copy, want)
		}
	}
}

func TestAKeptRoleCopyHidesIssuesFromEveryPossibleHolderAndKeepsWithheldAtHandover(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	busIssueWorld(t, rig.database, false)
	const role, holder = "bus-next-holder", "ses_bus_limited_holder"
	withholdExec(t, rig.database,
		`insert into people (email, member_kind) values ('limited@bus.example', 'restricted')`,
		`insert into project_access (project_key, principal_kind, principal, added_by)
			values ('PUBA', 'person', 'limited@bus.example', '{"kind":"user","id":"alice"}')`,
		`insert into session_owners (session_id, login) values ('`+holder+`', 'limited@bus.example')`,
		`update issues set route = 'role:`+role+`' where key = 'PUBA-2'`,
	)
	commentID := seedComment(t, rig.database, "PUBA-2", withholdAlice, "@role:"+role+" look", nil)
	seedDelivery(t, rig.database, commentID, "role:"+role, "", "failed")
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("PUBA-2"), Type: "comment.created", Actor: withholdAlice,
		Payload: map[string]any{"id": commentID, "body": "@role:" + role + " look",
			"mentions":           []model.Mention{{Target: "role:" + role, Delivery: "btw"}},
			"references_changed": []model.ChangedReference{{Kind: "issue", ID: "PUBB-1"}}},
	})
	recv := rig.receiver(t, holder)
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, holder, session.SessionEntry{SelfSubscribed: true})
	})
	scanOnce(t, rig.publisherOn(publisher))
	if err := testwait.Receive(t, "the next holder's role claim", claimed); err != nil {
		t.Fatal(err)
	}
	copies := keptCopies(t, rig.client, role)
	if len(copies) != 1 {
		t.Fatalf("the role lane holds %d copies, want one", len(copies))
	}
	for _, copy := range []contracts.Envelope{copies[0], handedNow(t, recv, "the kept copy's handover")} {
		copied, ok := readEnvelopeEvent(copy)
		if !ok || copied.ID != event.ID {
			t.Fatalf("no copy of event %d: %+v", event.ID, copy)
		}
		requireBusIssueMask(t, copied.Payload, "PUBB-", []string{"references_changed"})
	}
	subject := "notifications.dispatch.issue.PUBA-2.comment.created"
	topic := storedOn(t, rig.client, subject)
	if len(topic) != 1 {
		t.Fatalf("the topic holds %d copies, want one", len(topic))
	}
	for _, stored := range topic {
		copied, _ := readEnvelopeEvent(envelopeOf(t, stored))
		fields := requireBusIssueMask(t, copied.Payload, "", nil)
		if !bytes.Contains(fields["references_changed"], []byte("PUBB-1")) {
			t.Errorf("the topic lost the public reference: %s", copied.Payload)
		}
	}
}

func TestSessionCopiesThroughRoleForwardsAndHeldFallbacksMaskIssueReferences(t *testing.T) {
	t.Parallel()
	t.Run("a_direct_role_forward_uses_its_known_holder", func(t *testing.T) {
		t.Parallel()
		for _, seesPrivate := range []bool{false, true} {
			t.Run(fmt.Sprint(seesPrivate), func(t *testing.T) {
				t.Parallel()
				rig := newRoleRig(t)
				busIssueWorld(t, rig.database, true)
				const role, holder = "bus-direct-holder", "ses_bus_direct_holder"
				projects := []string{"PUBA"}
				if seesPrivate {
					projects = append(projects, "PRIV")
				}
				recordTokenList(t, rig.database, holder, projects...)
				rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
				withholdExec(t, rig.database, `update issues set route = 'role:`+role+`' where key = 'PUBA-2'`)
				event := appendEvent(t, rig.database, rig.broker, model.Event{
					IssueKey: new("PUBA-2"), Type: "issue.updated", Actor: withholdAlice, Payload: busIssuePayload(),
				})
				scanOnce(t, rig.deps())
				copies := storedOn(t, rig.client, contracts.LegacyAgentSubject(holder))
				if len(copies) != 1 {
					t.Fatalf("the role forward stored %d copies, want one", len(copies))
				}
				copied, ok := readEnvelopeEvent(envelopeOf(t, copies[0]))
				if !ok || copied.ID != event.ID {
					t.Fatalf("the holder got no copy of event %d", event.ID)
				}
				hidden := "PRIV-"
				if seesPrivate {
					hidden = ""
				}
				fields := requireBusIssueMask(t, copied.Payload, hidden, nil)
				if seesPrivate && string(fields["parent"]) != `"PRIV-1"` {
					t.Errorf("the seeing holder lost the parent: %s", copied.Payload)
				}
			})
		}
	})
	t.Run("a_held_fallback_uses_its_session", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		busIssueWorld(t, database, true)
		const reader = "ses_bus_fallback"
		recordTokenList(t, database, reader, "PUBA")
		commentID := seedComment(t, database, "PUBA-2", withholdAlice, "A held comment.", nil)
		seedDelivery(t, database, commentID, "session:"+reader, reader, "failed")
		event := appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new("PUBA-2"), Type: "comment.created", Actor: withholdAlice,
			Payload: map[string]any{"id": commentID, "body": "A held comment.",
				"mentions":           []model.Mention{{Target: "session:" + reader, Delivery: "steer", SessionID: new(reader)}},
				"references_changed": []model.ChangedReference{{Kind: "issue", ID: "PRIV-2"}, {Kind: "issue", ID: "PUBA-3"}}},
		})
		destination := contracts.LegacyAgentSubject(reader)
		if _, err := database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`, event.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into comment_fallback_copies
			(comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)`,
			commentID, destination, event.ID, reader); err != nil {
			t.Fatal(err)
		}
		publisher := &recordingPublisher{}
		holding(t, Deps{Store: database, Publisher: publisher}).publishFallbackCopies(t.Context(), unfenced{})
		copies := carried(t, publisher, event, onTheSubjectOf(reader))
		if len(copies) != 1 {
			t.Fatalf("the held fallback sent %d copies, want one", len(copies))
		}
		fields := requireBusIssueMask(t, copies[0], "PRIV-", nil)
		if string(fields["references_changed"]) != `[{"id":"PUBA-3","kind":"issue"}]` {
			t.Errorf("the fallback lost a public reference: %s", copies[0])
		}
	})
	t.Run("a_payload_error_retries_only_its_own_fallback_rows", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		busIssueWorld(t, database, true)
		const reader = "ses_bus_retry"
		recordTokenList(t, database, reader, "PUBA")
		destination := contracts.LegacyAgentSubject(reader)
		seed := func(references any) (model.Event, string) {
			t.Helper()
			comment := seedComment(t, database, "PUBA-2", withholdAlice, "A held comment.", nil)
			seedDelivery(t, database, comment, "session:"+reader, reader, "failed")
			event := appendEvent(t, database, events.NewBroker(), model.Event{
				IssueKey: new("PUBA-2"), Type: "comment.created", Actor: withholdAlice,
				Payload: map[string]any{"id": comment, "body": "A held comment.", "references_changed": references},
			})
			if _, err := database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`, event.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into comment_fallback_copies
				(comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)`,
				comment, destination, event.ID, reader); err != nil {
				t.Fatal(err)
			}
			return event, comment
		}
		broken, comment := seed(map[string]any{"kind": "issue", "id": "PRIV-1"})
		valid, _ := seed([]model.ChangedReference{{Kind: "issue", ID: "PUBA-3"}})
		publisher := &recordingPublisher{}
		outbox := holding(t, Deps{Store: database, Publisher: publisher})
		outbox.publishFallbackCopies(t.Context(), unfenced{})
		if got := len(carried(t, publisher, valid, onTheSubjectOf(reader))); got != 1 {
			t.Errorf("the valid fallback sent %d copies, want one", got)
		}
		if got := len(carried(t, publisher, broken, onTheSubjectOf(reader))); got != 0 {
			t.Errorf("the unread fallback sent %d copies, want none", got)
		}
		var attempts int
		var settled, published, backedOff bool
		if err := database.Pool.QueryRow(t.Context(), `select attempt_count, settled_at is not null,
			published, next_attempt_at > now() from comment_fallback_copies
			where comment_id = $1 and destination = $2`, comment, destination).
			Scan(&attempts, &settled, &published, &backedOff); err != nil {
			t.Fatal(err)
		}
		if attempts != 1 || settled || published || !backedOff {
			t.Errorf("the unread fallback has attempts %d, settled %t, published %t, backed off %t, want 1, false, false, true",
				attempts, settled, published, backedOff)
		}
		withholdExec(t, database,
			fmt.Sprintf(`update events set payload = payload || '{"references_changed":[]}' where id = %d`, broken.ID),
			`update comment_fallback_copies set next_attempt_at = null where comment_id = '`+comment+`'`,
		)
		outbox.publishFallbackCopies(t.Context(), unfenced{})
		if got := len(carried(t, publisher, broken, onTheSubjectOf(reader))); got != 1 {
			t.Errorf("the repaired fallback sent %d copies, want one", got)
		}
		if got := len(carried(t, publisher, valid, onTheSubjectOf(reader))); got != 1 {
			t.Errorf("the settled fallback sent %d copies, want one", got)
		}
	})
}

func TestBusAdvancesFollowThePriorityNodeReadRule(t *testing.T) {
	t.Parallel()
	const advances = `[{"id":"record-goal","inherited":false}]`
	for _, limited := range []bool{false, true} {
		t.Run(fmt.Sprintf("known_session_limited_%t", limited), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			busIssueWorld(t, database, false)
			kind := "full"
			if limited {
				kind = "restricted"
			}
			withholdExec(t, database,
				`insert into people (email, member_kind) values ('reader@priority.example', '`+kind+`')`,
				`insert into project_access (project_key, principal_kind, principal, added_by)
					values ('PUBA', 'person', 'reader@priority.example', '{"kind":"user","id":"alice"}')`,
				`insert into session_owners (session_id, login) values ('ses_priority_reader', 'reader@priority.example')`,
				`update issues set route = 'session:ses_priority_reader' where key = 'PUBA-2'`,
			)
			event := appendEvent(t, database, events.NewBroker(), model.Event{
				IssueKey: new("PUBA-2"), Type: "issue.updated", Actor: withholdAlice,
				Payload: map[string]any{"key": "PUBA-2", "advances": json.RawMessage(advances)},
			})
			publisher := &recordingPublisher{}
			scanOnce(t, Deps{Store: database, Publisher: publisher})
			own := carried(t, publisher, event, onTheSubjectOf("ses_priority_reader"))
			if len(own) != 1 {
				t.Fatalf("the session got %d copies, want one", len(own))
			}
			fields := requireBusIssueMask(t, own[0], "", nil)
			want := advances
			if limited {
				want = "[]"
			}
			if string(fields["advances"]) != want {
				t.Errorf("the session's advances = %s, want %s", fields["advances"], want)
			}
			for _, subject := range []string{
				"notifications.dispatch.issue.PUBA-2.issue.updated",
				"notifications.dispatch.issue.PUBA.PUBA-2.issue.updated",
			} {
				topic := carried(t, publisher, event, func(topic string) bool { return topic == subject })
				if len(topic) != 1 {
					t.Fatalf("the topic got %d copies on %s, want one", len(topic), subject)
				}
				fields = requireBusIssueMask(t, topic[0], "", nil)
				if string(fields["advances"]) != advances {
					t.Errorf("the open topic reader on %s lost advances: %s", subject, topic[0])
				}
			}
		})
	}
	t.Run("a_kept_copy_keeps_withheld_at_handover_to_an_open_holder", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		busIssueWorld(t, rig.database, false)
		const role, holder = "priority-next-holder", "ses_priority_open_holder"
		const limitedSession = "ses_priority_lena"
		withholdExec(t, rig.database,
			`insert into people (email, member_kind) values
				('limited@priority.example', 'restricted'), ('open@priority.example', 'full')`,
			`insert into project_access (project_key, principal_kind, principal, added_by)
				values ('PUBA', 'person', 'limited@priority.example', '{"kind":"user","id":"alice"}')`,
			`insert into session_owners (session_id, login) values
				('`+holder+`', 'open@priority.example'), ('`+limitedSession+`', 'limited@priority.example')`,
			`update issues set route = 'session:`+limitedSession+`' where key = 'PUBA-2'`,
		)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("PUBA-2"), Type: "issue.updated", Actor: withholdAlice,
			Payload: map[string]any{"key": "PUBA-2", "advances": json.RawMessage(advances)},
		})
		scanOnce(t, rig.publisherOn(loseSessionAck{Publisher: rig.client, subject: contracts.LegacyAgentSubject(limitedSession)}))
		if published, backedOff := eventOutcome(t, rig.database, event.ID); published || !backedOff {
			t.Fatalf("the lost session acknowledgement left the event published %t, backed off %t, want false and true", published, backedOff)
		}
		// The stream stored Lena's copy, but its acknowledgement was lost.
		// A retry reads the current route, so the same unpublished row can reach the role.
		withholdExec(t, rig.database, `update issues set route = 'role:`+role+`' where key = 'PUBA-2'`)
		dueNow(t, rig.database, event.ID)
		recv := rig.receiver(t, holder)
		claimed := make(chan error, 1)
		publisher := claimedUnderTheKeep(rig.client, func() {
			claimed <- rig.claimUnder(role, holder, session.SessionEntry{SelfSubscribed: true})
		})
		scanOnce(t, rig.publisherOn(publisher))
		if err := testwait.Receive(t, "the open holder's claim", claimed); err != nil {
			t.Fatal(err)
		}
		kept := keptCopies(t, rig.client, role)
		if len(kept) != 1 {
			t.Fatalf("the role lane holds %d copies, want one", len(kept))
		}
		for _, copy := range []contracts.Envelope{kept[0], handedNow(t, recv, "the kept advances copy")} {
			copied, ok := readEnvelopeEvent(copy)
			if !ok || copied.ID != event.ID {
				t.Fatalf("no copy of event %d: %+v", event.ID, copy)
			}
			fields := requireBusIssueMask(t, copied.Payload, "", []string{"advances"})
			if string(fields["advances"]) != "[]" {
				t.Errorf("the shared copy retains priority nodes a limited reader cannot see: %s", copied.Payload)
			}
		}
		// These are copies of this same event, not controls from a different project or route.
		for _, route := range []struct{ subject, want string }{
			{contracts.LegacyAgentSubject(limitedSession), "[]"},
			{"notifications.dispatch.issue.PUBA-2.issue.updated", advances},
		} {
			copies := storedOn(t, rig.client, route.subject)
			if len(copies) != 1 {
				t.Fatalf("%s holds %d copies, want one", route.subject, len(copies))
			}
			copied, ok := readEnvelopeEvent(envelopeOf(t, copies[0]))
			if !ok || copied.ID != event.ID {
				t.Fatalf("%s holds no copy of event %d", route.subject, event.ID)
			}
			fields := requireBusIssueMask(t, copied.Payload, "", nil)
			if string(fields["advances"]) != route.want {
				t.Errorf("%s carries advances %s, want %s", route.subject, fields["advances"], route.want)
			}
		}
	})
}

// loseSessionAck loses a session publish's answer only after the stream stored that copy.
type loseSessionAck struct {
	Publisher
	subject string
}

func (p loseSessionAck) WindowUntil(deadline func() time.Time) bus.Sender {
	return lostSessionAckWindow{Sender: p.Publisher.WindowUntil(deadline), subject: p.subject}
}

type lostSessionAckWindow struct {
	bus.Sender
	subject string
}

func (w lostSessionAckWindow) PublishAsync(item contracts.Envelope) <-chan error {
	answer := w.Sender.PublishAsync(item)
	if item.Topic != w.subject {
		return answer
	}
	relayed := make(chan error, 1)
	go func() {
		err := <-answer
		if err == nil {
			err = fmt.Errorf("the session copy's acknowledgement was lost: %w", bus.ErrNotAcknowledged)
		}
		relayed <- err
	}()
	return relayed
}
