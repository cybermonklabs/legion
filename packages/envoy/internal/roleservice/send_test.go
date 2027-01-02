package roleservice_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestAStoredMessageThatNobodyMaySeeRaisesItsAlarmAtOnce(t *testing.T) {
	const series = "envoy_role_service_unplaced_messages_total"
	s := newPassScene(t)
	const nobodys = `{"id":1,"type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"body":"a private word"}}`
	sends := func(engine *roleservice.Engine, id, payload, want string) {
		t.Helper()
		answer, err := engine.Send(t.Context(), dispatch, roleservice.SendRequest{
			Role: "reviewer", Project: "ACME", ID: id, Origin: "envoy.roles.v1.send.dispatch.x", Mode: rolelease.ModeOrdinary,
			Envelope: envelopeOf(t, func(item *contracts.Envelope) {
				item.Source, item.SourceSession, item.EventID, item.Payload = "dispatch", "ses_of_dispatch", "event-of-"+id, payload
			}),
		})
		if err != nil || answer.Result != want {
			t.Fatalf("Send = %+v (%v), want %s", answer, err, want)
		}
	}
	sends(s.engine, "placed", eventOn("ACME-4", "comment.created", `{}`), rolelease.SendStored)
	full := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Mail.Put" {
			return errors.New("the stream is full")
		}
		return do()
	}))
	sends(full, "unplaced", nobodys, rolelease.SendUnavailable)
	s.wants(series, 0)
	for range 2 {
		sends(s.engine, "unplaced", nobodys, rolelease.SendStored)
	}
	s.wants(series, 1)
	for _, word := range []string{"role=ACME.reviewer", "event_id=event-of-unplaced", "caller=ses_of_dispatch"} {
		if n := strings.Count(s.log.String(), word); n != 1 {
			t.Errorf("the log has %q %d times, want once:\n%s", word, n, &s.log)
		}
	}
	for _, text := range []string{"private word", "please look"} {
		if strings.Contains(s.log.String(), text) {
			t.Errorf("the log shows the text of the message:\n%s", &s.log)
		}
	}
}

func plainScene(t *testing.T) *scene { return newScene(t, t.Name()) }

func waiting(_ *testing.T, s *scene) int { return len(s.world.Mail.Stored()) }

func TestASendThatItsListenerMayNotPassOnCostsTheSenderNothing(t *testing.T) {
	s, through := plainScene(t), sender
	through.Ceiling = rolelease.Visibility{Known: true, Projects: []string{"CORE"}}
	s.world.Exhaust(7 * time.Second)
	if got := s.send(through, "m-1", nil); got.Result != rolelease.SendRefused || got.Reason != rolelease.SendNotInProject {
		t.Errorf("Send = %+v, want it refused for its project", got)
	}
	if stored, charged := waiting(t, s), s.world.Taken(sender.Session); stored != 0 || charged != 0 {
		t.Errorf("%d copies stored and %d sends charged, want none", stored, charged)
	}
}

func TestWhatASendIsAnswered(t *testing.T) {
	large := func(ask *roleservice.SendRequest) {
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Payload = strings.Repeat("x", 1<<20) })
	}
	payload := func(text string) func(ask *roleservice.SendRequest) {
		return func(ask *roleservice.SendRequest) {
			ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Payload = text })
		}
	}
	heldTaking := func(modes ...string) func(s *scene) {
		return func(s *scene) {
			s.holds(agent(sessionA))
			s.world.SeenTaking(sessionA, "p", modes...)
		}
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
		{"a send of Dispatch is not charged", dispatch, nil, nil, "stored", "", 0, 1, 0},
		{"a session at its limit stores nothing", sender, func(s *scene) { s.world.Exhaust(7 * time.Second) }, nil, "unavailable", "sender_rate_limited", 7000, 0, 0},
		{"a wait of less than a millisecond is one", sender, func(s *scene) { s.world.Exhaust(time.Microsecond) }, nil, "unavailable", "sender_rate_limited", 1, 0, 0},
		{"a message that fits into no page", sender, nil, large, "refused", "too_large", 0, 0, 1},
		{"a send that needs an agent that runs", sender, nil,
			func(ask *roleservice.SendRequest) { ask.Mode = rolelease.ModeConnectedOnly }, "refused", "session_stopped", 0, 0, 1},
		{"a delivery mode that the holder does not take", sender, heldTaking("aside"), payload(`{"delivery":{"mode":"steer"}}`), "refused", "forbidden_mode", 0, 0, 1},
		{"a delivery mode that cannot be read", sender, heldTaking("aside"), payload(`{"delivery":{"mode":7}}`), "refused", "forbidden_mode", 0, 0, 1},
		{"a sender outside the role's project", rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-3", Session: "ses_out"},
			func(s *scene) { s.world.Private("ACME", rolelease.No) }, nil, "refused", "topic_not_in_project", 0, 0, 0},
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

func TestAnAnswerOfTheServerIsNeverTheCopyOfASend(t *testing.T) {
	for _, mode := range []string{rolelease.ModeOrdinary, rolelease.ModeConnectedOnly} {
		s := plainScene(t)
		ask := func(ask *roleservice.SendRequest) { ask.Mode = mode }
		role := rolelease.Role{Project: "ACME", Name: "reviewer"}
		from := rolelease.Sender{Kind: rolelease.CallerSession, Session: sender.Session}
		s.world.Mail.Aim(role.Mailbox() + "." + rolelease.CopyID(from, "m-1", role))
		if got := s.send(sender, "m-1", ask); got.Result != rolelease.SendUnavailable {
			t.Errorf("a send in the mode %s whose copy is not there = %+v, want unavailable", mode, got)
		}
		if err := s.engine.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{rolelease.ModeOrdinary: rolelease.SendStored, rolelease.ModeConnectedOnly: rolelease.SendRefused}[mode]
		if got := s.send(sender, "m-1", ask); got.Result != want {
			t.Errorf("the same send after the pass = %+v, want %s", got, want)
		}
		a := agent(sessionA)
		s.holds(a)
		if s.read(a); len(s.copies) != map[string]int{rolelease.SendStored: 1}[want] {
			t.Errorf("a send that heard %s left %+v", want, s.copies)
		}
	}
}

func TestASendThatCanNeverBeTakenIsAnError(t *testing.T) {
	valid := roleservice.SendRequest{Role: "reviewer", Project: "ACME", ID: "m-1", Origin: "envoy.x", Mode: rolelease.ModeOrdinary}
	for what, change := range map[string]func(*roleservice.SendRequest, *contracts.Envelope){
		"no role":                       func(ask *roleservice.SendRequest, _ *contracts.Envelope) { ask.Role = "No Role" },
		"no id":                         func(ask *roleservice.SendRequest, _ *contracts.Envelope) { ask.ID = "" },
		"a key of a forwarded message":  func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.DedupeKey = "envoy.role.forward.x" },
		"a key of a message taken over": func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.DedupeKey = "agent.takeover.x" },
		"no text":                       func(_ *roleservice.SendRequest, item *contracts.Envelope) { item.PayloadSummary = " \n" },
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
	for what, raw := range map[string]string{"no envelope": "{}", "no UTF-8": strings.Replace(string(envelopeOf(t, func(*contracts.Envelope) {})), "please", "\xff", 1)} {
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
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), refuses("Outcomes.Write")))
	if got := s.send(daemon, "m-1", nil); got.Result != rolelease.SendUnavailable {
		t.Fatalf("the send whose outcome is not written = %+v, want unavailable", got)
	}
	s.engine = s.world.Engine()
	s.release(agent(sessionA), native.RoleReleaseModeRelease)
	if got := s.send(daemon, "m-1", nil); got.Result != rolelease.SendStored || waiting(t, s) != 1 {
		t.Errorf("its repeat to the role that is free now = %+v with %d copies, want stored and one", got, waiting(t, s))
	}
}

// A sender that hears the plain word may send its message again under a new id, so nothing may be stored then.
func TestASendThatFailsSaysWhetherItsMessageCanBeStored(t *testing.T) {
	for what, before := range map[string]func(*scene){
		"to a role that nobody holds": func(*scene) {},
		"to a role that is held":      func(s *scene) { s.holds(agent(sessionA)) },
	} {
		t.Run(what, func(t *testing.T) {
			whole := plainScene(t)
			before(whole)
			calls := whole.world.Break(-1, "")
			whole.engine = whole.world.EngineOn(calls.Stores())
			whole.send(sender, "m-1", nil)
			made := calls.Calls()
			put := slices.IndexFunc(made, func(call storetest.Call) bool { return call.Name == "Mail.Put" })
			heard := map[string]int{}
			for nth, call := range made {
				for _, fault := range storetest.FaultsOf(call) {
					s := newScene(t, fmt.Sprintf("%s %s, %s", call.Name, call.Key, fault))
					before(s)
					s.breaks(nth, fault)
					first := s.send(sender, "m-1", nil)
					if s.dead() || first.Result != rolelease.SendUnavailable {
						continue
					}
					want, stored := native.RoleUnavailableMaybeStored, waiting(t, s)
					if nth < put || nth == put && fault == storetest.Refused {
						want = ""
					}
					if heard[want]++; first.Reason != want || want == "" && stored != 0 {
						s.fails("the send hears the reason %q with %d copies stored, want %q", first.Reason, stored, want)
					}
					if again := s.send(sender, "m-1", nil); again.EventID == "" || waiting(t, s) != 1 {
						s.fails("the same send again = %+v with %d copies, want it taken and one", again, waiting(t, s))
					}
				}
			}
			if put < 1 || heard[""] == 0 || heard[native.RoleUnavailableMaybeStored] == 0 {
				t.Errorf("the calls %v made the send unavailable %v times, want each word of the two", made, heard)
			}
		})
	}
}

func TestASendThatFailsAfterItsFirstTryCanBeStored(t *testing.T) {
	no := errors.New("the store does not answer")
	for what, row := range map[string]struct {
		change func(call string, nth int, do func() error) error
		reason string
		stored int
	}{
		"another write of its outcome comes first each time": {func(call string, _ int, do func() error) error {
			if call == "Outcomes.Write" {
				return nil
			}
			return do()
		}, native.RoleUnavailableMaybeStored, 1},
		"the second try cannot read the outcome": {func(call string, nth int, do func() error) error {
			switch {
			case call == "Outcomes.Write":
				return nil
			case call == "Outcomes.Read" && nth == 2:
				return no
			}
			return do()
		}, native.RoleUnavailableMaybeStored, 1},
		"the store is full at the second try, and the first copy has ended": {func(call string, nth int, do func() error) error {
			switch {
			case call == "Outcomes.Write":
				return nil
			case call == "Mail.Put" && nth == 2:
				return rolemailbox.ErrFull
			}
			return do()
		}, native.RoleUnavailableMaybeStored, 1},
		"the store is full at the first try": {func(call string, _ int, do func() error) error {
			if call == "Mail.Put" {
				return rolemailbox.ErrFull
			}
			return do()
		}, "", 0},
	} {
		s, made := plainScene(t), map[string]int{}
		s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
			made[call.Name]++
			return row.change(call.Name, made[call.Name], do)
		}))
		if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendUnavailable || got.Reason != row.reason || waiting(t, s) != row.stored {
			t.Errorf("%s: the send = %+v with %d copies, want it unavailable for %q with %d", what, got, waiting(t, s), row.reason, row.stored)
		}
		s.engine = s.world.Engine()
		if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendStored || waiting(t, s) != 1 {
			t.Errorf("%s: the same send again = %+v with %d copies, want stored and one", what, got, waiting(t, s))
		}
	}
}

func TestASendLooksForItsMessageWhereTheStoreDidNotConfirmIt(t *testing.T) {
	no := fmt.Errorf("%w: no answer", rolemailbox.ErrTryAgain)
	lands := func(do func() error) error { return errors.Join(no, do()) }
	fails := func(func() error) error { return no }
	type answers map[string]func(do func() error) error
	for what, row := range map[string]struct {
		calls  answers
		result string
		stored int
	}{
		"the message was stored":                       {answers{"Mail.Put 1": lands}, rolelease.SendStored, 1},
		"the message was not stored":                   {answers{"Mail.Put 1": fails}, rolelease.SendStored, 1},
		"three tries get no answer":                    {answers{"Mail.Put 1": fails, "Mail.Put 2": fails, "Mail.Put 3": fails}, rolelease.SendStored, 1},
		"the search gets no answer, and it was stored": {answers{"Mail.Put 1": lands, "Mail.Read 1": fails}, rolelease.SendUnavailable, 1},
		"the search gets no answer, and it was not":    {answers{"Mail.Put 1": fails, "Mail.Read 1": fails}, rolelease.SendUnavailable, 0},
		"the store is full at the next try":            {answers{"Mail.Put 1": fails, "Mail.Put 2": func(func() error) error { return rolemailbox.ErrFull }}, rolelease.SendUnavailable, 0},
		"the next try cannot read the outcome":         {answers{"Mail.Put 1": fails, "Outcomes.Read 2": fails}, rolelease.SendUnavailable, 0},
	} {
		t.Run(what, func(t *testing.T) {
			s, made := plainScene(t), map[string]int{}
			s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
				made[call.Name]++
				if answer := row.calls[fmt.Sprintf("%s %d", call.Name, made[call.Name])]; answer != nil {
					return answer(do)
				}
				return do()
			}))
			reason := ""
			if row.result == rolelease.SendUnavailable {
				reason = native.RoleUnavailableMaybeStored
			}
			if got := s.send(sender, "m-1", nil); got.Result != row.result || got.Reason != reason || waiting(t, s) != row.stored {
				t.Errorf("the send = %+v with %d copies, want %s for the reason %q with %d", got, waiting(t, s), row.result, reason, row.stored)
			}
			s.engine = s.world.Engine()
			if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendStored || waiting(t, s) != 1 {
				t.Errorf("the same send again = %+v with %d copies, want stored and one", got, waiting(t, s))
			}
		})
	}
}

// Only a holder that runs gets a daemon's message, and it stops while the service looks for the message. The first put can
// still land, and a daemon that hears a refusal may send the message again under another id.
func TestASendIsNotRefusedAfterATryThatGotNoAnswer(t *testing.T) {
	s, puts := plainScene(t), 0
	s.holds(agent(sessionA))
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name != "Mail.Put" {
			return do()
		}
		puts++
		s.world.Gone(sessionA, "p")
		return rolemailbox.ErrTryAgain
	}))
	if got := s.send(daemon, "m-1", nil); got.Result != rolelease.SendUnavailable || got.Reason != native.RoleUnavailableMaybeStored || puts != 1 {
		t.Errorf("the send = %+v after %d puts, want it unavailable for %q after one", got, puts, native.RoleUnavailableMaybeStored)
	}
}

func TestASendIsNotLeftToAListenerAfterATryThatGotNoAnswer(t *testing.T) {
	passed, changed := roleservice.PassedOn(t.Context())
	for from, ctx := range map[string]context.Context{"its sender": t.Context(), "a listener": passed} {
		t.Run("from "+from, func(t *testing.T) {
			s, puts := plainScene(t), 0
			s.holds(agent(sessionA))
			s.numbered(roleservice.SideService, 0, served)
			s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
				if call.Name != "Mail.Put" {
					return do()
				}
				puts++
				s.leaves()
				s.numbered(roleservice.SideListener, 0, served+2)
				return rolemailbox.ErrTryAgain
			}))
			got := s.with(ctx).send(daemon, "m-1", nil)
			if got.Result != rolelease.SendUnavailable || got.Reason != native.RoleUnavailableMaybeStored || puts != 1 {
				t.Errorf("the send = %+v after %d puts, want it unavailable for %q after one", got, puts, native.RoleUnavailableMaybeStored)
			}
			if _, yes := changed(); yes {
				t.Error("the listener hears that the side has changed, and takes the send for one that stored nothing")
			}
		})
	}
}

func TestASendLooksForItsMessageOnlyWhileItsCallerWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := stopScene(t, nil, func(ctx context.Context, call storetest.Call, do func() error) error {
			if call.Name != "Mail.Put" && call.Name != "Mail.Read" {
				return do()
			}
			wait, end := context.WithTimeout(ctx, 3*time.Second)
			defer end()
			<-wait.Done()
			return rolemailbox.ErrTryAgain
		})
		began := time.Now()
		if got, took := s.send(sender, "m-2", nil), time.Since(began); got.Reason != native.RoleUnavailableMaybeStored || took != roleservice.StopWait {
			t.Errorf("the send = %+v after %v, want %q after %v", got, took, native.RoleUnavailableMaybeStored, roleservice.StopWait)
		}
	})
}

func TestASendWhoseMessageIsStoredSaysSoWhenItsHolderIsUnknown(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionA))
	s.engine = s.once("Outcomes.Write", func(func() error) error {
		s.world.LosePresence()
		return nil
	})
	if got := s.send(daemon, "m-1", nil); got.Result != rolelease.SendUnavailable || got.Reason != native.RoleUnavailableMaybeStored || waiting(t, s) != 1 {
		t.Errorf("the send = %+v with %d copies, want it unavailable for %q with one", got, waiting(t, s), native.RoleUnavailableMaybeStored)
	}
}

func (s *scene) once(calls string, then func(do func() error) error) *roleservice.Engine {
	left := strings.Fields(calls)
	return s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		at := slices.Index(left, call.Name)
		if at < 0 {
			return do()
		}
		left = slices.Delete(left, at, at+1)
		return then(do)
	}))
}

func inOtherWords(ask *roleservice.SendRequest) {
	ask.Envelope = bytes.ReplaceAll(ask.Envelope, []byte("the text of"), []byte("other words of"))
}

// The first try finds no holder, and its refusal lands between the second one's store and its outcome.
func TestARefusedTryHidesNoMessageThatAnotherTryStored(t *testing.T) {
	for what, change := range map[string]func(*roleservice.SendRequest){"in the same words": nil, "in other words": inOtherWords} {
		t.Run(what, func(t *testing.T) { refusedTryHidesNoMessage(t, change) })
	}
}

func refusedTryHidesNoMessage(t *testing.T, ofTheFirst func(*roleservice.SendRequest)) {
	s := plainScene(t)
	var second rolelease.SendAnswer
	s.engine = s.once("Outcomes.Write", func(refusal func() error) error {
		var landed error
		s.holds(agent(sessionA))
		s.engine = s.once("Outcomes.Write", func(outcome func() error) error { landed = refusal(); return outcome() })
		second = s.send(daemon, "m-1", nil)
		delete(s.sent, "m-1")
		return landed
	})
	first := s.send(daemon, "m-1", ofTheFirst)
	delete(s.sent, "m-1")
	third := s.send(daemon, "m-1", nil)
	if first.Result != rolelease.SendRefused || second.Result != rolelease.SendDelivered || third.Result != rolelease.SendDelivered || waiting(t, s) != 1 {
		t.Errorf("the two tries hear %+v and %+v, and the next one %+v, with %d copies; want one refused, two delivered, and one copy", first, second, third, waiting(t, s))
	}
}

func TestOtherWordsUnderAnIdAreAnotherMessage(t *testing.T) {
	a := agent(sessionA)
	noOutcome := func(s *scene) {
		s.engine = s.once("Outcomes.Write", func(func() error) error { return errors.New("the process stops") })
	}
	for _, row := range []struct {
		what          string
		before, after func(s *scene)
		left          int
	}{
		{"while the first one waits", nil, func(*scene) {}, 1},
		{"after its holder has read it", nil, func(s *scene) { s.read(a); s.receipt(a) }, 0},
		{"after its holder refused it", nil, func(s *scene) { s.read(a); s.refuse(a) }, 0},
		{"while the first one waits without an outcome", noOutcome, func(*scene) {}, 1},
		{"after the first one was read without an outcome, and refused", noOutcome, func(s *scene) { s.read(a); s.refuse(a) }, 0},
	} {
		for _, by := range []rolelease.Caller{sender, daemon, dispatch} {
			t.Run(row.what+", of a "+string(by.Kind), func(t *testing.T) {
				s := plainScene(t)
				s.holds(a)
				if row.before != nil {
					row.before(s)
				}
				first := s.send(by, "m-1", nil)
				s.engine = s.world.Engine()
				row.after(s)
				s.sent = map[string]sent{}
				other := s.send(by, "m-1", inOtherWords)
				taken := other.Result == rolelease.SendRefused && other.Reason == rolelease.SendKeyTaken && other.EventID == "" && other.Holder == nil
				if taken != (by.Kind != rolelease.CallerDispatch) || waiting(t, s) != row.left {
					t.Errorf("other words = %+v with %d copies, want %d, and key_taken except for Dispatch", other, waiting(t, s), row.left)
				}
				s.sent = map[string]sent{}
				if again := s.send(by, "m-1", nil); again.Result == rolelease.SendRefused || waiting(t, s) != row.left ||
					first.EventID != "" && again.Result != rolelease.SendEnded && again.EventID != first.EventID {
					t.Errorf("the first words again = %+v with %d copies, want what became of %+v, and %d", again, waiting(t, s), first, row.left)
				}
			})
		}
	}
}

func TestARepeatOfDispatchHearsTheEventIdOfTheStoredMessage(t *testing.T) {
	a := agent(sessionA)
	lost := errors.New("no answer")
	after := func(do func() error) error { return errors.Join(do(), lost) }
	before := func(func() error) error { return lost }
	for _, row := range []struct {
		what   string
		broken string
		how    func(do func() error) error
		then   func(s *scene)
		first  string
	}{
		{"which waits", "", nil, func(*scene) {}, rolelease.SendDelivered},
		{"whose store got no answer, and which was found there", "Mail.Put", after, func(*scene) {}, rolelease.SendDelivered},
		{"whose store got no answer, and neither did the look for it", "Mail.Put Mail.Read", after, func(*scene) {}, rolelease.SendUnavailable},
		{"whose outcome was not written", "Outcomes.Write", before, func(*scene) {}, rolelease.SendUnavailable},
		{"whose outcome was written without an answer", "Outcomes.Write", after, func(*scene) {}, rolelease.SendUnavailable},
		{"which its holder has confirmed", "", nil, func(s *scene) { s.receipt(a) }, rolelease.SendDelivered},
		{"whose outcome got no answer, and which its holder has confirmed", "Outcomes.Write", after, func(s *scene) { s.receipt(a) }, rolelease.SendUnavailable},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			s.holds(a)
			if row.broken != "" {
				s.engine = s.once(row.broken, row.how)
			}
			first := s.send(dispatch, "m-1", nil)
			s.engine = s.world.Engine()
			s.read(a)
			if len(s.copies) != 1 {
				t.Fatalf("the holder reads %d copies after %+v, want one", len(s.copies), first)
			}
			stored := eventOf(t, s.copies[0].Body)
			if first.Result != row.first || first.EventID != "" && first.EventID != stored {
				t.Errorf("the first try hears %+v, want %s and the event %s", first, row.first, stored)
			}
			row.then(s)
			for range 2 {
				if again := s.send(dispatch, "m-1", nil); again.Result != rolelease.SendDelivered || again.EventID != stored {
					t.Errorf("a repeat hears %+v, want delivered and the event %s", again, stored)
				}
			}
		})
	}
}

func TestTheNoticeOfAnEndNamesTheEventThatEachTryOfDispatchHeard(t *testing.T) {
	a, s := agent(sessionA), plainScene(t)
	s.holds(a)
	s.engine = s.once("Outcomes.Write", func(func() error) error { return errors.New("no answer") })
	inAnotherCase := func(ask *roleservice.SendRequest) {
		ask.Envelope = append(bytes.TrimSuffix(ask.Envelope, []byte("}")), `,"EVENT_ID":"another"}`...)
	}
	if lost := s.send(dispatch, "m-1", inAnotherCase); lost.Result != rolelease.SendUnavailable {
		t.Fatalf("the try without an outcome hears %+v, want unavailable", lost)
	}
	first, again := s.send(dispatch, "m-1", nil), s.send(dispatch, "m-1", nil)
	s.read(a)
	s.refuse(a)
	var told bus.KeptCopyExpiry
	if notices := s.world.Notices(); len(notices) != 1 {
		t.Fatalf("%d notices, want one", len(notices))
	} else if err := json.Unmarshal(notices[0].Body, &told); err != nil {
		t.Fatal(err)
	}
	if told.EventID != "event-1-of-m-1" || first.EventID != told.EventID || again.EventID != told.EventID {
		t.Errorf("the notice names the event %q, and the tries heard %q and %q; want that of the first try", told.EventID, first.EventID, again.EventID)
	}
	if ended := s.send(dispatch, "m-1", nil); ended.Result != rolelease.SendEnded || ended.EventID != "" {
		t.Errorf("a repeat after the end hears %+v, want ended and no event", ended)
	}
}

func TestAnotherPayloadUnderTheSameSummaryIsAnotherMessage(t *testing.T) {
	s := plainScene(t)
	saying := func(payload string) func(*roleservice.SendRequest) {
		return func(ask *roleservice.SendRequest) {
			ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Payload = payload })
		}
	}
	if first := s.send(sender, "m-1", saying(`{"n":1}`)); first.Result != rolelease.SendStored {
		t.Fatalf("the first = %+v, want stored", first)
	}
	s.sent = map[string]sent{}
	if other := s.send(sender, "m-1", saying(`{"n":2}`)); other.Reason != rolelease.SendKeyTaken || waiting(t, s) != 1 {
		t.Errorf("another payload = %+v with %d copies, want key_taken and one", other, waiting(t, s))
	}
}

func TestOfTwoTriesInOtherWordsAtOneMomentOneIsStored(t *testing.T) {
	s := plainScene(t)
	var stored rolelease.SendAnswer
	s.engine = s.once("Mail.Put", func(put func() error) error {
		s.engine = s.world.Engine()
		stored = s.send(sender, "m-1", inOtherWords)
		s.sent = map[string]sent{}
		return put()
	})
	late := s.send(sender, "m-1", nil)
	if stored.Result != rolelease.SendStored || late.Result != rolelease.SendRefused || late.Reason != rolelease.SendKeyTaken || waiting(t, s) != 1 {
		t.Errorf("the two tries hear %+v and %+v with %d copies, want stored, key_taken and one", stored, late, waiting(t, s))
	}
	s.sent = map[string]sent{}
	if again := s.send(sender, "m-1", inOtherWords); again.Result != rolelease.SendStored || again.EventID != stored.EventID {
		t.Errorf("the stored words again = %+v, want %+v", again, stored)
	}
}

func TestARepeatLeavesNoCopyOfAMessageThatEnded(t *testing.T) {
	s := plainScene(t)
	a := agent(sessionA)
	s.holds(a)
	s.engine = s.once("Mail.Put", func(put func() error) error {
		s.engine = s.world.Engine()
		if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendDelivered {
			t.Errorf("the other try = %+v, want delivered", got)
		}
		if s.read(a); s.refuse(a).Result != native.RoleEndResultDone {
			t.Error("the holder's refusal is not done")
		}
		return put()
	})
	if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendEnded || got.Reason != rolelease.EndRefused || waiting(t, s) != 0 {
		t.Errorf("the slow try of a message that the holder refused = %+v with %d copies, want ended and none", got, waiting(t, s))
	}
}

// The first text is stored and stops before its outcome. It ends after the second text has looked for an
// outcome and before that one is stored.
func TestTheSecondTextUnderAnIdHearsThatTheIdIsTakenAndReachesNobody(t *testing.T) {
	a := agent(sessionA)
	for _, row := range []struct {
		first   string
		waits   time.Duration
		ends    func(s *scene)
		notices int
	}{
		{"was confirmed", 0, func(s *scene) { s.holds(a); s.read(a); s.receipt(a) }, 0},
		{"was refused", 0, func(s *scene) { s.holds(a); s.read(a); s.refuse(a) }, 1},
		{"expired", 72 * time.Hour, func(s *scene) {
			if err := s.world.Engine().Pass(t.Context()); err != nil {
				t.Error(err)
			}
			s.holds(a)
		}, 1},
	} {
		for what, unanswered := range map[string]bool{"its copy goes at once": false, "its copy stays until a pass": true} {
			t.Run("the first "+row.first+", and "+what, func(t *testing.T) {
				s := plainScene(t)
				s.engine = s.once("Outcomes.Write", func(func() error) error { return errors.New("the process stops") })
				s.send(sender, "m-1", inOtherWords)
				s.sent = map[string]sent{}
				s.world.Pass(row.waits)
				left := 0
				s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
					switch {
					case call.Name == "Mail.Put":
						s.engine = s.world.Engine()
						if row.ends(s); waiting(t, s) != 0 {
							t.Errorf("the end leaves %d copies, want none", waiting(t, s))
						}
					case call.Name == "Mail.End" && unanswered:
						left = 1
						return errors.New("the store does not answer")
					}
					return do()
				}))
				second := s.send(sender, "m-1", nil)
				if second.Result != rolelease.SendRefused || second.Reason != rolelease.SendKeyTaken || waiting(t, s) != left || unanswered != (left == 1) {
					t.Errorf("the second text = %+v with %d copies, want key_taken and %d", second, waiting(t, s), left)
				}
				if s.read(a); len(s.copies) != 0 {
					t.Errorf("the holder gets %+v, want nothing", s.copies)
				}
				if err := s.world.Engine().Pass(t.Context()); err != nil || waiting(t, s) != 0 || len(notices(s)) != row.notices {
					t.Errorf("a pass leaves %d copies and %d notices (%v), want no copy and %d", waiting(t, s), len(notices(s)), err, row.notices)
				}
			})
		}
	}
}

func TestACopyOfAnEndedMessageThatStaysReachesNobody(t *testing.T) {
	s := plainScene(t)
	a := agent(sessionA)
	s.holds(a)
	var unanswered *roleservice.Engine
	unanswered = s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		switch call.Name {
		case "Mail.Put":
			s.engine = s.world.Engine()
			s.send(sender, "m-1", nil)
			if s.read(a); s.refuse(a).Result != native.RoleEndResultDone {
				t.Error("the holder's refusal is not done")
			}
		case "Mail.End":
			return errors.New("the store does not answer")
		}
		return do()
	}))
	s.engine = unanswered
	for range 2 {
		if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendEnded || got.Reason != rolelease.EndRefused {
			t.Errorf("a try of a message that the holder refused = %+v, want ended", got)
		}
		s.engine = unanswered
		if s.read(a); len(s.copies) != 0 || waiting(t, s) != 1 {
			t.Errorf("the holder gets %d of %d copies, want none of one", len(s.copies), waiting(t, s))
		}
	}
	if err := s.world.Engine().Pass(t.Context()); err != nil || waiting(t, s) != 0 || len(notices(s)) != 1 {
		t.Errorf("a pass leaves %d copies and %d notices (%v), want no copy, and the one notice of the refusal", waiting(t, s), len(notices(s)), err)
	}
}

// The first try stores the message and stops before its outcome. The pass ends the message after the repeat has
// looked for an outcome and before it stores.
func TestARepeatLeavesNoCopyOfAMessageThatEndsByItsAge(t *testing.T) {
	s := plainScene(t)
	s.engine = s.once("Outcomes.Write", func(func() error) error { return errors.New("the process stops") })
	if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendUnavailable || waiting(t, s) != 1 {
		t.Fatalf("a try that stops before its outcome = %+v with %d copies, want unavailable and one", got, waiting(t, s))
	}
	s.world.Pass(72 * time.Hour)
	s.engine = s.once("Mail.Put", func(put func() error) error {
		if err := s.world.Engine().Pass(t.Context()); err != nil {
			t.Error(err)
		}
		if n := waiting(t, s); n != 0 {
			t.Errorf("the pass leaves %d copies, want none", n)
		}
		return put()
	})
	if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendEnded || got.Reason != rolelease.EndExpired || waiting(t, s) != 0 {
		t.Errorf("the repeat of a message that ended by its age = %+v with %d copies, want ended and none", got, waiting(t, s))
	}
	if n := len(notices(s)); n != 1 {
		t.Errorf("the sender hears %d times of the end, want once", n)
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

func TestARepeatUnderAnotherSignInIsTheSameMessage(t *testing.T) {
	s := plainScene(t)
	first := s.send(sender, "m-1", nil)
	again := sender
	again.Principal = "person-1 with other projects"
	if second := s.send(again, "m-1", nil); second.EventID != first.EventID || waiting(t, s) != 1 {
		t.Errorf("the repeat = %+v with %d copies, want event %s and one", second, waiting(t, s), first.EventID)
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

func TestARepeatAfterALossOfAnotherRolesMailboxStoresNothing(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	if err := s.world.Mail.End(t.Context(), s.world.Mail.Stored()[0], 1); err != nil {
		t.Fatal(err)
	}
	for _, lost := range []struct {
		role   string
		copies int
	}{{"stopped", 0}, {"reviewer", 1}} {
		s.world.Mail.Lose(rolemailbox.Name(acme(lost.role).Mailbox()))
		if again := s.send(sender, "m-1", nil); again.Result != rolelease.SendStored || waiting(t, s) != lost.copies {
			t.Errorf("the repeat after a loss of the part with %s = %+v with %d copies, want stored and %d", lost.role, again, waiting(t, s), lost.copies)
		}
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
