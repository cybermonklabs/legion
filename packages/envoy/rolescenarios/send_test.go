package rolescenarios

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	daemon   = rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "daemon-acme", Projects: []string{"ACME"}}
	dispatch = rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch", SeesAll: true}
)

func mode(mode string) func(*roleservice.SendRequest) {
	return func(ask *roleservice.SendRequest) { ask.Mode = mode }
}

func knowsStored(ask *roleservice.SendRequest) { ask.KnowsStored = true }

// Each send gets one outcome, and a retry gets the same one, also when the holder went away or came back
// in between. The states follow each other on one role.
func TestEverySendHasOneOutcome(t *testing.T) {
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a")
	stranger := r.agent("ses_stranger", "CORE").by
	r.privateProjects("ACME", "CORE")
	type sends struct {
		id, result, reason string
		by                 rolelease.Caller
		change             func(*roleservice.SendRequest)
		stored             bool
	}
	ordinary := mode(rolelease.ModeOrdinary)
	taken := 0
	for _, state := range []struct {
		what  string
		enter func()
		sends []sends
	}{
		{"nobody has claimed the role", func() {}, []sends{
			{"unclaimed", rolelease.SendStored, "", sender, ordinary, true},
			{"unclaimed", rolelease.SendRefused, rolelease.SendUnclaimed, daemon, ordinary, false},
			{"now or never", rolelease.SendRefused, rolelease.SendSessionStopped, sender, mode(rolelease.ModeConnectedOnly), false},
			{"from outside", rolelease.SendRefused, rolelease.SendNotInProject, stranger, ordinary, false},
			{"no such mode", rolelease.SendRefused, rolelease.SendForbiddenMode, sender, mode("later"), false},
		}},
		{"an agent runs", func() { a.holds() }, []sends{
			{"at work", rolelease.SendDelivered, "", sender, ordinary, true},
			{"at work", rolelease.SendDelivered, "", daemon, ordinary, true},
			{"at work", rolelease.SendDelivered, "", dispatch, ordinary, true},
			{"now", rolelease.SendDelivered, "", sender, mode(rolelease.ModeConnectedOnly), true},
		}},
		{"the agent is away", func() { r.clock.Pass(301 * time.Second) }, []sends{
			{"away", rolelease.SendStored, "", sender, ordinary, true},
			{"away", rolelease.SendRefused, rolelease.SendHolderLapsed, daemon, ordinary, false},
			{"away, now or never", rolelease.SendRefused, rolelease.SendSessionStopped, sender, mode(rolelease.ModeConnectedOnly), false},
		}},
		{"the agent is suspended", func() { rolestoretest.Mark(t, r.admin, "ses_a", "actor-1", 1, 1, []string{"ACME"}) }, []sends{
			{"suspended", rolelease.SendStored, "", sender, ordinary, true},
			{"suspended", rolelease.SendRefused, rolelease.SendHolderLapsed, daemon, ordinary, false},
			{"suspended, and it knows the word", rolelease.SendStored, "", daemon, knowsStored, true},
		}},
	} {
		state.enter()
		for _, s := range state.sends {
			for _, try := range []string{"first", "second"} {
				got := r.send(s.by, reviewer, s.id, s.id, s.change)
				if got.Result != s.result || got.Reason != s.reason || (got.EventID != "") != s.stored {
					t.Errorf("%s: the %s try of %q from a %s hears %+v, want %s %s", state.what, try, s.id, s.by.Kind, got, s.result, s.reason)
				}
			}
			if s.stored {
				taken++
			}
			if n := r.inMailbox(); n != taken {
				t.Fatalf("%s: after %q from a %s the mailbox holds %d copies, want %d", state.what, s.id, s.by.Kind, n, taken)
			}
		}
	}
}

func TestAFullStoreRefusesInTheOpen(t *testing.T) {
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	js, err := r.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	config := rolestoretest.Configs()[rolestore.MailStream]
	info, err := js.StreamInfo(rolestore.MailStream)
	if err != nil {
		t.Fatal(err)
	}
	config = info.Config
	config.MaxMsgs = 2
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatal(err)
	}
	r.sent(sender, "one")
	r.sent(sender, "two")
	ask := func() string {
		got, err := r.engine().Send(testwait.Context(t), sender, r.request(sender, reviewer, "three", "three"))
		if err != nil {
			t.Fatal(err)
		}
		return got.Result
	}
	if got := ask(); got != rolelease.SendUnavailable {
		t.Errorf("a send to a full store hears %s", got)
	}
	if got := a.handles(); len(got) != 2 {
		t.Errorf("the holder of a full mailbox handles %q", got)
	}
	if got := ask(); got != rolelease.SendDelivered {
		t.Errorf("the same send hears %s once there is room", got)
	}
}

// The largest message that a sender gets through is one that its holder can read.
func TestTheLargestMessageCanBeRead(t *testing.T) {
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	fits := func(size int) bool {
		got := r.send(sender, reviewer, "of a size "+strings.Repeat("i", size%7)+string(rune('a'+size%26)), strings.Repeat("x", size))
		if got.Result == rolelease.SendRefused && got.Reason != rolelease.SendTooLarge {
			t.Fatalf("%d bytes hear %+v", size, got)
		}
		return got.Result == rolelease.SendDelivered
	}
	low, high := 1, int(r.admin.MaxPayload())
	if !fits(low) || fits(high) {
		t.Fatal("one byte is refused, or a whole payload of the server is taken")
	}
	for high-low > 1 {
		if middle := (low + high) / 2; fits(middle) {
			low = middle
		} else {
			high = middle
		}
	}
	largest := 0
	for _, c := range a.reads() {
		largest = max(largest, len(textOf(t, c.Body)))
		if got := a.receipt(c); got != native.RoleEndResultDone {
			t.Errorf("its receipt hears %s", got)
		}
	}
	if largest != low {
		t.Errorf("the holder reads at most %d bytes, and %d were accepted", largest, low)
	}
}
