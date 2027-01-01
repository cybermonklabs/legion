package outbox

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roles"
)

var sessionCopyForms = []subjectnames.SessionCopyForm{false, true}

func placedCopy(t *testing.T, form subjectnames.SessionCopyForm, project, session string) string {
	t.Helper()
	placed, err := form.Place(project, session)
	if err != nil {
		t.Fatalf("place %s's copy with the form %t under %q: %v", session, form, project, err)
	}
	return placed.Subject
}

// TestAnArchitectWhoHandedACopyBackOnEitherFormIsPassedOver holds the issue architect lookup to the
// session that a handed-back copy names, on every form the copy can be stored on: the architect who
// handed it back is passed over for the next one. A copy that another session handed back passes
// over no one.
func TestAnArchitectWhoHandedACopyBackOnEitherFormIsPassedOver(t *testing.T) {
	t.Parallel()
	const handedBack, next = "ses_handed_back", "ses_next_architect"
	look := &lookups{architects: map[string]architectRoute{"TT-1": {session: handedBack, alternates: []string{next}}}}
	returned := []string{contracts.AgentSubject("TT", handedBack), placedCopy(t, true, "", handedBack)}
	for _, form := range sessionCopyForms {
		returned = append(returned, placedCopy(t, form, "TT", handedBack))
	}
	for _, subject := range returned {
		if route, err := look.issueArchitect("TT-1", "", "", subject); err != nil || route.session != next {
			t.Errorf("after %s handed its copy back on %s, the architect is %q (%v), want %q", handedBack, subject, route.session, err, next)
		}
	}
	other := placedCopy(t, true, "TT", "ses_other")
	if route, err := look.issueArchitect("TT-1", "", "", other); err != nil || route.session != handedBack {
		t.Errorf("control: after ses_other handed its copy back on %s, the architect is %q (%v), want %q", other, route.session, err, handedBack)
	}
}

// TestAReofferGoesToTheArchitectItsCopyCameBackFromOnEitherForm holds the reoffer of a returned
// architect copy to the session that the copy's subject names, with the form off and on: a due copy
// goes back to the architect it came from, an architect that handed its copy back is passed over
// for the next one with a due copy, and a copy not yet due is offered to no one.
func TestAReofferGoesToTheArchitectItsCopyCameBackFromOnEitherForm(t *testing.T) {
	t.Parallel()
	const previous, next = "ses_previous_architect", "ses_next_architect"
	look := &lookups{
		architects: map[string]architectRoute{"TT-1": {session: previous, alternates: []string{next}}},
		childFactReaders: map[childArchitectScope]childFactReaders{
			{"TT-1", ""}: {reofferAllowed: map[string]bool{previous: true, next: true}},
		},
	}
	for _, form := range sessionCopyForms {
		previousCopy, nextCopy := placedCopy(t, form, "TT", previous), placedCopy(t, form, "TT", next)
		for _, row := range []struct {
			name             string
			reoffers         []architectReoffer
			handovers        []string
			session, subject string
		}{
			{"a due copy", []architectReoffer{{Subject: previousCopy, Due: true}}, nil, previous, previousCopy},
			{"a copy its architect handed back", []architectReoffer{{Subject: previousCopy, Due: true}, {Subject: nextCopy, Due: true}},
				[]string{previousCopy}, next, nextCopy},
			{"control: a copy not yet due", []architectReoffer{{Subject: previousCopy}}, nil, "", ""},
		} {
			route, reoffer := look.reofferArchitect("TT-1", "", row.reoffers, row.handovers)
			var subject string
			if reoffer != nil {
				subject = reoffer.Subject
			}
			if route.session != row.session || subject != row.subject {
				t.Errorf("with the form %t, %s is offered to %q as %q, want %q as %q", form, row.name, route.session, subject, row.session, row.subject)
			}
		}
	}
}

// TestAnArchitectFactWaitsWhileItsArchitectHandedItBackOnEitherForm holds the batch read of a fact
// that owes only its issue architect to the session that a handed-back copy names, on every form
// the copy can be stored on: while the one architect handed its copy back, the fact is not read. A
// copy that another session handed back leaves the fact to be read.
func TestAnArchitectFactWaitsWhileItsArchitectHandedItBackOnEitherForm(t *testing.T) {
	t.Parallel()
	const architect = "ses_returning_architect"
	type handedBack struct {
		name, subject string
		read          bool
	}
	rows := []handedBack{
		{"the project's agent subject", contracts.AgentSubject("TT", architect), false},
		{"Dispatch's form under no project", placedCopy(t, true, "", architect), false},
		{"control: another session's copy on Dispatch's form", placedCopy(t, true, "TT", "ses_other"), true},
	}
	for _, form := range sessionCopyForms {
		rows = append(rows, handedBack{copyFormName(form), placedCopy(t, form, "TT", architect), false})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			seedIssue(t, database, "TT-1", nil)
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			      values ('TT-2', 'TT', 2, 'Child', '{"kind":"user","id":"alice"}', 'V', 'TT-1')`)
			exec(`insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven)
			      values ('TT-1', 'architect', $1, 'parent-architect', true)`, architect)
			fact := appendEvent(t, database, events.NewBroker(), model.Event{
				IssueKey: new("TT-1"), Type: contracts.DispatchChildStatus, Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.ChildStatusEventPayload{ChildKey: "TT-2", From: "todo", To: "in_progress"},
			})
			exec(`update events set owed_keys = $2 where id = $1`, fact.ID, []string{model.OwedIssueArchitect})
			exec(`insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, handover, returned_at, processed_at)
			      values ('stream', 6, $1, $2, true, now(), now())`, fact.ID, row.subject)
			deps := Deps{Store: database, ControllerDeliveryGate: true}
			pending, stopped, _, err := readBatch(ctx, deps, holding(t, deps).instance)
			if err != nil || stopped {
				t.Fatalf("read the batch: stopped %t, %v", stopped, err)
			}
			if read := slices.Contains(pendingIDs(pending), fact.ID); read != row.read {
				t.Errorf("with a copy handed back on %s, the fact owing %s is read %t, want %t", row.subject, architect, read, row.read)
			}
		})
	}
}

func copyFormName(form subjectnames.SessionCopyForm) string {
	if form {
		return "Dispatch's form"
	}
	return "the agent subject"
}

func controllerFeedFrame(t *testing.T) contracts.Envelope {
	t.Helper()
	item, err := envelope(model.Event{
		ID: 7, Project: "TT", ProjectKey: new("TT"), Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		CreatedAt: time.Now(), Payload: model.ControllerFeedEventPayload{Project: "TT", Text: feedText},
	}, "", nil)
	if err != nil {
		t.Fatalf("encode the controller feed: %v", err)
	}
	item.Topic = feedTopic
	return item
}

// TestFeedCustodyFindsAFrameStoredOnEitherFormOfItsHoldersCopy holds the custody check of a
// controller feed to the frame stored for its holder with the form off and on: the agent subject's
// copy and the copy on Dispatch's form under the feed's project are both found. A copy under
// another project, and a copy of another holder, are not.
func TestFeedCustodyFindsAFrameStoredOnEitherFormOfItsHoldersCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	item := controllerFeedFrame(t)
	ids := bus.ControllerFeedReceiptIDs(item)
	if len(ids) == 0 {
		t.Fatalf("UNKNOWN: the frame %+v is not read as a controller feed", item)
	}
	since := time.Now().Add(-time.Minute)
	type storedFrame struct {
		name, subject, storedBy, holder string
		retained                        bool
	}
	rows := []storedFrame{
		{"control: Dispatch's form under another project", placedCopy(t, true, "OTHER", "ses_feed_elsewhere"), "ses_feed_elsewhere", "ses_feed_elsewhere", false},
		{"control: another holder's copy on Dispatch's form", placedCopy(t, true, "TT", "ses_feed_other"), "ses_feed_other", "ses_feed_absent", false},
	}
	for _, form := range sessionCopyForms {
		holder := fmt.Sprintf("ses_feed_form_%t", form)
		rows = append(rows, storedFrame{copyFormName(form), placedCopy(t, form, "TT", holder), holder, holder, true})
	}
	for _, row := range rows {
		stored := item
		stored.DedupeKey = contracts.RoleForwardDedupeKey(item, row.storedBy)
		if err := rig.client.PublishStoredAs(ctx, row.subject, stored, bus.ForwardMsgID(stored.DedupeKey, contracts.LegacyAgentSubject(row.storedBy))); err != nil {
			t.Fatalf("%s: store the frame on %s: %v", row.name, row.subject, err)
		}
		retained, err := retainedControllerFeed(ctx, rig.client, ids, "TT", row.holder, since)
		if err != nil || retained != row.retained {
			t.Errorf("%s: with the frame on %s, the feed is retained for %s: %t, %v; want %t", row.name, row.subject, row.holder, retained, err, row.retained)
		}
	}
}

type sizedFeeds struct {
	Publisher
	subject, msgID string
}

func (s *sizedFeeds) RelayFrameTooLarge(subject string, _ contracts.Envelope, msgID string, _ bus.Keep) error {
	s.subject, s.msgID = subject, msgID
	return errors.New("the frame does not fit")
}

// TestAFeedIsSizedOnTheSubjectItsFormPlacesIt holds the size check of a controller feed's forward
// to the subject that the forward is stored on, with the form off and on, under the agent subject's
// message id.
func TestAFeedIsSizedOnTheSubjectItsFormPlacesIt(t *testing.T) {
	t.Parallel()
	const holder = "ses_feed_sized"
	item := controllerFeedFrame(t)
	msgID := bus.ForwardMsgID(contracts.RoleForwardDedupeKey(item, holder), contracts.LegacyAgentSubject(holder))
	for _, form := range sessionCopyForms {
		sizer := &sizedFeeds{}
		if !controllerFeedNeedsManifest(sizer, form, "TT", holder, item) {
			t.Errorf("with the form %t, a feed that does not fit needs no manifest", form)
		}
		if subject := placedCopy(t, form, "TT", holder); sizer.subject != subject || sizer.msgID != msgID {
			t.Errorf("with the form %t, the feed is sized on %q as %q, want %q as %q", form, sizer.subject, sizer.msgID, subject, msgID)
		}
	}
}

// TestALateControllerReplyToASessionListedOnItsFormIsNotAddedAgain holds a late controller reply to
// the copy that its session already has on the subject the form places it on: the listed copy does
// not become the reply's. A session not listed gets the reply's copy.
func TestALateControllerReplyToASessionListedOnItsFormIsNotAddedAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_late_reply"
	for _, form := range sessionCopyForms {
		subject := placedCopy(t, form, "TT", session)
		listed := &destinations{project: "TT", copyForm: form, seen: map[string]struct{}{}}
		listed.addDirectSession(session, "publish route to", session, model.RecipientReasonRoute, false)
		listed.lateControllerReplies[0] = lateControllerReply{session: session, followsThread: true}
		listed.addLateControllerReplies()
		if len(listed.list) != 1 || listed.list[0].subject != subject || listed.list[0].controllerReplySession != "" || listed.list[0].followsThread {
			t.Errorf("with the form %t, the listed copy became %+v, want one copy on %s that is no reply's", form, listed.list, subject)
		}
		unlisted := &destinations{project: "TT", copyForm: form, seen: map[string]struct{}{}}
		unlisted.lateControllerReplies[0] = lateControllerReply{session: session, followsThread: true}
		unlisted.addLateControllerReplies()
		if len(unlisted.list) != 1 || unlisted.list[0].subject != subject || unlisted.list[0].controllerReplySession != session || !unlisted.list[0].followsThread {
			t.Errorf("control: with the form %t, the late reply to an unlisted session made %+v, want the reply's copy on %s", form, unlisted.list, subject)
		}
	}
}

// TestAControllersAnswerCopyOnItsFormIsCoalescedIntoItsRoleForward holds the copy of an answer to a
// controller, on the subject the form places it on, to its role's forward: the direct copy is
// dropped and the role's forward stands for it. A holder that is no controller keeps both copies.
func TestAControllersAnswerCopyOnItsFormIsCoalescedIntoItsRoleForward(t *testing.T) {
	t.Parallel()
	const holder = "ses_answering_controller"
	for _, form := range sessionCopyForms {
		subject := placedCopy(t, form, "TT", holder)
		for _, controller := range []bool{true, false} {
			recipients := controllerRecipients{
				holders: map[string]struct{}{},
				roles:   map[string]roleResolution{"reviewer": {resolution: roles.Resolution{Holder: holder, State: roles.Live}}},
			}
			if controller {
				recipients.holders[holder] = struct{}{}
			}
			item := &batchEvent{pendingEvent: pendingEvent{event: model.Event{Project: "TT", Type: "ask.answered"}}, copyForm: form}
			d := &destinations{project: "TT", copyForm: form, seen: map[string]struct{}{}, controllerRecipients: recipients}
			d.addRole("reviewer", "publish role", "reviewer", model.RecipientReasonAnswerParty)
			d.addDirectSession(holder, "publish addressed reply to", holder, model.RecipientReasonAuthor, false)
			d.dedupeControllerAnswer(item)
			switch {
			case controller && (len(d.list) != 1 || d.list[0].role != "reviewer" || d.list[0].coalescedSubject != subject):
				t.Errorf("with the form %t, the controller's copies are %+v, want the role's forward alone, coalescing %s", form, d.list, subject)
			case !controller && len(d.list) != 2:
				t.Errorf("control: with the form %t, the copies of a holder that is no controller are %+v, want both", form, d.list)
			}
		}
	}
}

// TestAnArchitectOutsideTheFactsScopeLosesItsCopyOnItsForm holds an issue architect outside a
// fact's scope to the copy it has on the subject the form places it on: the copy is dropped and the
// fact waits for an architect in scope. Another session's copy stays.
func TestAnArchitectOutsideTheFactsScopeLosesItsCopyOnItsForm(t *testing.T) {
	t.Parallel()
	const architect, follower = "ses_scoped_architect", "ses_scoped_follower"
	look := &lookups{
		architects: map[string]architectRoute{"TT-1": {session: architect}},
		childFactReaders: map[childArchitectScope]childFactReaders{
			{"TT-1", ""}: {outsideScope: map[string]bool{architect: true}},
		},
	}
	for _, form := range sessionCopyForms {
		item := &batchEvent{pendingEvent: pendingEvent{event: model.Event{
			IssueKey: new("TT-1"), Project: "TT", Type: "comment.created", Notify: true, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: "c1", IssueKey: new("TT-1"), Body: "Scope"}},
		}}, copyForm: form}
		d := &destinations{project: "TT", copyForm: form, seen: map[string]struct{}{}}
		d.addDirectSession(architect, "publish route to", architect, model.RecipientReasonRoute, false)
		d.addDirectSession(follower, "publish follower to", follower, model.RecipientReasonFollower, false)
		if err := addIssueArchitect(item, look, d); err != nil {
			t.Fatalf("with the form %t, add the issue architect: %v", form, err)
		}
		var subjects []string
		for _, dest := range d.list {
			subjects = append(subjects, dest.subject)
		}
		want := []string{placedCopy(t, form, "TT", follower)}
		if !slices.Equal(subjects, want) || d.awaitingArchitect != architectScopePending {
			t.Errorf("with the form %t, the fact goes to %v and waits %d, want %v and %d", form, subjects, d.awaitingArchitect, want, architectScopePending)
		}
	}
}
