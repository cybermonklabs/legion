package roleservice_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func plainScene(t *testing.T) *scene { return newScene(t, actRow{}, t.Name()) }

// losing answers each call of this name with an error, as often as times says.
func (s *scene) losing(name string, times int) {
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == name && times > 0 {
			times--
			return rolemailbox.ErrTryAgain
		}
		return do()
	}))
}

func waiting(t *testing.T, s *scene) int {
	t.Helper()
	subjects, err := s.world.Mail.Subjects(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	return len(subjects)
}

func TestWhatASendIsAnswered(t *testing.T) {
	operator := rolelease.Caller{Kind: rolelease.CallerOperator, Principal: "person-2", SeesAll: true}
	large := func(ask *roleservice.SendRequest) {
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Payload = strings.Repeat("x", 1<<20) })
	}
	for _, row := range []struct {
		what    string
		by      rolelease.Caller
		before  func(s *scene)
		change  func(*roleservice.SendRequest)
		result  string
		reason  string
		waitMs  uint64
		stored  int
		charged int
	}{
		{"a session's own send is charged", sender, nil, nil, "stored", "", 0, 1, 1},
		{"a send of Dispatch is not charged", dispatch, nil, nil, "stored", "", 0, 1, 0},
		{"an operator's send for a session is not charged", operator, nil,
			func(ask *roleservice.SendRequest) { ask.SourceSession = sender.Session }, "stored", "", 0, 1, 0},
		{"an operator's send that names no session has nobody to tell", operator, nil, nil, "refused", "no_source_session", 0, 0, 0},
		{"an empty budget stores nothing", sender, func(s *scene) { s.world.Exhaust(7 * time.Second) }, nil, "unavailable", "sender_rate_limited", 7000, 0, 0},
		{"a wait of less than a millisecond is one", sender, func(s *scene) { s.world.Exhaust(time.Microsecond) }, nil, "unavailable", "sender_rate_limited", 1, 0, 0},
		{"a budget that cannot be read stores nothing", sender, func(s *scene) { s.losing("Budget.Take", 1) }, nil, "unavailable", "", 5000, 0, 0},
		{"a full store refuses in the open", sender, func(s *scene) {
			s.world.MailRoom(10)
			s.engine = s.world.Engine()
		}, nil, "unavailable", "", 5000, 0, 1},
		{"a message that fits into no page", sender, nil, large, "refused", "too_large", 0, 0, 1},
		{"a send that needs an agent that runs", sender, nil,
			func(ask *roleservice.SendRequest) { ask.Mode = rolelease.ModeConnectedOnly }, "refused", "session_stopped", 0, 0, 1},
		{"a sender outside the role's project", rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-3", Session: "ses_out"},
			func(s *scene) { s.world.Private("ACME", rolelease.No) }, nil, "refused", "topic_not_in_project", 0, 0, 0},
		{"a group that moves", sender, func(s *scene) { s.world.Serve(roleservice.Groups{}) }, nil, "unavailable", "", 5000, 0, 0},
		{"a clock that is wrong", sender, func(s *scene) { s.world.StoreBehind(11 * time.Second) }, nil, "unavailable", "", 5000, 0, 0},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			if row.before != nil {
				row.before(s)
			}
			got := s.send(row.by, "m-1", row.change)
			if got.Result != row.result || got.Reason != row.reason || got.RetryAfterMs != row.waitMs {
				t.Errorf("Send = %+v, want %s %q after %d ms", got, row.result, row.reason, row.waitMs)
			}
			if hasEvent := got.EventID != ""; hasEvent != (row.result == "stored") {
				t.Errorf("a %s answer has the event id %q", got.Result, got.EventID)
			}
			if stored, charged := waiting(t, s), s.world.Taken(sender.Session)+s.world.Taken(""); stored != row.stored || charged != row.charged {
				t.Errorf("%d copies stored and %d sends charged, want %d and %d", stored, charged, row.stored, row.charged)
			}
			outcomes, err := s.world.Outcomes.Keys(t.Context(), ">")
			if recorded := len(outcomes) == 1; err != nil || recorded != (row.result != "unavailable") {
				t.Errorf("the outcomes %q are recorded for a %s answer (%v)", outcomes, got.Result, err)
			}
		})
	}
}

func TestAListenerDoesASendOfItsRoles(t *testing.T) {
	s := plainScene(t)
	listener := roleservice.Group{Side: roleservice.SideListener}
	s.world.Serve(roleservice.Groups{Small: listener, Rest: listener})
	_, err := s.engine.Send(t.Context(), sender, roleservice.SendRequest{Role: "reviewer", Project: "ACME", ID: "m-1", Origin: "o", Envelope: envelopeOf(t, func(*contracts.Envelope) {})})
	if !errors.Is(err, roleservice.ErrListenerServes) || s.world.Taken(sender.Session) != 0 {
		t.Errorf("Send = %v, and %d sends charged, want ErrListenerServes and none", err, s.world.Taken(sender.Session))
	}
}

func TestASendThatCanNeverBeTakenIsAnError(t *testing.T) {
	valid := roleservice.SendRequest{Role: "reviewer", Project: "ACME", ID: "m-1", Origin: "envoy.x", Mode: rolelease.ModeOrdinary}
	for what, change := range map[string]func(*roleservice.SendRequest, *contracts.Envelope){
		"no role":                       func(ask *roleservice.SendRequest, _ *contracts.Envelope) { ask.Role = "No Role" },
		"no id":                         func(ask *roleservice.SendRequest, _ *contracts.Envelope) { ask.ID = "" },
		"a source kept for a publisher": func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.Source = "github" },
		"a key of a forwarded message":  func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.DedupeKey = "envoy.role.forward.x" },
		"a key of a message taken over": func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.DedupeKey = "agent.takeover.x" },
		"no text":                       func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.PayloadSummary = " \n" },
		"an unknown urgency":            func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.Urgency = "now" },
	} {
		t.Run(what, func(t *testing.T) {
			s, ask := plainScene(t), valid
			ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { change(&ask, item) })
			if got, err := s.engine.Send(t.Context(), sender, ask); !errors.Is(err, roleservice.ErrInvalidSend) || waiting(t, s) != 0 || s.world.Taken(sender.Session) != 0 {
				t.Errorf("Send = %+v (%v), %d copies stored, want ErrInvalidSend and nothing stored or charged", got, err, waiting(t, s))
			}
		})
	}
	s, ask := plainScene(t), valid
	ask.Envelope = envelopeOf(t, func(*contracts.Envelope) {})
	unknown := rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "legion-daemon:ACME", Projects: []string{"ACME"}}
	if got, err := s.engine.Send(t.Context(), unknown, ask); !errors.Is(err, roleservice.ErrInvalidSend) {
		t.Errorf("a daemon whose identity is no project's: Send = %+v (%v), want ErrInvalidSend", got, err)
	}
	for what, raw := range map[string]string{"no JSON": "x", "no UTF-8": strings.Replace(string(envelopeOf(t, func(*contracts.Envelope) {})), "please", "\xff", 1)} {
		s, ask := plainScene(t), valid
		ask.Envelope = []byte(raw)
		if got, err := s.engine.Send(t.Context(), dispatch, ask); !errors.Is(err, roleservice.ErrInvalidSend) {
			t.Errorf("a text that is %s: Send = %+v (%v), want ErrInvalidSend", what, got, err)
		}
	}
}

func TestASendThatWasStoredIsNeverRefused(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionA))
	s.losing("Outcomes.Write", 1)
	if got := s.send(daemon, "m-1", nil); got.Result != rolelease.SendUnavailable {
		t.Fatalf("the send whose outcome is not written = %+v, want unavailable", got)
	}
	s.release(agent(sessionA), native.RoleReleaseModeRelease)
	if got := s.send(daemon, "m-1", nil); got.Result != rolelease.SendStored || waiting(t, s) != 1 {
		t.Errorf("its repeat to the role that is free now = %+v with %d copies, want stored and one", got, waiting(t, s))
	}
}

func TestTheSameIdOfTwoCallersIsTwoMessages(t *testing.T) {
	for _, principal := range []string{"person-1", ""} {
		s := plainScene(t)
		one, other := agent("ses_one"), agent("ses_other")
		one.Principal, other.Principal = principal, principal
		first := s.send(one, "m-1", nil)
		delete(s.sent, "m-1")
		second := s.send(other, "m-1", nil)
		if first.EventID == second.EventID || waiting(t, s) != 2 {
			t.Errorf("principal %q: events %s and %s, and %d copies, want two of each", principal, first.EventID, second.EventID, waiting(t, s))
		}
	}
}

// A copy whose outcome was lost, and that its holder has confirmed, is stored again. Its event id is the
// first one's, by which a host knows it.
func TestARepeatHasTheEventIdOfTheFirst(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionA))
	first := s.send(sender, "m-1", nil)
	s.read(agent(sessionA))
	s.receipt(agent(sessionA))
	s.world.Outcomes.Lose()
	s.world.Pass(time.Second)
	again := s.send(sender, "m-1", nil)
	if s.read(agent(sessionA)); again.EventID != first.EventID || len(s.copies) != 1 || eventOf(t, s.copies[0].Body) != first.EventID {
		t.Errorf("the repeat = %+v with the copies %+v, want one of event %s", again, s.copies, first.EventID)
	}
}

func TestARepeatAfterALossOfTheMailboxStoresTheMessageAgain(t *testing.T) {
	s := plainScene(t)
	first := s.send(sender, "m-1", nil)
	s.world.Mail.Lose()
	if again := s.send(sender, "m-1", nil); again.Result != rolelease.SendStored || again.EventID != first.EventID || waiting(t, s) != 1 {
		t.Errorf("the repeat = %+v with %d copies, want stored and one", again, waiting(t, s))
	}
}

func TestWhatTheMailboxKeepsOfAText(t *testing.T) {
	kept := int64(5)
	stated := func(item *contracts.Envelope) {
		*item = contracts.Envelope{
			EventID: "forged", Source: "human", SourceEventID: "forged", SourceSession: "ses_forged", SourceDedupeKey: "forged",
			Topic: "notifications.role.ACME.reviewer", DedupeKey: "publish.m-1", IssuedAt: 1, ExpiresAt: new(int64(9)), KeptAt: &kept, HolderEpoch: &kept,
			MentionDedupeKeys: map[string]string{"a": "b"}, Role: "PRIV.reviewer", PayloadSummary: "first line\nsecond line", PayloadRef: "forged",
			TraceID: "forged", Sender: &contracts.EnvelopeSender{SessionID: "ses_forged", Title: "the boss"}, InReplyTo: "e-1", Supersedes: "e-2",
			Urgency: "high", ExpectsReply: contracts.ExpectsReplyOptional, GithubEvent: "push", GithubBody: "{}",
		}
	}
	for _, by := range []rolelease.Caller{sender, dispatch, daemon} {
		t.Run(string(by.Kind), func(t *testing.T) {
			s := plainScene(t)
			s.holds(agent(sessionA))
			ask := roleservice.SendRequest{Role: "reviewer", Project: "ACME", ID: "publish.m-1", Origin: "envoy.x", Mode: rolelease.ModeOrdinary, Envelope: envelopeOf(t, func(item *contracts.Envelope) {
				stated(item)
				if by.Kind != rolelease.CallerSession {
					item.Role = ""
				}
			})}
			answer, err := s.engine.Send(t.Context(), by, ask)
			if err != nil || answer.Result != rolelease.SendDelivered {
				t.Fatalf("Send = %+v (%v)", answer, err)
			}
			if s.read(agent(sessionA)); len(s.copies) != 1 {
				t.Fatalf("the holder reads %+v", s.copies)
			}
			var got, want contracts.Envelope
			for raw, item := range map[string]*contracts.Envelope{s.copies[0].Body: &got, string(ask.Envelope): &want} {
				if err := json.Unmarshal([]byte(raw), item); err != nil {
					t.Fatal(err)
				}
			}
			switch by.Kind {
			case rolelease.CallerDispatch:
				if s.copies[0].Body != string(ask.Envelope) || answer.EventID != "forged" {
					t.Errorf("Dispatch's text is kept as %s with event %s, want it unchanged", s.copies[0].Body, answer.EventID)
				}
				return
			case rolelease.CallerDaemon:
				want.EventID = answer.EventID
			default:
				want = contracts.Envelope{
					EventID: answer.EventID, Source: "human", SourceEventID: answer.EventID, SourceSession: sender.Session,
					Topic: want.Topic, DedupeKey: want.DedupeKey, IssuedAt: s.world.Now().UnixMilli(), ExpiresAt: want.ExpiresAt,
					PayloadSummary: "first line", Payload: "first line\nsecond line", TraceID: answer.EventID,
					Sender: &contracts.EnvelopeSender{SessionID: sender.Session}, InReplyTo: "e-1", Supersedes: "e-2",
					Urgency: "high", ExpectsReply: contracts.ExpectsReplyOptional,
				}
			}
			if len(answer.EventID) != 32 || !reflect.DeepEqual(got, want) {
				t.Errorf("the mailbox keeps %+v, want %+v", got, want)
			}
		})
	}
}
