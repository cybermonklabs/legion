package rolescenarios

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

const somebodyElse = "person:hopper@example.com"

func mode(mode string) func(*native.RoleSendRequest) {
	return func(ask *native.RoleSendRequest) { ask.DeliveryMode = mode }
}

// Each send gets one outcome, and a retry gets the same one, also when a holder came or went away in
// between. The states follow each other on one role.
func TestEverySendHasOneOutcome(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a")
	stranger := r.agent("ses_stranger", "CORE").by
	r.privateProjects("ACME", "CORE")
	type sends struct {
		id, result, reason string
		by                 *caller
		change             func(*native.RoleSendRequest)
		stored             bool
	}
	ordinary := mode(rolelease.ModeOrdinary)
	type message struct {
		by *caller
		id string
	}
	taken := map[message]bool{}
	for _, state := range []struct {
		what  string
		enter func()
		sends []sends
	}{
		{"nobody has claimed the role", func() {}, []sends{
			{"unclaimed", rolelease.SendStored, "", sender, ordinary, true},
			{"unclaimed", rolelease.SendRefused, rolelease.SendUnclaimed, r.daemon, ordinary, false},
			{"now or never", rolelease.SendRefused, rolelease.SendSessionStopped, sender, mode(rolelease.ModeConnectedOnly), false},
			{"from outside", rolelease.SendRefused, rolelease.SendNotInProject, stranger, ordinary, false},
		}},
		{"an agent runs", func() { a.holds() }, []sends{
			{"unclaimed", rolelease.SendRefused, rolelease.SendUnclaimed, r.daemon, ordinary, false},
			{"at work", rolelease.SendDelivered, "", sender, ordinary, true},
			{"at work", rolelease.SendDelivered, "", r.daemon, ordinary, true},
			{"at work", rolelease.SendDelivered, "", r.dispatch, ordinary, true},
			{"now", rolelease.SendDelivered, "", sender, mode(rolelease.ModeConnectedOnly), true},
		}},
		{"the agent is away", func() { r.clock.Pass(301 * time.Second) }, []sends{
			{"at work", rolelease.SendDelivered, "", sender, ordinary, true},
			{"away", rolelease.SendStored, "", sender, ordinary, true},
			{"away", rolelease.SendRefused, rolelease.SendHolderLapsed, r.daemon, ordinary, false},
			{"away, now or never", rolelease.SendRefused, rolelease.SendSessionStopped, sender, mode(rolelease.ModeConnectedOnly), false},
		}},
	} {
		state.enter()
		for _, s := range state.sends {
			for _, try := range []string{"first", "second"} {
				text := s.id
				if s.by == r.dispatch {
					text = issueEvent(t, "ACME", s.id)
				}
				got := r.send(s.by, reviewer, s.id, text, s.change)
				if got.Outcome != s.result || got.Reason != s.reason || (got.EventID != "") != s.stored {
					t.Errorf("%s: the %s try of %q from a %s hears %+v, want %s %s", state.what, try, s.id, s.by.kind, got, s.result, s.reason)
				}
			}
			if s.stored {
				taken[message{s.by, s.id}] = true
			}
			if n := r.inMailbox(); n != len(taken) {
				t.Fatalf("%s: after %q from a %s the mailbox holds %d copies, want %d", state.what, s.id, s.by.kind, n, len(taken))
			}
		}
	}
}

// A message can ask in its payload to be given to the agent in one mode. The holder's presence says which modes it
// takes, so the sender hears a refusal at once and nothing waits that the holder would refuse. The states follow
// each other on one role.
func TestAHolderGetsOnlyADeliveryModeThatItTakes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, holder := r.agent("ses_sender").by, r.agent("ses_a")
	const unreadable = "{}"
	payload := func(by *caller, id, mode string) string {
		text := map[string]json.RawMessage{}
		if by == r.dispatch {
			if err := json.Unmarshal([]byte(issueEvent(t, "ACME", id)), &text); err != nil {
				t.Fatal(err)
			}
		}
		switch mode {
		case "":
		case unreadable:
			text["delivery"] = json.RawMessage(unreadable)
		default:
			text["delivery"] = json.RawMessage(`{"mode":"` + mode + `"}`)
		}
		raw, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	takes := func(modes ...string) func() {
		return func() {
			holder.modes = modes
			holder.holds()
		}
	}
	type send struct {
		by             *caller
		id, mode       string
		result, reason string
	}
	stored := 0
	for _, state := range []struct {
		what  string
		enter func()
		sends []send
	}{
		{"nobody holds the role", func() {}, []send{{sender, "early", "steer", rolelease.SendStored, ""}}},
		{"the holder takes one mode", takes("aside"), []send{
			{sender, "from a session", "steer", rolelease.SendRefused, rolelease.SendForbiddenMode},
			{r.daemon, "from a daemon", "steer", rolelease.SendRefused, rolelease.SendForbiddenMode},
			{r.dispatch, "from Dispatch", "steer", rolelease.SendRefused, rolelease.SendForbiddenMode},
			{r.operator, "from an operator", "steer", rolelease.SendRefused, rolelease.SendForbiddenMode},
			{sender, "in no form that anybody can read", unreadable, rolelease.SendRefused, rolelease.SendForbiddenMode},
			{sender, "aside", "aside", rolelease.SendDelivered, ""},
			{sender, "plain", "", rolelease.SendDelivered, ""},
			{r.dispatch, "plain from Dispatch", "", rolelease.SendDelivered, ""},
		}},
		{"the holder takes none", takes(), []send{
			{sender, "to nobody's taste", "aside", rolelease.SendRefused, rolelease.SendForbiddenMode},
			{r.daemon, "plain from a daemon", "", rolelease.SendDelivered, ""},
		}},
		{"nobody knows what the holder takes", holder.beatsUnreadably, []send{{sender, "a guess", "steer", rolelease.SendDelivered, ""}}},
		{"the holder takes it now", takes("aside", "steer"), []send{
			{sender, "steered", "steer", rolelease.SendDelivered, ""},
			{sender, "from a session", "steer", rolelease.SendRefused, rolelease.SendForbiddenMode},
		}},
		{"the holder takes one mode, and is silent", func() {
			takes("aside")()
			r.clock.Pass(301 * time.Second)
		}, []send{
			{sender, "too late", "steer", rolelease.SendRefused, rolelease.SendForbiddenMode},
			{sender, "for later", "aside", rolelease.SendStored, ""},
		}},
	} {
		state.enter()
		for _, s := range state.sends {
			got := r.send(s.by, reviewer, s.id, payload(s.by, s.id, s.mode))
			if got.Outcome != s.result || got.Reason != s.reason {
				t.Errorf("%s: %q hears %+v, want %s %s", state.what, s.id, got, s.result, s.reason)
			}
			if s.result != rolelease.SendRefused {
				stored++
			}
			if n := r.inMailbox(); n != stored {
				t.Fatalf("%s: after %q the mailbox holds %d copies, want %d", state.what, s.id, n, stored)
			}
		}
	}
}

func TestAFullStoreRefusesInTheOpen(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	js, err := r.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	config := rolestoretest.Configs()[native.RoleMailboxStream]
	info, err := js.StreamInfo(native.RoleMailboxStream)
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
		return r.triesToSend(sender, r.request(sender, reviewer, "three", "three")).Outcome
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

// The largest message that a sender gets through is one that its holder can read. A page holds a text as a
// JSON string in another one, so its limit comes first for a text of many quotes, and that of the store
// for any other text.
func TestTheLargestMessageCanBeRead(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	for what, start := range map[string]string{"the page": strings.Repeat(`"`, 2000), "the store": ""} {
		above := ""
		fits := func(size int) bool {
			id, text := fmt.Sprintf("for %s, %d bytes", what, size), start+strings.Repeat("x", size)
			request, err := native.EncodeRoleSendRequest(r.request(sender, reviewer, id, text))
			if err != nil || int64(len(request)) > r.admin.MaxPayload() {
				above = "is in no request"
				return false
			}
			got := r.send(sender, reviewer, id, text)
			above = "hears " + got.Outcome + " " + got.Reason
			return got.Outcome == rolelease.SendDelivered
		}
		low, high := 1, int(r.admin.MaxPayload())
		if !fits(low) || fits(high) {
			t.Fatalf("%s takes no short message, or a whole payload of the server", what)
		}
		for high-low > 1 {
			if middle := (low + high) / 2; fits(middle) {
				low = middle
			} else {
				high = middle
			}
		}
		if fits(high) || above != "hears refused too_large" {
			t.Fatalf("%s takes %d bytes, and one more %s", what, low, above)
		}
		largest := 0
		for _, c := range a.reads() {
			largest = max(largest, len(textOf(t, c.Body)))
			if got := a.receipt(c); got != native.RoleEndResultDone {
				t.Errorf("its receipt hears %s", got)
			}
		}
		if largest != len(start)+low {
			t.Errorf("the holder reads at most %d bytes, and %s took %d", largest, what, len(start)+low)
		}
	}
}
