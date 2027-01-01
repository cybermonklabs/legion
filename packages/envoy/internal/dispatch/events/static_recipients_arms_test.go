package events_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

// A payload id that an arm reads as a uuid is bound in its canonical form, whatever form the
// payload holds it in, and an id that is no uuid adds no arm. The id here is a reply's reply_to,
// which arm 4a reads.
func TestAPayloadIDBindsItsCanonicalFormAndANonUUIDAddsNoArm(t *testing.T) {
	t.Parallel()
	const canonical = "0f8fad5b-d9cb-469f-a165-70867728950e"
	for _, test := range []struct {
		replyTo string
		read    bool
	}{
		{canonical, true},
		{"{0F8FAD5B-D9CB-469F-A165-70867728950E}", true},
		{"not a uuid", false},
	} {
		var args []any
		bind := func(value any) string {
			args = append(args, value)
			return "$" + strconv.Itoa(len(args))
		}
		arms, err := recipients.Arms(recipients.Event{
			Type: "comment.created", Notify: true, ActorKind: "user", ActorID: "alice", IssueKey: new("PP-1"),
			Payload: recipients.Payload{ReplyTo: test.replyTo},
		}, events.StaticRecipientsRules, bind)
		if err != nil {
			t.Fatalf("the arms of a reply to %q: %v", test.replyTo, err)
		}
		read := slices.ContainsFunc(arms, func(arm recipients.Arm) bool { return arm.Route == "4a" })
		if read != test.read {
			t.Errorf("a reply to %q admits arm 4a: %t, want %t", test.replyTo, read, test.read)
		}
		if read && !slices.Contains(args, any(canonical)) {
			t.Errorf("a reply to %q binds %v, want the reply_to as %s", test.replyTo, args, canonical)
		}
	}
}

func TestAMovedQuestionOrPostNamesNoNodeAuthor(t *testing.T) {
	t.Parallel()
	payload, err := recipients.DecodePayload([]byte(`{"by_person":true,"nodes":[
		{"kind":"ask","act":"moved","author":{"kind":"session","id":"asker"}},
		{"kind":"requirement","act":"moved","author":{"kind":"session","id":"proposer"}},
		{"kind":"comment","act":"moved","author":{"kind":"user","id":"alice","act":{"session":"poster"}}},
		{"kind":"check","act":"edited","author":{"kind":"user","id":"alice","act":{"session":"writer"}}}
	]}`))
	if err != nil {
		t.Fatalf("decode the payload of a write that moves posts and changes a requirement: %v", err)
	}
	if want := []string{"proposer", "writer"}; !slices.Equal(payload.NodeAuthors, want) {
		t.Errorf("the node authors are %q, want %q: the author of a moved post is told of no move", payload.NodeAuthors, want)
	}
}

// Rules that leave a rule out would build a statement that records no row, or the wrong rows,
// with no error, so Arms and Statement refuse them.
func TestArmsAndStatementRefuseRulesThatLeaveARuleOut(t *testing.T) {
	t.Parallel()
	event := recipients.Event{
		Type: "comment.created", Notify: true, ActorKind: "user", ActorID: "alice", IssueKey: new("PP-1"),
		Payload: recipients.Payload{ID: "0f8fad5b-d9cb-469f-a165-70867728950e"},
	}
	bind := func(any) string { return "$1" }
	if _, ok, err := recipients.Statement(event, events.StaticRecipientsRules, "$0", bind); err != nil || !ok {
		t.Fatalf("a person's comment under the production rules builds a statement: %t, %v, want one and no error", ok, err)
	}
	for _, test := range []struct {
		left  string
		leave func(*recipients.Rules)
	}{
		{"MentionSession", func(r *recipients.Rules) { r.MentionSession = nil }},
		{"MentionTaken", func(r *recipients.Rules) { r.MentionTaken = nil }},
		{"RoleRoutePattern", func(r *recipients.Rules) { r.RoleRoutePattern = "" }},
		{"SessionRoutePattern", func(r *recipients.Rules) { r.SessionRoutePattern = "" }},
		{"PersonWords", func(r *recipients.Rules) { r.PersonWords = nil }},
		{"AskFollowers", func(r *recipients.Rules) { r.AskFollowers = "" }},
	} {
		rules := events.StaticRecipientsRules
		test.leave(&rules)
		if arms, err := recipients.Arms(event, rules, bind); err == nil {
			t.Errorf("Arms took rules without %s and answered %d arms, want an error", test.left, len(arms))
		}
		if _, ok, err := recipients.Statement(event, rules, "$0", bind); err == nil {
			t.Errorf("Statement took rules without %s and answered a statement: %t, want an error", test.left, ok)
		}
	}
}

// An event that MayAdmitArm says no arm can take is one whose payload its writer does not decode,
// so no payload, however full, gives it an arm.
func TestNoPayloadGivesAnArmToAnEventMayAdmitArmTurnsAway(t *testing.T) {
	t.Parallel()
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	full := recipients.Payload{
		ID: id, AskID: id, ReplyTo: id, InReplyTo: id, SessionID: "probe-session", ArtifactID: id,
		PreviousSessionID: "probe-previous-session",
		AnchorArtifactID:  id, NamedTargets: []string{"session:probe-party", "role:probe-role"},
		PreviousClaimant: "probe-previous", Mentions: true, Under: "dispatch://PP-1", NodeAuthors: []string{"probe-node-author"},
	}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, notify := range []bool{false, true} {
			for _, actorKind := range []string{"user", "session"} {
				arms, err := recipients.Arms(recipients.Event{
					Type: eventType, Notify: notify, ActorKind: actorKind, ActorID: "probe-actor",
					IssueKey: new("PP-1"), ArtifactID: new(id), Payload: full,
				}, events.StaticRecipientsRules, func(any) string { return "$1" })
				if err != nil {
					t.Fatalf("the arms of a %s's %s: %v", actorKind, eventType, err)
				}
				if len(arms) > 0 && !recipients.MayAdmitArm(eventType, notify) {
					t.Errorf("a %s's %s that notifies: %t takes %d arms, and MayAdmitArm says it can take none", actorKind, eventType, notify, len(arms))
				}
			}
		}
	}
}

func TestAskWithdrawalAdmitsFollowerAndClaimantArmsWithoutSpecCredits(t *testing.T) {
	t.Parallel()
	payload, err := recipients.DecodePayload([]byte(`{
		"id":"0f8fad5b-d9cb-469f-a165-70867728950e",
		"under":"dispatch://PP-1",
		"withdrawn_answer":{"user":"alice","selected":["Ship"],"text":null,"at":"2026-12-01T00:00:00Z"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	event := recipients.Event{Type: "ask.opened", Notify: true, ActorKind: "user", ActorID: "alice", IssueKey: new("PP-1"), Payload: payload}
	arms, err := recipients.Arms(event, events.StaticRecipientsRules, func(any) string { return "$1" })
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"2", "5"} {
		if !slices.ContainsFunc(arms, func(arm recipients.Arm) bool { return arm.Route == route }) {
			t.Errorf("withdrawal arms = %+v, missing route %s", arms, route)
		}
	}
	if tells, _ := recipients.TellsSpecCredits(event); tells {
		t.Error("a withdrawal reaches spec credits as if it were a new question")
	}
	if !recipients.MayAdmitArm(event.Type, false) {
		t.Error("a quiet withdrawal cannot reach the follower arm")
	}
}
