package roleservice_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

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
				return s.engine.Receipt(t.Context(), by, ask, noListener)
			},
			"refusal": func(s *scene, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer {
				return s.engine.Refuse(t.Context(), by, native.RoleRefuseRequest{RoleReceiptRequest: ask, Reason: native.DeadLetterReason{Kind: "unreadable"}}, noListener)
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

// The service gave the copy out, and then its group went to a listener. The service's own lease names nobody any more.
func TestAReceiptAndARefusalWhereAListenerServesGoByTheHolderThatItNames(t *testing.T) {
	type question = native.RoleLeaseReadRequest
	lease := func(session string, later uint64) func(epoch uint64) native.RoleLeaseRead {
		return func(epoch uint64) native.RoleLeaseRead {
			return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch + later, Holder: &native.RoleLeaseHolder{Session: session, ClientInstanceID: "p"}}
		}
	}
	only := func(result native.LeaseResult) func(uint64) native.RoleLeaseRead {
		return func(uint64) native.RoleLeaseRead { return native.RoleLeaseRead{Result: result} }
	}
	same := func(*scene, *rolelease.Caller, *native.RoleReceiptRequest) {}
	for _, row := range []struct {
		what   string
		change func(s *scene, by *rolelease.Caller, ask *native.RoleReceiptRequest)
		says   func(epoch uint64) native.RoleLeaseRead
		want   string
		stays  bool
		asked  int
	}{
		{"the holder's", same, lease(sessionA, 0), "done", false, 1},
		{"a former holder's", same, lease(sessionB, 1), "superseded", true, 1},
		{"one under the epoch of another session", same, lease(sessionB, 0), "superseded", true, 1},
		{"one under an epoch from before", same, lease(sessionA, 1), "superseded", true, 1},
		{"one for a role that nobody holds", same, only(native.LeaseResultNoLease), "claim_again", true, 1},
		{"one that no listener judges", same, only(native.LeaseResultUnavailable), "unavailable", true, 1},
		{"one whose caller may not ask", same, only(native.LeaseResultNotAllowed), "unavailable", true, 1},
		{"one for a copy that is gone", func(_ *scene, _ *rolelease.Caller, ask *native.RoleReceiptRequest) {
			ask.Copy = strings.Repeat("0", 64)
		}, lease(sessionB, 1), "done", true, 0},
		{"one for a copy that the caller may not see", func(s *scene, by *rolelease.Caller, _ *native.RoleReceiptRequest) {
			by.Projects = nil
			s.world.Private("ACME", rolelease.No)
		}, lease(sessionA, 0), "done", true, 0},
	} {
		for call, later := range map[string]time.Duration{"receipt": 0, "refusal": 0, "receipt ten seconds later": 10 * time.Second, "refusal ten seconds later": 10 * time.Second} {
			t.Run(row.what+", "+call, func(t *testing.T) {
				s := plainScene(t)
				s.numbered(roleservice.SideService, 0, served)
				by := agent(sessionA)
				s.holds(by)
				s.send(sender, "m-1", nil)
				s.read(by)
				ask := s.ref(by)
				if got := s.release(by, native.RoleReleaseModeRelease); got.Result != native.RoleEndResultDone {
					t.Fatalf("the release = %+v", got)
				}
				s.leaves()
				s.numbered(roleservice.SideListener, 0, served+2)
				s.world.Pass(later)
				row.change(s, &by, &ask)
				var asked []question
				listener := func(_ context.Context, q question) native.RoleLeaseRead {
					asked = append(asked, q)
					return row.says(ask.HolderEpoch)
				}
				var got native.RoleEndAnswer
				if strings.HasPrefix(call, "receipt") {
					got = s.engine.Receipt(t.Context(), by, ask, listener)
				} else {
					got = s.engine.Refuse(t.Context(), by, native.RoleRefuseRequest{RoleReceiptRequest: ask, Reason: native.DeadLetterReason{Kind: "unreadable"}}, listener)
				}
				if got.Result != row.want || (got.RetryAfterMs != 0) != (row.want == "unavailable") {
					t.Errorf("the %s = %+v, want %s", call, got, row.want)
				}
				if left := waiting(t, s); (left == 1) != row.stays {
					t.Errorf("%d copies are left", left)
				}
				if told := len(notices(s)); (told == 1) != (strings.HasPrefix(call, "refusal") && !row.stays) {
					t.Errorf("the sender got %d notices", told)
				}
				if len(asked) != row.asked || row.asked == 1 && asked[0] != (question{Role: "reviewer", Project: "ACME"}) {
					t.Errorf("a listener was asked %+v, want %d questions", asked, row.asked)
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
		got := engine.Refuse(t.Context(), a, native.RoleRefuseRequest{RoleReceiptRequest: s.ref(a), Reason: reason}, noListener)
		if got.Result != native.RoleEndResultDone || !strings.Contains(log.String(), want) || strings.Contains(log.String(), "hello") {
			t.Errorf("a refusal for %+v hears %+v, and the log says %s", reason, got, log)
		}
	}
}
