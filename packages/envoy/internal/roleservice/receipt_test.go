package roleservice_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestWhatAReceiptAndARefusalEnd(t *testing.T) {
	for _, row := range []struct {
		what   string
		change func(s *scene, by *rolelease.Caller, ask *native.RoleReceiptRequest)
		want   string
		stays  bool
	}{
		{"the holder's", func(*scene, *rolelease.Caller, *native.RoleReceiptRequest) {}, "done", false},
		{"one for a copy that the caller may not see", func(s *scene, by *rolelease.Caller, _ *native.RoleReceiptRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.No)
		}, "done", true},
		{"one for a copy that nobody can judge", func(s *scene, by *rolelease.Caller, _ *native.RoleReceiptRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.Unknown)
		}, "unavailable", true},
		{"a former holder's", func(_ *scene, _ *rolelease.Caller, ask *native.RoleReceiptRequest) { ask.HolderEpoch-- }, "superseded", true},
	} {
		for call, do := range map[string]func(s *scene, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer{
			"receipt": func(s *scene, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer {
				return s.engine.Receipt(t.Context(), by, ask)
			},
			"refusal": func(s *scene, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer {
				return s.engine.Refuse(t.Context(), by, native.RoleRefuseRequest{RoleReceiptRequest: ask, Reason: native.DeadLetterReason{Kind: "unreadable"}})
			},
		} {
			t.Run(row.what+", "+call, func(t *testing.T) {
				s := plainScene(t)
				by := agent(sessionA)
				s.holds(by)
				s.send(sender, "m-1", nil)
				s.read(by)
				ask := s.ref(by)
				row.change(s, &by, &ask)
				got := do(s, by, ask)
				if got.Result != row.want || (got.RetryAfterMs != 0) != (row.want == "unavailable") {
					t.Errorf("the %s = %+v, want %s", call, got, row.want)
				}
				if left := waiting(t, s); (left == 1) != row.stays {
					t.Errorf("%d copies are left", left)
				}
				if told := len(notices(s)); (told == 1) != (call == "refusal" && !row.stays) {
					t.Errorf("the sender got %d notices", told)
				}
			})
		}
	}
}

// The holder's pages hide a notice of a delivery in another project once its token names that project no more.
// Only the text of the second one names the project, and not the record of its copy.
func TestAReceiptAndARefusalEndNoCopyThatThePagesHide(t *testing.T) {
	events := map[string]string{
		"role.undelivered": `{"event_id":7,"event_projects":["SECRET"],"role":"reviewer"}`,
		"comment.delivery": `{"target":"role:SECRET.reviewer","state":"stored"}`,
	}
	for _, row := range []struct {
		what   string
		sees   []string
		secret rolelease.Answer
		want   string
		stays  bool
	}{
		{"with the project", []string{"ACME", "SECRET"}, rolelease.No, "done", false},
		{"without it", []string{"ACME"}, rolelease.No, "done", true},
		{"without it, and nobody can say whether it is public", []string{"ACME"}, rolelease.Unknown, "unavailable", true},
		{"without it, and it is public", []string{"ACME"}, rolelease.Yes, "done", false},
	} {
		for call, end := range map[string]func(*scene, rolelease.Caller) native.RoleEndAnswer{"receipt": (*scene).receipt, "refusal": (*scene).refuse} {
			for kind, payload := range events {
				t.Run(row.what+", "+call+" of "+kind, func(t *testing.T) {
					s, by := plainScene(t), agent(sessionA)
					by.Projects = []string{"ACME", "SECRET"}
					s.holds(by)
					s.world.Private("SECRET", rolelease.No)
					s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-1", kind, payload))
					if s.read(by); len(s.copies) != 1 {
						t.Fatalf("the holder reads %+v, want the message", s.copies)
					}
					by.Projects = row.sees
					s.world.Private("SECRET", row.secret)
					if got := end(s, by); got.Result != row.want || (got.RetryAfterMs != 0) != (row.want == "unavailable") {
						t.Errorf("the %s = %+v, want %s", call, got, row.want)
					}
					if left := waiting(t, s); (left == 1) != row.stays {
						t.Errorf("%d copies are left", left)
					}
					if told := len(notices(s)); (told == 1) != (call == "refusal" && !row.stays) {
						t.Errorf("the sender got %d notices", told)
					}
				})
			}
		}
	}
}

// The mail is lost after the holder read a message. A receipt names the id of its copy and its number, and another
// text under the same id would get both of them again in the new mailbox.
func TestAReceiptFromBeforeALossConfirmsNoOtherText(t *testing.T) {
	s, a := plainScene(t), agent(sessionA)
	s.holds(a)
	s.send(sender, "m-1", nil)
	s.read(a)
	s.world.Mail.Lose()
	s.sent = map[string]sent{}
	if other := s.send(sender, "m-1", inOtherWords); other.Result != rolelease.SendRefused || other.Reason != rolelease.SendKeyTaken {
		t.Errorf("another text under the id = %+v, want it refused with key_taken", other)
	}
	if got := s.receipt(a); got.Result != native.RoleEndResultDone {
		t.Errorf("the receipt = %+v, want done", got)
	}
	s.sent = map[string]sent{}
	if again := s.send(sender, "m-1", nil); again.Result != rolelease.SendDelivered || waiting(t, s) != 1 {
		t.Errorf("the message sent again = %+v with %d copies, want it delivered and stored", again, waiting(t, s))
	}
}

func TestALogOfARefusalHoldsNoTextOfTheHolder(t *testing.T) {
	for reason, want := range map[native.DeadLetterReason]string{
		{Kind: "the payload said hello"}:                                          "reason=other",
		{Kind: native.AgentInputRefused, Case: "hello_from_the_payload"}:          "reason=other",
		{Kind: native.AgentInputRefused, Case: native.AgentInputRefusalMalformed}: "reason=" + native.AgentInputRefusalMalformed,
	} {
		s, a, log := plainScene(t), agent(sessionA), &bytes.Buffer{}
		s.holds(a)
		s.send(sender, "m-1", nil)
		s.read(a)
		engine := roleservice.New(s.world.Stores(), roleservice.Options{
			Now: s.world.Now, Logger: slog.New(slog.NewTextHandler(log, nil)), Signals: roleservice.NewSignals(metrics.New()),
		})
		got := engine.Refuse(t.Context(), a, native.RoleRefuseRequest{RoleReceiptRequest: s.ref(a), Reason: reason})
		if got.Result != native.RoleEndResultDone || !strings.Contains(log.String(), want) || strings.Contains(log.String(), "hello") {
			t.Errorf("a refusal for %+v hears %+v, and the log says %s", reason, got, log)
		}
	}
}
