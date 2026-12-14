package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The private form of a closing or private project's events: every
// subject the outbox sends such an event on, a session copy, a role forward, a kept copy and a
// fallback copy among them, is the subject's private form private.<P>.<S>, under the id of that
// subject, while the envelope keeps S and published_destinations records S. The rows run the
// outbox on a real stream (roleRig: a real nats-server and a migrated database) and read what the
// stream holds.

// privateFormAlice is the person every row's events are written by.
var privateFormAlice = model.Actor{Kind: "user", ID: "alice"}

// newPrivateFormRig is a roleRig whose database holds the private project PRIV and the public
// project PUB.
func newPrivateFormRig(t *testing.T) *roleRig {
	t.Helper()
	rig := newRoleRig(t)
	seedProjectOf(t, rig.database, "PRIV", "private", false)
	seedProjectOf(t, rig.database, "PUB", "public", false)
	return rig
}

// seePRIV records PRIV as the list of a broker-issued token that proved each of sessions
// (recordTokenList), as each session a deployment sends PRIV's events to has one: a session sees a
// private project only where its token list names it (access.SessionSeesProjectClause), no
// listener lists these sessions' projects, and the outbox sends none of PRIV's events to a session
// that does not see PRIV.
func seePRIV(t *testing.T, database *store.Store, sessions ...string) {
	t.Helper()
	for _, session := range sessions {
		recordTokenList(t, database, session, "PRIV")
	}
}

// seedProjectOf inserts project key with visibility, in its closing state when closing is set.
func seedProjectOf(t *testing.T, database *store.Store, key, visibility string, closing bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee, visibility, closing_since)
		values ($1, $1, 'alice', $2, case when $3 then now() end)
	`, key, visibility, closing); err != nil {
		t.Fatalf("create project %s: %v", key, err)
	}
}

// seedProjectIssue inserts issue key of project, routed to route when it is not "".
func seedProjectIssue(t *testing.T, database *store.Store, project, key, route string) {
	t.Helper()
	var routed *string
	if route != "" {
		routed = &route
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, $2, (select count(*) + 1 from issues where project_key = $2), 'An issue', $3,
		        '{"kind":"user","id":"alice"}', 'U')
	`, key, project, routed); err != nil {
		t.Fatalf("create issue %s: %v", key, err)
	}
}

// appendProjectMessage appends a person's message on issue key.
func appendProjectMessage(t *testing.T, rig *roleRig, key string) model.Event {
	t.Helper()
	return appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: privateFormAlice,
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: "for the project"},
	})
}

// dispatchKey is event's own dedupe key, which every copy of it carries but a mention's.
func dispatchKey(event model.Event) string {
	return fmt.Sprintf("dispatch-%d", event.ID)
}

// storedOn is every message the stream holds on a subject filter matches, in stream order.
func storedOn(t *testing.T, client *bus.Client, filter string) []bus.StoredMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stored []bus.StoredMessage
	for seq := uint64(1); ; {
		next, err := client.NextStoredMessage(ctx, filter, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return stored
		}
		if err != nil {
			t.Fatalf("read the stream on %s after %d: %v", filter, seq, err)
		}
		stored = append(stored, next)
		seq = next.Sequence + 1
	}
}

// onlyIn fails t unless the stream holds the one copy of subject in the form want names (subject
// itself or its private form), stored under msgID, and none in the other form, and returns that
// copy's envelope.
func onlyIn(t *testing.T, client *bus.Client, subject, want, msgID string) contracts.Envelope {
	t.Helper()
	stored := storedOn(t, client, want)
	if len(stored) != 1 || stored[0].MsgID != msgID {
		t.Fatalf("the stream holds %d messages on %s (first id %q), want one under %q", len(stored), want, msgIDOf(stored), msgID)
	}
	other := subject
	if want == subject {
		other = contracts.PrivateSubject("*", subject)
	}
	if leaked := storedOn(t, client, other); len(leaked) != 0 {
		t.Fatalf("the stream holds %d messages on %s, the other form of %s, want none", len(leaked), other, subject)
	}
	return envelopeOf(t, stored[0])
}

// inPrivate is subject's private form of project PRIV.
func inPrivate(subject string) string {
	return contracts.PrivateSubject("PRIV", subject)
}

// allPublished fails t unless every one of events is published.
func allPublished(t *testing.T, database *store.Store, events ...model.Event) {
	t.Helper()
	for _, event := range events {
		if publishedAt(t, database, event.ID) == nil {
			attempts, failure, _ := eventState(t, database, event.ID)
			t.Fatalf("event %d is not published: attempt_count %d, publish_error %s", event.ID, attempts, publishFailure(failure))
		}
	}
}

func TestTheOutboxPublishesAPrivateProjectsEventsInThePrivateForm(t *testing.T) {
	t.Parallel()

	t.Run("issue_event", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "")
		seedProjectIssue(t, rig.database, "PUB", "PUB-1", "")
		private, public := appendProjectMessage(t, rig, "PRIV-1"), appendProjectMessage(t, rig, "PUB-1")

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, private, public)
		for _, privateTopic := range []string{
			"notifications.dispatch.issue.PRIV-1.message.created",
			"notifications.dispatch.issue.PRIV.PRIV-1.message.created",
		} {
			item := onlyIn(t, rig.client, privateTopic, inPrivate(privateTopic), bus.ForwardMsgID(dispatchKey(private), inPrivate(privateTopic)))
			if item.Topic != privateTopic {
				t.Fatalf("the private copy's envelope names topic %q, want %q: the subject alone takes the form", item.Topic, privateTopic)
			}
		}
		for _, publicTopic := range []string{
			"notifications.dispatch.issue.PUB-1.message.created",
			"notifications.dispatch.issue.PUB.PUB-1.message.created",
		} {
			onlyIn(t, rig.client, publicTopic, publicTopic, bus.ForwardMsgID(dispatchKey(public), publicTopic))
		}
	})

	t.Run("document_event", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		document := func(project string) model.Event {
			var artifactID string
			if err := rig.database.Pool.QueryRow(context.Background(), `
				insert into artifacts (project_key, slug, name, kind, created_by)
				values ($1, 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
				returning id::text
			`, project).Scan(&artifactID); err != nil {
				t.Fatalf("create %s's document: %v", project, err)
			}
			return appendEvent(t, rig.database, rig.broker, model.Event{
				ArtifactID: new(artifactID), Type: "artifact.human_edited", Actor: privateFormAlice,
				Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: artifactID, Name: "notes.md", FromVersion: 1, ToVersion: 2, Editors: []string{"alice"}},
			})
		}
		private, public := document("PRIV"), document("PUB")

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, private, public)
		privateTopic := "notifications.dispatch.document.PRIV.notes-md.artifact.human_edited"
		onlyIn(t, rig.client, privateTopic, inPrivate(privateTopic), bus.ForwardMsgID(dispatchKey(private), inPrivate(privateTopic)))
		publicTopic := "notifications.dispatch.document.PUB.notes-md.artifact.human_edited"
		onlyIn(t, rig.client, publicTopic, publicTopic, bus.ForwardMsgID(dispatchKey(public), publicTopic))
	})

	t.Run("project_event", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		projectEvent := func(project string) model.Event {
			return appendEvent(t, rig.database, rig.broker, model.Event{
				ProjectKey: new(project), Type: "project.access_changed", Actor: privateFormAlice,
				Payload: model.ProjectAccessEventPayload{Project: project, Change: model.AccessVisibilityChanged},
			})
		}
		private, public := projectEvent("PRIV"), projectEvent("PUB")

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, private, public)
		privateTopic := "notifications.dispatch.project.PRIV.project.access_changed"
		onlyIn(t, rig.client, privateTopic, inPrivate(privateTopic), bus.ForwardMsgID(dispatchKey(private), inPrivate(privateTopic)))
		publicTopic := "notifications.dispatch.project.PUB.project.access_changed"
		onlyIn(t, rig.client, publicTopic, publicTopic, bus.ForwardMsgID(dispatchKey(public), publicTopic))
	})

	t.Run("session_copies", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		const claimant, follower, author = "ses_claimant", "ses_follower", "ses_author"
		seePRIV(t, rig.database, claimant, follower, author)
		// An answered ask on a claimed issue reaches the claimant and the ask's follower, its
		// asker (addClaimantRoute, addFollowerRoutes).
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "")
		claimIssue(t, rig.database, "PRIV-1", model.Actor{Kind: "session", ID: claimant})
		askID := seedAsk(t, rig.database, "PRIV-1", model.Actor{Kind: "session", ID: follower}, "Ship it?")
		answered := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("PRIV-1"), Type: "ask.answered", Actor: privateFormAlice,
			Payload: model.Ask{ID: askID, IssueKey: new("PRIV-1"), Question: "Ship it?", State: "answered"},
		})
		// A person's reply in a thread a session began reaches that session, the thread's author
		// (addAuthorRoutes).
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-2", "")
		root := seedThreadComment(t, rig.database, "PRIV-2", "", model.Actor{Kind: "session", ID: author}, nil)
		reply := seedThreadComment(t, rig.database, "PRIV-2", "", privateFormAlice, &root)
		replied := appendIssueCommentEvent(t, rig.database, rig.broker, "PRIV-2", "comment.created", privateFormAlice,
			model.Comment{ID: reply, ReplyTo: &root})

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, answered, replied)
		for _, copied := range []struct {
			session string
			event   model.Event
		}{{claimant, answered}, {follower, answered}, {author, replied}} {
			subject := contracts.LegacyAgentSubject(copied.session)
			item := onlyIn(t, rig.client, subject, inPrivate(subject), bus.ForwardMsgID(dispatchKey(copied.event), inPrivate(subject)))
			if item.Topic != subject || item.EventID != dispatchKey(copied.event) {
				t.Fatalf("%s's copy is event %q on topic %q, want event %s on %q", copied.session, item.EventID, item.Topic, dispatchKey(copied.event), subject)
			}
		}
		if leaked := storedCopies(t, rig.client, contracts.AgentTopicPrefix+">"); leaked != 0 {
			t.Fatalf("the stream holds %d messages on the public agent subjects, want none", leaked)
		}
	})

	t.Run("role_forward", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		const role, holder = "legion-priv-reviewer", "ses_priv_holder"
		seePRIV(t, rig.database, holder)
		rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
		rig.silent(t, contracts.RoleTopicPrefix+role)
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "role:"+role)
		event := appendProjectMessage(t, rig, "PRIV-1")

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, event)
		subject := contracts.LegacyAgentSubject(holder)
		key := contracts.RoleForwardDedupePrefix + dispatchKey(event)
		forward := onlyIn(t, rig.client, subject, inPrivate(subject), bus.ForwardMsgID(key, inPrivate(subject)))
		if forward.Topic != contracts.RoleTopicPrefix+role || forward.DedupeKey != key {
			t.Fatalf("the holder's forward is topic %q under key %q, want the role's topic under %q", forward.Topic, forward.DedupeKey, key)
		}
	})

	t.Run("kept_handover", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		const role, holder = "legion-priv-handed", "ses_priv_claimed_under_the_keep"
		seePRIV(t, rig.database, holder)
		rig.silent(t, contracts.RoleTopicPrefix+role)
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "role:"+role)
		event := appendProjectMessage(t, rig, "PRIV-1")
		// The role is claimed after the batch resolved it unheld and before the keep's handover
		// reads the claim again (claimedUnderTheKeep): the handover is what reaches the holder.
		claimed := make(chan error, 1)
		publisher := claimedUnderTheKeep(rig.client, func() {
			claimed <- rig.claimUnder(role, holder, session.SessionEntry{SelfSubscribed: true})
		})

		holding(t, rig.publisherOn(publisher)).scan(context.Background(), unfenced{})

		if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
			t.Fatalf("the claim made under the keep: %v", err)
		}
		allPublished(t, rig.database, event)
		kept := bus.KeptRoleSubject(role)
		onlyIn(t, rig.client, kept, inPrivate(kept), bus.KeptMsgID(dispatchKey(event), inPrivate(kept)))
		subject := contracts.LegacyAgentSubject(holder)
		key := contracts.RoleForwardDedupePrefix + dispatchKey(event)
		handed := onlyIn(t, rig.client, subject, inPrivate(subject), bus.ForwardMsgID(key, inPrivate(subject)))
		if handed.EventID != dispatchKey(event) || handed.KeptAt == nil {
			t.Fatalf("the holder was handed event %q with kept_at %v, want the kept copy of %s with the keep's time", handed.EventID, handed.KeptAt, dispatchKey(event))
		}
	})

	t.Run("kept_copy", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		const role = "legion-priv-unheld"
		rig.silent(t, contracts.RoleTopicPrefix+role)
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "role:"+role)
		event := appendProjectMessage(t, rig, "PRIV-1")

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, event)
		kept := bus.KeptRoleSubject(role)
		// The subject and the id the listener keeps the same message under: its kept subject
		// in PRIV's form, and bus.KeptMsgID over that subject.
		item := onlyIn(t, rig.client, kept, inPrivate(kept), bus.KeptMsgID(dispatchKey(event), inPrivate(kept)))
		if item.Topic != contracts.RoleTopicPrefix+role || item.DedupeKey != dispatchKey(event) {
			t.Fatalf("the kept copy is topic %q under key %q, want the message as its sender sent it, on %s under %s",
				item.Topic, item.DedupeKey, contracts.RoleTopicPrefix+role, dispatchKey(event))
		}
		if leaked := storedCopies(t, rig.client, contracts.AgentTopicPrefix+">"); leaked != 0 {
			t.Fatalf("the stream holds %d messages on the public agent subjects, want none", leaked)
		}
	})

	t.Run("mention_fallback_copy", func(t *testing.T) {
		t.Parallel()
		ctx := store.WithTransactionTracking(context.Background())
		rig := newPrivateFormRig(t)
		deps := rig.deps()
		seePRIV(t, rig.database, "s1")
		// s1's copy is held as a fallback row while its mention is resent, and published by the
		// fallback pass once the resend fails (seedHeldFallbackCopy, on PRIV's issue).
		route := "session:s1"
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", route)
		commentID := seedComment(t, rig.database, "PRIV-1", privateFormAlice, "@s1 are you there?", nil)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("PRIV-1"), Type: "comment.created", Actor: privateFormAlice,
			Payload: model.CommentEventPayload{
				Comment: model.Comment{
					ID: commentID, IssueKey: new("PRIV-1"), Body: "@s1 are you there?", Mentions: mentionOf("s1"),
				},
				SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new("s1"),
			},
		})
		seedMentionDelivery(t, rig.database, commentID, "s1", "resumed")
		outbox := holding(t, deps)
		outbox.scan(ctx, unfenced{})
		if _, err := rig.database.Pool.Exec(ctx, `update comment_deliveries set state = 'failed' where comment_id = $1`, commentID); err != nil {
			t.Fatalf("fail the resend: %v", err)
		}
		subject := contracts.LegacyAgentSubject("s1")
		if held := storedOn(t, rig.client, inPrivate(subject)); len(held) != 0 {
			t.Fatalf("the stream holds %d copies on %s before the fallback pass, want the row's copy held", len(held), inPrivate(subject))
		}

		outbox.publishFallbackCopies(ctx, unfenced{})

		if row := readHeldCopy(t, rig.database, commentID, subject); !row.settled || !row.published {
			t.Fatalf("the fallback row is settled %v and published %v, want its copy published", row.settled, row.published)
		}
		stored := storedOn(t, rig.client, inPrivate(subject))
		if len(stored) != 1 {
			t.Fatalf("the stream holds %d copies on %s, want the fallback copy", len(stored), inPrivate(subject))
		}
		item := envelopeOf(t, stored[0])
		if item.Topic != subject || item.EventID != dispatchKey(event) || stored[0].MsgID != bus.ForwardMsgID(item.DedupeKey, inPrivate(subject)) {
			t.Fatalf("the fallback copy is event %q on topic %q under id %q, want event %s on %q under %q",
				item.EventID, item.Topic, stored[0].MsgID, dispatchKey(event), subject, bus.ForwardMsgID(item.DedupeKey, inPrivate(subject)))
		}
		if leaked := storedOn(t, rig.client, subject); len(leaked) != 0 {
			t.Fatalf("the stream holds %d copies on %s, want none in the public form", len(leaked), subject)
		}
	})

	t.Run("published_destinations", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateFormRig(t)
		const role, holder, claimant = "legion-priv-recorded", "ses_priv_recorded_holder", "ses_priv_recorded_claimant"
		seePRIV(t, rig.database, holder, claimant)
		rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
		rig.silent(t, contracts.RoleTopicPrefix+role)
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "role:"+role)
		claimIssue(t, rig.database, "PRIV-1", model.Actor{Kind: "session", ID: claimant})
		event := appendProjectMessage(t, rig, "PRIV-1")

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, event)
		destinations, _ := publishedDestinations(t, rig.database, event.ID)
		want := []string{
			"notifications.dispatch.issue.PRIV-1.message.created",
			"notifications.dispatch.issue.PRIV.PRIV-1.message.created",
			contracts.RoleTopicPrefix + role,
			contracts.LegacyAgentSubject(claimant),
		}
		slices.Sort(destinations)
		slices.Sort(want)
		if !slices.Equal(destinations, want) {
			t.Fatalf("published_destinations = %v, want each public S: %v", destinations, want)
		}
		if copies := storedCopies(t, rig.client, contracts.PrivateSubject("PRIV", ">")); copies != 4 {
			t.Fatalf("the stream holds %d messages in PRIV's form, want both topic copies, the forward and the claimant's copy", copies)
		}
	})

	t.Run("committed_after_switch", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		seedProjectOf(t, rig.database, "SWITCH", "public", false)
		seedProjectIssue(t, rig.database, "SWITCH", "SWITCH-1", "")
		// Appended while the project is public, and read by the batch once its switch to private
		// has committed.
		event := appendProjectMessage(t, rig, "SWITCH-1")
		if _, err := rig.database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'SWITCH'`); err != nil {
			t.Fatalf("switch SWITCH to private: %v", err)
		}

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, event)
		for _, topic := range []string{
			"notifications.dispatch.issue.SWITCH-1.message.created",
			"notifications.dispatch.issue.SWITCH.SWITCH-1.message.created",
		} {
			private := contracts.PrivateSubject("SWITCH", topic)
			onlyIn(t, rig.client, topic, private, bus.ForwardMsgID(dispatchKey(event), private))
		}
	})

	t.Run("retry_keeps_id", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newPrivateFormRig(t)
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "")
		event := appendProjectMessage(t, rig, "PRIV-1")
		// The first private publish is stored and its acknowledgement lost (lostKeepAck: a stored
		// publish of the outbox's, which the private topic copy is), so the event is sent again.
		publisher := lostKeepAck(rig.client)
		outbox := holding(t, rig.publisherOn(publisher))

		outbox.scan(ctx, unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			dueNow(t, rig.database, event.ID)
			outbox.scan(ctx, unfenced{})
		}

		allPublished(t, rig.database, event)
		if sent := publisher.keeps.Load(); sent != 3 {
			t.Fatalf("the outbox made %d stored publishes, want both issue subjects and the lost copy's retry", sent)
		}
		for _, topic := range []string{
			"notifications.dispatch.issue.PRIV-1.message.created",
			"notifications.dispatch.issue.PRIV.PRIV-1.message.created",
		} {
			onlyIn(t, rig.client, topic, inPrivate(topic), bus.ForwardMsgID(dispatchKey(event), inPrivate(topic)))
		}
	})

	t.Run("expiry_notice_read", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newPrivateFormRig(t)
		const role = "legion-priv-expired"
		rig.silent(t, contracts.RoleTopicPrefix+role)
		seedProjectIssue(t, rig.database, "PRIV", "PRIV-1", "role:"+role)
		event := appendProjectMessage(t, rig, "PRIV-1")
		outbox := holding(t, rig.deps())
		outbox.scan(ctx, unfenced{})
		kept := inPrivate(bus.KeptRoleSubject(role))
		lane := storedOn(t, rig.client, kept)
		if len(lane) != 1 {
			t.Fatalf("PRIV's kept lane of %s holds %d copies, want the scan's one", role, len(lane))
		}
		// The listener's walk stores the expiry notice of a copy in that copy's form.
		item := envelopeOf(t, lane[0])
		notice, err := json.Marshal(bus.KeptCopyExpiry{
			EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
			Attempt:   bus.KeptCopyAttempt(lane[0].MsgID, item.DedupeKey, kept),
			DedupeKey: item.DedupeKey, Sequence: lane[0].Sequence,
			KeptAt: lane[0].Time.UnixMilli(), DroppedAt: lane[0].Time.Add(time.Hour).UnixMilli(),
		})
		if err != nil {
			t.Fatalf("encode the expiry notice: %v", err)
		}
		js, err := rig.conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		if _, err := js.Publish(inPrivate(bus.KeptExpiredSubject(role)), notice, natsgo.MsgId(bus.KeptExpiryMsgID(role, lane[0].Sequence))); err != nil {
			t.Fatalf("store the expiry notice in PRIV's form: %v", err)
		}

		outbox.passKeptExpiries(ctx, unfenced{})

		rows := expiryRows(t, rig.database, event.ID, role)
		if len(rows) != 1 || rows[0].attempt != 1 || rows[0].sequence != lane[0].Sequence || !rows[0].settled ||
			rows[0].outcome == nil || *rows[0].outcome != expiryKept {
			t.Fatalf("the outbox recorded %+v, want the PRIV notice's copy at attempt 1, settled kept again", rows)
		}
		again := storedOn(t, rig.client, kept)
		if len(again) != 2 || again[1].MsgID != bus.KeptAttemptMsgID(dispatchKey(event), kept, 2) {
			t.Fatalf("PRIV's kept lane of %s holds %d copies (last id %q), want the copy kept again in PRIV's form under %q",
				role, len(again), lastMsgID(again), bus.KeptAttemptMsgID(dispatchKey(event), kept, 2))
		}
		if leaked := storedOn(t, rig.client, bus.KeptRoleSubject(role)); len(leaked) != 0 {
			t.Fatalf("the public kept lane of %s holds %d copies, want none", role, len(leaked))
		}
	})

	t.Run("closing_project", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		seedProjectOf(t, rig.database, "CLOSE", "public", true)
		seedProjectIssue(t, rig.database, "CLOSE", "CLOSE-1", "")
		event := appendProjectMessage(t, rig, "CLOSE-1")

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		allPublished(t, rig.database, event)
		for _, topic := range []string{
			"notifications.dispatch.issue.CLOSE-1.message.created",
			"notifications.dispatch.issue.CLOSE.CLOSE-1.message.created",
		} {
			private := contracts.PrivateSubject("CLOSE", topic)
			if item := onlyIn(t, rig.client, topic, private, bus.ForwardMsgID(dispatchKey(event), private)); item.Topic != topic {
				t.Fatalf("the closing project's copy names topic %q, want %q", item.Topic, topic)
			}
		}
	})
}
