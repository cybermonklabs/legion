package outbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/roleresolution"
)

var writtenRecipients = []struct {
	name   string
	marked bool
}{
	{"its write recorded its rows", true},
	{"its write recorded none", false},
}

func TestAnArchitectNoticeHasTheReasonArchitectAndTheAnswersListIt(t *testing.T) {
	t.Parallel()
	for _, written := range writtenRecipients {
		t.Run(written.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			if written.marked {
				rig.broker.RecordRecipients()
			}
			ctx := t.Context()
			const issue, architect = "TT-1", "ses_noticed_architect"
			entry := roleresolution.SessionEntry{SelfSubscribed: true}
			rig.claim(t, feedRole, feedHolder, entry)
			rig.claim(t, "work-architect", architect, entry)
			receiver := rig.receiver(t, architect)
			seedIssue(t, rig.database, issue, nil)
			if _, err := rig.database.Pool.Exec(ctx, `insert into issue_role_session_holders
				(issue_key, role, session, claim, daemon_proven) values ($1, 'architect', $2, 'work-architect', true)`,
				issue, architect); err != nil {
				t.Fatal(err)
			}
			author := model.Actor{Kind: "user", ID: "alice"}
			post := seedThreadComment(t, rig.database, issue, "", author, nil)
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: "comment.created", Actor: author, Notify: true,
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: post, Body: "The repaired pipeline reached staging."}},
			})

			holding(t, rig.guardedDeps(t, map[string]string{feedRole: feedHolder})).scan(ctx, unfenced{})
			if got := receiver.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(event.ID) {
				t.Fatalf("architect got %v, want one copy of work comment %d", got, event.ID)
			}
			var reasons []string
			for _, row := range storetest.ReadRecipientRows(t, rig.database, []int64{event.ID})[event.ID] {
				if row.Kind == model.RecipientKindSession && row.Addressee == architect {
					reasons = append(reasons, row.Reason)
				}
			}
			if !slices.Equal(reasons, []string{model.RecipientReasonArchitect}) {
				t.Errorf("the architect's rows of work comment %d have the reasons %q, want one row of the reason %q",
					event.ID, reasons, model.RecipientReasonArchitect)
			}
			if got := answersOf(t, rig, architect); !slices.Equal(got, []string{post}) {
				t.Errorf("the architect's answers list %q, want the person's comment %s", got, post)
			}
		})
	}
}

func TestAReplyToAControllersOwnCommentReachesItWhateverItsWriteRecorded(t *testing.T) {
	t.Parallel()
	for _, written := range writtenRecipients {
		t.Run(written.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			if written.marked {
				rig.broker.RecordRecipients()
			}
			ctx := t.Context()
			const issue = "TT-1"
			rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
			controller := rig.receiver(t, feedHolder)
			seedIssue(t, rig.database, issue, nil)
			alice := model.Actor{Kind: "user", ID: "alice"}
			root := seedThreadComment(t, rig.database, issue, "", model.Actor{Kind: "session", ID: feedHolder}, nil)
			reply := seedThreadComment(t, rig.database, issue, "", alice, &root)
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: "comment.created", Actor: alice, Notify: true,
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: reply, ReplyTo: &root, Body: "Staging is green."}},
			})

			holding(t, rig.guardedDeps(t, map[string]string{feedRole: feedHolder})).scan(ctx, unfenced{})
			var copies int
			for _, item := range controller.receivedNow(t, rig.client) {
				if item.EventID == envelopeKey(event.ID) {
					copies++
				}
			}
			if copies != 1 {
				t.Fatalf("controller got %d copies of the reply %d to its own comment, want one", copies, event.ID)
			}
		})
	}
}

func markedSessionsOf(t *testing.T, event model.Event, rows []eventRecipient, look *lookups) map[string]destination {
	t.Helper()
	item := &batchEvent{pendingEvent: pendingEvent{event: event, marked: true, recipients: rows}}
	item.item.Topic = "notifications.dispatch.issue.TT.TT-1"
	selected, err := eventDestinations(item, look)
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]destination{}
	for _, dest := range selected.list {
		if session, ok := subjectnames.AgentSession(dest.subject); ok {
			sessions[session] = dest
		}
	}
	return sessions
}

func TestAMarkedEventsArchitectRowNamesNoCopyAndItsNoticeGoesToTheArchitectNow(t *testing.T) {
	t.Parallel()
	const former, current = "ses_former_architect", "ses_current_architect"
	sessions := markedSessionsOf(t, model.Event{
		ID: 1, IssueKey: new("TT-1"), Project: "TT", Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-00000000a001", Body: "Staging is green."}},
	}, []eventRecipient{{Kind: model.RecipientKindSession, Addressee: former, Reason: model.RecipientReasonArchitect}},
		&lookups{architects: map[string]architectRoute{"TT-1": {session: current}}})
	if _, sent := sessions[former]; sent || len(sessions) != 1 {
		t.Errorf("the marked comment goes to the sessions %v, want the architect %s alone and not %s, whom its row names", sessions, current, former)
	}
	if notice, ok := sessions[current]; !ok || !notice.architectNotice || notice.reason != model.RecipientReasonArchitect {
		t.Errorf("the marked comment's copy to %s is %+v, want its architect notice of the reason %q", current, notice, model.RecipientReasonArchitect)
	}
}

func TestAMarkedEventThisBuildCannotDecodeGoesToNoArchitect(t *testing.T) {
	t.Parallel()
	const recorded = "ses_recorded_author"
	sessions := markedSessionsOf(t, model.Event{
		ID: 2, IssueKey: new("TT-1"), Project: "TT", Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true,
		Payload: model.UndecodedEventPayload(`{"id":"00000000-0000-0000-0000-00000000a002","body":7}`),
	}, []eventRecipient{{Kind: model.RecipientKindSession, Addressee: recorded, Reason: model.RecipientReasonAuthor}},
		&lookups{architects: map[string]architectRoute{"TT-1": {session: "ses_current_architect"}}})
	if _, ok := sessions[recorded]; !ok || len(sessions) != 1 {
		t.Errorf("the undecoded marked comment goes to the sessions %v, want %s alone, whom its row names", sessions, recorded)
	}
}
