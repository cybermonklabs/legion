package rolelease_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func sending(t *testing.T, f rolelease.Facts, from rolelease.Sender, change ...func(*rolelease.SendInput)) rolelease.SendInput {
	in := rolelease.SendInput{
		Facts: f, Copy: copyOf(t, message(from)), Mode: rolelease.ModeOrdinary, Mailbox: "stream-1", Public: private, Words: said("these words"),
		By: rolelease.Caller{Kind: from.Kind, Principal: from.Principal, Session: from.Session, Projects: []string{"ACME"}},
	}
	for _, c := range change {
		c(&in)
	}
	return in
}

func said(summary string) string { return rolelease.WordsOf(architect, summary, "") }

func otherWordsThere(in *rolelease.SendInput) { in.Found, in.There = true, said("other words") }

func connectedOnly(in *rolelease.SendInput) { in.Mode = rolelease.ModeConnectedOnly }

func asks(mode string) func(*rolelease.SendInput) {
	return func(in *rolelease.SendInput) { in.Delivery = rolelease.Delivery{Asked: true, Mode: mode} }
}

func alreadyThere(in *rolelease.SendInput) { in.Found = true }

func TestSendDecisions(t *testing.T) {
	columns := []string{"a session", "a session, connected_only", "a daemon", "an operator without a session", "an unnamed sender"}
	delivered := []string{"delivered", "delivered", "delivered", "delivered", "delivered"}
	nobody := []string{"stored", "session_stopped", "unclaimed", "no_source_session", "no_source_session"}
	lapsed := []string{"stored", "session_stopped", "holder_lapsed", "no_source_session", "no_source_session"}
	unseen := []string{"stored", "wait", "wait", "wait", "wait"}
	lines := map[string][]string{
		"no lease":                                nobody,
		"a lease that only notes a gap":           nobody,
		"released":                                nobody,
		"live":                                    delivered,
		"seen 300 s ago":                          delivered,
		"seen 301 s ago":                          lapsed,
		"seen 2 h ago":                            lapsed,
		"no presence":                             lapsed,
		"no presence, store 300 s old":            unseen,
		"no presence, store 301 s old":            lapsed,
		"presence unread":                         unseen,
		"handed back 299 s ago, live":             delivered,
		"handed back 300 s ago, live":             nobody,
		"claimed 119 s ago, no presence":          unseen,
		"claimed 120 s ago, no presence":          lapsed,
		"claimed 119 s ago, seen 10 min ago":      unseen,
		"claimed 120 s ago, seen 10 min ago":      lapsed,
		"claimed 119 s ago, seen 300 s ago":       delivered,
		"writer away, seen 300 s ago":             delivered,
		"writer away, seen 301 s ago":             unseen,
		"writer away, no presence":                unseen,
		"writer away, no context, seen 301 s ago": lapsed,
		"writer away, no context, no presence":    lapsed,
	}
	table(t, columns, lines, func(t *testing.T, f rolelease.Facts, column, want string) {
		in := map[string]rolelease.SendInput{
			"a session":                     sending(t, f, fromSession),
			"a session, connected_only":     sending(t, f, fromSession, connectedOnly),
			"a daemon":                      sending(t, f, fromDaemon),
			"an operator without a session": sending(t, f, fromOperator),
			"an unnamed sender":             sending(t, f, fromUnnamed),
		}[column]
		d := rolelease.Send(in)
		check := func(d rolelease.SendDecision, result, reason string, store, record bool) {
			t.Helper()
			if d.Answer.Result != result || d.Answer.Reason != reason || d.Store != store || (d.Record != nil) != record {
				t.Errorf("%+v, stores %v, records %+v", d.Answer, d.Store, d.Record)
			}
			if d.Record != nil {
				if !reflect.DeepEqual(d.Record.Answer, d.Answer) || d.Record.Mailbox != "stream-1" || d.Record.Ended != "" {
					t.Errorf("records %+v for %+v", d.Record, d.Answer)
				}
				if _, err := rolelease.EncodeOutcome(*d.Record); err != nil {
					t.Error(err)
				}
			}
		}
		in.Found = true
		again := rolelease.Send(in)
		switch want {
		case "wait":
			check(d, rolelease.SendUnavailable, "", false, false)
			check(again, rolelease.SendUnavailable, "", false, false)
			if d.Answer.RetryAfterMs == 0 {
				t.Error("no wait is given")
			}
		case "delivered", "stored":
			check(d, want, "", true, true)
			check(again, want, "", false, true)
		default:
			check(d, rolelease.SendRefused, want, false, true)
			check(again, rolelease.SendStored, "", false, true)
		}
	})
}

func TestWhatElseDecidesASend(t *testing.T) {
	atWork, away := facts(heldBy(), seen(0)), facts(heldBy(), seen(time.Hour))
	names := func(projects ...string) func(*rolelease.SendInput) {
		return func(in *rolelease.SendInput) { in.Copy.Projects = projects }
	}
	recorded := func(o rolelease.Outcome) func(*rolelease.SendInput) {
		return func(in *rolelease.SendInput) { in.Recorded = &o }
	}
	lost := func(age time.Duration) rolelease.Facts {
		f := facts(leaseless())
		f.LeasesLostAt = ago(age)
		return f
	}
	claimedAgain := facts(heldBy(), seen(0))
	claimedAgain.LeasesLostAt = ago(minute)
	connectedOnly := func(in *rolelease.SendInput) { in.Mode = rolelease.ModeConnectedOnly }
	was := rolelease.SendAnswer{Result: rolelease.SendDelivered, Holder: &rolelease.AnswerHolder{Session: "s0", Process: "p0", State: native.HolderLive, Epoch: 9}}
	confirmed := func(words string) func(*rolelease.SendInput) {
		return recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1", Ended: rolelease.EndConfirmed, Sequence: 3, EndedAt: endedAt, Words: words})
	}
	unclaimed := rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendUnclaimed}
	sighted := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = rolelease.Visibility{} })
	entry := func(asked native.LoginEntry) func(*rolelease.SendInput) {
		return func(in *rolelease.SendInput) { in.Copy.Login, in.Public = asked, everyoneSees }
	}
	for _, row := range []struct {
		what           string
		in             rolelease.SendInput
		result, reason string
		store, record  bool
	}{
		{"it is too large", sending(t, atWork, fromSession, func(in *rolelease.SendInput) { in.TooLarge = true }), "refused", "too_large", false, true},
		{"it is too large, and the holder is away", sending(t, away, fromDaemon, func(in *rolelease.SendInput) { in.TooLarge = true }), "refused", "holder_lapsed", false, true},
		{"no such mode", sending(t, atWork, fromSession, func(in *rolelease.SendInput) { in.Mode = "later" }), "refused", "forbidden_mode", false, true},
		{"the sender does not see the role's project", sending(t, atWork, fromSession, func(in *rolelease.SendInput) { in.By.Projects = nil }), "refused", "topic_not_in_project", false, true},
		{"nobody can say whether it does", sending(t, atWork, fromSession, func(in *rolelease.SendInput) { in.By.Projects, in.Public = nil, nobodyKnows }), "unavailable", "", false, false},
		{"the holder does not see a project that it names", sending(t, atWork, fromSession, names("ACME", "CORE")), "stored", "", true, true},
		{"nobody can say whether the holder sees it", sending(t, atWork, fromSession, names("ACME", "CORE"), func(in *rolelease.SendInput) { in.Public = nobodyKnows }), "stored", "", true, true},
		{"nobody knows what the holder sees", sending(t, facts(sighted, seen(0)), fromSession, names("ACME", "CORE")), "delivered", "", true, true},
		{"it could not be placed", sending(t, atWork, fromSession, func(in *rolelease.SendInput) { in.Copy.Placed = false }), "stored", "", true, true},
		{"the holder's login names one of the projects that it asks for", sending(t, atWork, fromSession, entry("login:ACME,CORE")), "delivered", "", true, true},
		{"the holder's login names none of the projects that it asks for", sending(t, atWork, fromSession, entry("login:CORE")), "stored", "", true, true},
		{"it is for no login", sending(t, atWork, fromSession, entry("login:")), "stored", "", true, true},
		{"nobody knows what the holder's login names", sending(t, facts(sighted, seen(0)), fromSession, entry("login:ACME")), "stored", "", true, true},
		{"it was answered before", sending(t, away, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1"})), "delivered", "", false, false},
		{"it was refused before", sending(t, atWork, fromDaemon, recorded(rolelease.Outcome{Answer: unclaimed, Mailbox: "stream-1"})), "refused", "unclaimed", false, false},
		{"it was answered for a mailbox that is gone", sending(t, away, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-0"})), "stored", "", true, true},
		{"a daemon's, just after the leases were lost", sending(t, lost(300*time.Second-1), fromDaemon), "unavailable", "", false, false},
		{"a daemon's, one live window after that", sending(t, lost(300*time.Second), fromDaemon), "refused", "unclaimed", false, true},
		{"one that needs a running agent, just after the loss", sending(t, lost(minute), fromSession, connectedOnly), "unavailable", "", false, false},
		{"a session's, just after the loss", sending(t, lost(minute), fromSession), "stored", "", true, true},
		{"a daemon's, just after the loss, and the role was claimed again", sending(t, claimedAgain, fromDaemon), "delivered", "", true, true},
		{"it was answered before, in the same words", sending(t, away, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1", Words: said("these words")})), "delivered", "", false, false},
		{"other words were answered under its id", sending(t, away, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1", Words: said("other words")})), "refused", "key_taken", false, false},
		{"a daemon's, and other words were refused under its id", sending(t, atWork, fromDaemon, recorded(rolelease.Outcome{Answer: unclaimed, Mailbox: "stream-1", Words: said("other words")})), "refused", "key_taken", false, false},
		{"other words under its id expired", sending(t, atWork, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1", Ended: rolelease.EndExpired, Sequence: 3, EndedAt: endedAt, Words: said("other words")})), "refused", "key_taken", false, false},
		{"other words under its id were confirmed", sending(t, atWork, fromSession, confirmed(said("other words"))), "refused", "key_taken", false, false},
		{"other words under its id were confirmed, and it was stored after that end", sending(t, atWork, fromSession, alreadyThere, confirmed(said("other words"))), "refused", "key_taken", false, false},
		{"it was confirmed, and other words were stored after that end", sending(t, away, fromSession, otherWordsThere, confirmed(said("these words"))), "delivered", "", false, false},
		{"other words were answered for a mailbox that is gone", sending(t, away, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-0", Words: said("other words")})), "refused", "key_taken", false, false},
		{"other words are there under its id", sending(t, away, fromSession, otherWordsThere), "refused", "key_taken", false, false},
		{"other words are there, and the sender lost the project", sending(t, atWork, fromSession, otherWordsThere, func(in *rolelease.SendInput) { in.By.Projects = nil }), "refused", "topic_not_in_project", false, false},
		{"it is there, and other words were refused under its id", sending(t, atWork, fromDaemon, alreadyThere, recorded(rolelease.Outcome{Answer: unclaimed, Mailbox: "stream-1", Words: said("other words")})), "delivered", "", false, true},
		{"Dispatch's, and other words were answered under its id", sending(t, away, fromDispatch, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1", Words: said("other words")})), "delivered", "", false, false},
		{"it expired", sending(t, atWork, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1", Ended: rolelease.EndExpired, Sequence: 3, EndedAt: endedAt})), "ended", "expired", false, false},
		{"it was answered before, and the sender lost the project", sending(t, atWork, fromSession, recorded(rolelease.Outcome{Answer: was, Mailbox: "stream-1"}), func(in *rolelease.SendInput) { in.By.Projects = nil }), "refused", "topic_not_in_project", false, false},
	} {
		d := rolelease.Send(row.in)
		if d.Answer.Result != row.result || d.Answer.Reason != row.reason || d.Store != row.store || (d.Record != nil) != row.record {
			t.Errorf("%s: %+v, stores %v, records %+v", row.what, d.Answer, d.Store, d.Record)
		}
		if d.Record != nil && (d.Record.Mailbox != "stream-1" || d.Record.Words != said("these words")) {
			t.Errorf("%s: records %+v", row.what, d.Record)
		}
		if row.reason == "topic_not_in_project" && d.Answer.Holder != nil {
			t.Errorf("%s: names %+v", row.what, d.Answer.Holder)
		}
	}
}

func TestAHolderGetsOnlyADeliveryModeThatItTakes(t *testing.T) {
	const minutes = 30 * time.Minute
	for _, row := range []struct {
		what           string
		f              rolelease.Facts
		from           rolelease.Sender
		change         []func(*rolelease.SendInput)
		result, reason string
	}{
		{"it takes the mode", facts(heldBy(), seen(0), takes("aside", "steer")), fromSession, []func(*rolelease.SendInput){asks("steer")}, "delivered", ""},
		{"it takes another", facts(heldBy(), seen(0), takes("aside")), fromSession, []func(*rolelease.SendInput){asks("steer")}, "refused", "forbidden_mode"},
		{"it takes another, and the sender names no session", facts(heldBy(), seen(0), takes("aside")), fromUnnamed, []func(*rolelease.SendInput){asks("steer")}, "refused", "forbidden_mode"},
		{"it takes none", facts(heldBy(), seen(0), takes()), fromDaemon, []func(*rolelease.SendInput){asks("steer")}, "refused", "forbidden_mode"},
		{"the message asks for nothing", facts(heldBy(), seen(0), takes()), fromSession, nil, "delivered", ""},
		{"what it asks for cannot be read", facts(heldBy(), seen(0), takes("steer")), fromSession, []func(*rolelease.SendInput){asks("")}, "refused", "forbidden_mode"},
		{"nobody knows what the holder takes", facts(heldBy(), seen(0)), fromSession, []func(*rolelease.SendInput){asks("steer")}, "delivered", ""},
		{"it is silent, and takes none", facts(heldBy(), seen(minutes), takes()), fromSession, []func(*rolelease.SendInput){asks("steer")}, "refused", "forbidden_mode"},
		{"it is silent, and a daemon asks", facts(heldBy(), seen(minutes), takes()), fromDaemon, []func(*rolelease.SendInput){asks("steer")}, "refused", "holder_lapsed"},
		{"it is silent, and the message needs a running agent", facts(heldBy(), seen(minutes), takes()), fromSession, []func(*rolelease.SendInput){asks("steer"), connectedOnly}, "refused", "session_stopped"},
		{"it handed the role back", facts(released(ago(minute), time.Time{}), seen(0), takes()), fromSession, []func(*rolelease.SendInput){asks("steer")}, "stored", ""},
		{"nobody holds the role", facts(leaseless(), takes()), fromSession, []func(*rolelease.SendInput){asks("steer")}, "stored", ""},
		{"the message is there already", facts(heldBy(), seen(0), takes()), fromSession, []func(*rolelease.SendInput){asks("steer"), alreadyThere}, "stored", ""},
	} {
		d := rolelease.Send(sending(t, row.f, row.from, row.change...))
		if d.Answer.Result != row.result || d.Answer.Reason != row.reason || d.Record == nil {
			t.Errorf("%s: %+v, records %+v", row.what, d.Answer, d.Record)
		}
		if d.Store && row.result == "refused" {
			t.Errorf("%s: a refused message is stored", row.what)
		}
	}
}

// ReadHolder hides no holder from a daemon either.
func TestASendersAnswerNamesAHolderThatItSees(t *testing.T) {
	named := &rolelease.AnswerHolder{Session: "s1", Process: "p1", State: native.HolderUnresponsive, Epoch: oldEpoch}
	elsewhere := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing("CORE") })
	nobodySays := func(in *rolelease.SendInput) { in.Public = nobodyKnows }
	live := &rolelease.AnswerHolder{Session: "s1", Process: "p1", State: native.HolderLive, Epoch: oldEpoch}
	namesNoProject := func(in *rolelease.SendInput) { in.By.Projects, in.Public = nil, everyoneSees }
	onlyAcme := func(in *rolelease.SendInput) {
		in.By.Projects, in.Public = nil, answers(map[string]rolelease.Answer{"ACME": rolelease.Yes, "CORE": rolelease.No})
	}
	before := func(in *rolelease.SendInput) {
		in.Recorded = &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendDelivered, Holder: live}, Mailbox: "stream-1"}
	}
	for _, row := range []struct {
		what string
		in   rolelease.SendInput
		want *rolelease.AnswerHolder
	}{
		{"lapsed", sending(t, facts(heldBy(), seen(time.Hour)), fromDaemon), named},
		{"stopped", sending(t, facts(heldBy(), seen(time.Hour)), fromSession, connectedOnly), named},
		{"lapsed, of another project", sending(t, facts(elsewhere, seen(time.Hour)), fromDaemon), named},
		{"stopped, of another project", sending(t, facts(elsewhere, seen(time.Hour)), fromSession, connectedOnly), nil},
		{"stopped, while nobody can say of its project", sending(t, facts(elsewhere, seen(time.Hour)), fromSession, connectedOnly, nobodySays), nil},
		{"delivered, for an unnamed sender of every public project", sending(t, facts(heldBy(), seen(0)), fromUnnamed, namesNoProject), live},
		{"delivered, for such a sender, by a session of a private project", sending(t, facts(elsewhere, seen(0)), fromUnnamed, onlyAcme), nil},
		{"stored", sending(t, facts(heldBy(), seen(time.Hour)), fromSession), nil},
		{"unclaimed", sending(t, facts(leaseless()), fromDaemon), nil},
		{"lapsed, and stored before", sending(t, facts(heldBy(), seen(time.Hour)), fromDaemon, alreadyThere), nil},
		{"delivered before, to a holder that it sees", sending(t, facts(heldBy(), seen(time.Hour)), fromSession, before), live},
		{"delivered before, to a holder that gave the role back a minute ago", sending(t, facts(heldBy(handedBack(time.Minute)), seen(0)), fromSession, before), live},
		{"delivered before, to a holder that gave the role back six minutes ago", sending(t, facts(heldBy(handedBack(6*time.Minute)), seen(0)), fromSession, before), nil},
		{"delivered before, to a holder that it sees no more", sending(t, facts(elsewhere, seen(0)), fromSession, before), nil},
		{"delivered before, while nobody can say of the holder's project", sending(t, facts(elsewhere, seen(0)), fromSession, before, nobodySays), nil},
		{"delivered before, to a session that holds the role no more", sending(t, facts(leaseless()), fromSession, before), nil},
		{"a daemon's, delivered before to a session of another project", sending(t, facts(elsewhere, seen(0)), fromDaemon, before), live},
	} {
		if d := rolelease.Send(row.in); !reflect.DeepEqual(d.Answer.Holder, row.want) {
			t.Errorf("%s: %+v names %+v", row.what, d.Answer, d.Answer.Holder)
		}
	}
	d := rolelease.Send(sending(t, facts(heldBy(), seen(0)), fromSession))
	if h := d.Answer.Holder; h == nil || h.Session != "s1" || h.State != native.HolderLive || h.Epoch != oldEpoch {
		t.Errorf("delivered names %+v", h)
	}
}

var endedAt = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

func TestOutcomesAreReadWholeOrNotAtAll(t *testing.T) {
	holder := &rolelease.AnswerHolder{Session: "s1", Process: "", State: native.HolderLive, Epoch: 9}
	answer := func(result, reason string, h *rolelease.AnswerHolder) rolelease.SendAnswer {
		return rolelease.SendAnswer{Result: result, Reason: reason, Holder: h}
	}
	stored := answer(rolelease.SendStored, "", nil)
	codec(t, rolelease.EncodeOutcome, rolelease.DecodeOutcome,
		[]rolelease.Outcome{
			{Answer: answer(rolelease.SendDelivered, "", holder), Mailbox: "stream-1"},
			{Answer: stored, Mailbox: "stream-1", Ended: rolelease.EndExpired, Sequence: 3, EndedAt: endedAt},
			{Answer: answer(rolelease.SendDelivered, "", holder), Mailbox: "stream-1", Ended: rolelease.EndConfirmed, Sequence: 4, EndedAt: endedAt},
			{Answer: answer(rolelease.SendRefused, rolelease.SendHolderLapsed, holder), Mailbox: "stream-1"},
		},
		map[string]rolelease.Outcome{
			"nothing":                      {},
			"no mailbox":                   {Answer: stored},
			"what is not known":            {Answer: answer(rolelease.SendUnavailable, "", nil), Mailbox: "stream-1"},
			"a refusal without a reason":   {Answer: answer(rolelease.SendRefused, "", nil), Mailbox: "stream-1"},
			"a reason of another kind":     {Answer: answer(rolelease.SendRefused, "lost", nil), Mailbox: "stream-1"},
			"a reason for no refusal":      {Answer: answer(rolelease.SendStored, rolelease.SendTooLarge, nil), Mailbox: "stream-1"},
			"a refused message that ended": {Answer: answer(rolelease.SendRefused, rolelease.SendTooLarge, nil), Mailbox: "stream-1", Ended: rolelease.EndExpired, Sequence: 3, EndedAt: endedAt},
			"another word for the end":     {Answer: stored, Mailbox: "stream-1", Ended: "lost", Sequence: 3, EndedAt: endedAt},
			"an end of no copy":            {Answer: stored, Mailbox: "stream-1", Ended: rolelease.EndExpired, EndedAt: endedAt},
			"an end at no time":            {Answer: stored, Mailbox: "stream-1", Ended: rolelease.EndExpired, Sequence: 3},
			"a copy without an end":        {Answer: stored, Mailbox: "stream-1", Sequence: 3},
			"a time without an end":        {Answer: stored, Mailbox: "stream-1", EndedAt: endedAt},
			"words that are no digest":     {Answer: stored, Mailbox: "stream-1", Words: "these words"},
			"a refusal with an event id":   {Answer: rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendTooLarge, EventID: "e-1"}, Mailbox: "stream-1"},
			"a taken key":                  {Answer: answer(rolelease.SendRefused, rolelease.SendKeyTaken, nil), Mailbox: "stream-1"},
			"a holder without an epoch":    {Answer: answer(rolelease.SendDelivered, "", &rolelease.AnswerHolder{Session: "s1", State: native.HolderLive}), Mailbox: "stream-1"},
			"a holder in no state":         {Answer: answer(rolelease.SendDelivered, "", &rolelease.AnswerHolder{Session: "s1", Epoch: 9}), Mailbox: "stream-1"},
		})
}

func TestAnOutcomeOfAnEarlierReleaseNamesNeitherEventNorWords(t *testing.T) {
	want := rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored, EventID: "e-1"}, Mailbox: "stream-1", Words: said("these words")}
	text, err := rolelease.EncodeOutcome(want)
	if err != nil {
		t.Fatal(err)
	}
	withoutEvent := strings.Replace(string(text), `,"event_id":"e-1"`, "", 1)
	withoutWords := strings.Replace(withoutEvent, `,"words":"`+want.Words+`"`, "", 1)
	for _, row := range []struct {
		raw   string
		lacks func()
	}{
		{string(text), func() {}},
		{withoutEvent, func() { want.Answer.EventID = "" }},
		{withoutWords, func() { want.Words = "" }},
	} {
		row.lacks()
		if got, err := rolelease.DecodeOutcome([]byte(row.raw)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s is read as %+v (%v), want %+v", row.raw, got, err, want)
		}
	}
	repeat := rolelease.Send(sending(t, facts(heldBy(), seen(0)), fromDispatch, func(in *rolelease.SendInput) { in.Recorded, in.EventID = &want, "e-2" }))
	if repeat.Answer.Result != rolelease.SendStored || repeat.Answer.EventID != "e-2" {
		t.Errorf("a repeat of it hears %+v, want stored and the event of this try", repeat.Answer)
	}
}

func TestAnOutcomeKeepsWhomToTellOfTheEnd(t *testing.T) {
	stored := rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored, EventID: "e-1"}, Mailbox: "stream-1"}
	for _, row := range []struct {
		from rolelease.Sender
		want string
	}{
		{fromSession, `"sent":{"dedupe_key":"key","sender_kind":"session","sender_principal":"ann","sender_session":"s9","notice_to":"notifications.envoy.notice.ACME.s9","notice_id":"` + nonce + `","notice_event_id":"` + event + `"}`},
		{fromDispatch, `"sent":{"dedupe_key":"key","source_event_id":"source","sender_kind":"dispatch","sender_principal":"` + fromDispatch.Principal + `","sender_session":null,"notice_to":"notifications.envoy.kept.expired.legion-acme-acme-12-architect","notice_id":"` + nonce + `","notice_event_id":"` + event + `"}`},
	} {
		o := stored
		o.Sent = new(copyOf(t, message(row.from)).Sent("key", "source"))
		text, err := rolelease.EncodeOutcome(o)
		if err != nil || !strings.Contains(string(text), row.want) {
			t.Errorf("the outcome of a %s is stored as %s (%v), want it to hold %s", row.from.Kind, text, err, row.want)
			continue
		}
		if got, err := rolelease.DecodeOutcome(text); err != nil || !reflect.DeepEqual(got, o) {
			t.Errorf("%s is read as %+v (%v)", text, got, err)
		}
	}

	whole := copyOf(t, message(fromSession)).Sent("key", "")
	for name, spoil := range map[string]func(o *rolelease.Outcome){
		"a refusal": func(o *rolelease.Outcome) {
			o.Answer = rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendTooLarge}
		},
		"no dedupe key":                 func(o *rolelease.Outcome) { o.Sent.DedupeKey = "" },
		"an event of Dispatch":          func(o *rolelease.Outcome) { o.Sent.SourceEventID = "source" },
		"a sender that reads no notice": func(o *rolelease.Outcome) { o.Sent.NoticeTo = "" },
		"no random id":                  func(o *rolelease.Outcome) { o.Sent.NoticeID = "1" },
		"an unknown sender":             func(o *rolelease.Outcome) { o.Sent.From.Kind = "other" },
	} {
		o := stored
		o.Sent = new(whole)
		spoil(&o)
		if text, err := rolelease.EncodeOutcome(o); err == nil {
			t.Errorf("%s is stored as %s", name, text)
		}
	}
}

func TestAnEndKeepsWhomItsMessageNames(t *testing.T) {
	ofCopy, before := copyOf(t, message(fromSession)).Sent("key", ""), copyOf(t, message(fromSession)).Sent("key of an earlier record", "")
	stored := func(mailbox string, sent *rolelease.Sent) *rolelease.Outcome {
		return &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Mailbox: mailbox, Sent: sent}
	}
	for _, row := range []struct {
		what         string
		prev         *rolelease.Outcome
		brings, want *rolelease.Sent
	}{
		{"no outcome, and a copy", nil, &ofCopy, &ofCopy},
		{"an outcome that knows nobody, and a copy", stored("stream-1", nil), &ofCopy, &ofCopy},
		{"an outcome that knows the sender, and no copy", stored("stream-1", &before), nil, &before},
		{"both", stored("stream-1", &before), &ofCopy, &ofCopy},
		{"an outcome of a mailbox that is gone", stored("stream-0", &before), nil, nil},
	} {
		end := rolelease.Outcome{Mailbox: "stream-1", Ended: rolelease.EndExpired, Sequence: 3, EndedAt: endedAt, Sent: row.brings}
		if got := rolelease.EndOutcome(row.prev, end).Sent; got != row.want {
			t.Errorf("%s: the end keeps %+v, want %+v", row.what, got, row.want)
		}
	}
}

func TestTheOutcomeSaysHowTheMessageEnded(t *testing.T) {
	stored := rolelease.SendAnswer{Result: rolelease.SendStored, EventID: "e-2"}
	delivered := rolelease.SendAnswer{Result: rolelease.SendDelivered, EventID: "e-1"}
	for _, row := range []struct {
		what string
		prev *rolelease.Outcome
		want rolelease.SendAnswer
	}{
		{"after its answer", &rolelease.Outcome{Answer: delivered, Mailbox: "stream-1", Words: said("these words")}, delivered},
		{"the service died before the answer", nil, stored},
		{"the answer was a refusal, and the copy landed late", &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendUnclaimed}, Mailbox: "stream-1", Words: said("other words")}, stored},
		{"the answer was for a mailbox that is gone", &rolelease.Outcome{Answer: delivered, Mailbox: "stream-0"}, stored},
	} {
		end := rolelease.Outcome{
			Answer: rolelease.SendAnswer{EventID: "e-2"}, Mailbox: "stream-1", Ended: rolelease.EndRefused, Sequence: 3, EndedAt: endedAt, Words: said("these words"),
		}
		want := end
		want.Answer = row.want
		if got := rolelease.EndOutcome(row.prev, end); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v", row.what, got)
		}
	}
}

func TestARepeatOfAConfirmedMessageHearsItsFirstEventAndNotThatOfALaterCopy(t *testing.T) {
	d := rolelease.Send(sending(t, facts(heldBy(), seen(0)), fromDispatch, func(in *rolelease.SendInput) {
		in.Found, in.There, in.ThereEventID, in.EventID = true, said("these words"), "e-2", "e-3"
		in.Recorded = &rolelease.Outcome{
			Answer: rolelease.SendAnswer{Result: rolelease.SendStored, EventID: "e-1"}, Mailbox: "stream-1", Ended: rolelease.EndConfirmed, Sequence: 3, EndedAt: endedAt,
		}
	}))
	if d.Answer.Result != rolelease.SendStored || d.Answer.EventID != "e-1" || d.Store || d.Record != nil {
		t.Errorf("the repeat hears %+v, stores %v, records %+v, want the event of the first try and nothing else", d.Answer, d.Store, d.Record)
	}
}

func TestAnEndStandsForItsCopyAndForEachCopyStoredAfterIt(t *testing.T) {
	ended := &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Mailbox: "stream-1", Ended: rolelease.EndExpired, Sequence: 3, EndedAt: endedAt}
	open := &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Mailbox: "stream-1"}
	for _, row := range []struct {
		what     string
		o        *rolelease.Outcome
		mailbox  string
		sequence uint64
		want     rolelease.CopyEnd
	}{
		{"no outcome", nil, "stream-1", 3, rolelease.CopyOpen},
		{"an outcome without an end", open, "stream-1", 3, rolelease.CopyOpen},
		{"an end in a mailbox that is gone", ended, "stream-0", 3, rolelease.CopyOpen},
		{"the copy that it was decided for", ended, "stream-1", 3, rolelease.CopyDecided},
		{"a copy stored after it", ended, "stream-1", 4, rolelease.CopyAgain},
		{"a copy that was gone before it", ended, "stream-1", 2, rolelease.CopyGone},
	} {
		if got := row.o.EndFor(row.mailbox, row.sequence); got != row.want {
			t.Errorf("%s: %d, want %d", row.what, got, row.want)
		}
	}
}
