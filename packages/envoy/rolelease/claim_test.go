package rolelease_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	soft = native.RoleClaimModeSoft
	hard = native.RoleClaimModeHard
)

func claim(f rolelease.Facts, by rolelease.Caller, process, mode string, change ...func(*native.RoleClaimRequest)) rolelease.ClaimDecision {
	in := rolelease.ClaimInput{Facts: f, By: by, Public: private, Ask: native.RoleClaimRequest{
		Role: architect.Name, Project: architect.Project, ClientInstanceID: process, Mode: mode,
	}}
	for _, c := range change {
		c(&in.Ask)
	}
	return rolelease.Claim(in)
}

func ifEpoch(epoch uint64) func(*native.RoleClaimRequest) {
	return func(ask *native.RoleClaimRequest) { ask.IfEpoch = &epoch }
}

func replacing(session string) func(*native.RoleClaimRequest) {
	return func(ask *native.RoleClaimRequest) { ask.PreviousSessionID = session }
}

// TestClaimDecisions crosses every state of a role with every kind of claim, so a combination that
// nobody thought of shows itself. In its table "new" is the role with a new epoch, "same" with the same
// one, "held" is refused because somebody else holds it, and "wait" is unavailable. The other tables
// over the states read the same way.
func TestClaimDecisions(t *testing.T) {
	columns := []string{"another, soft", "another, hard", "another, hard, epoch as seen", "another, hard, epoch changed", "itself", "its next process"}
	lines := map[string][]string{
		"no lease":                                 {"new", "new", "new", "new", "new", "new"},
		"a lease that only notes a gap":            {"new", "new", "new", "new", "new", "new"},
		"released":                                 {"new", "new", "new", "new", "new", "new"},
		"live":                                     {"held", "new", "new", "held", "same", "held"},
		"seen 300 s ago":                           {"held", "new", "new", "held", "same", "held"},
		"seen 301 s ago":                           {"new", "new", "new", "held", "same", "new"},
		"seen 2 h ago":                             {"new", "new", "new", "held", "same", "new"},
		"no presence":                              {"new", "new", "new", "held", "same", "new"},
		"no presence, store 300 s old":             {"wait", "new", "new", "held", "same", "wait"},
		"no presence, store 301 s old":             {"new", "new", "new", "held", "same", "new"},
		"presence unread":                          {"wait", "new", "new", "held", "same", "wait"},
		"handed back 299 s ago, live":              {"held", "new", "new", "held", "new", "held"},
		"handed back 300 s ago, live":              {"new", "new", "new", "new", "new", "new"},
		"suspended":                                {"held", "new", "new", "held", "same", "new"},
		"suspended, seen now":                      {"held", "new", "new", "held", "same", "new"},
		"suspended, presence unread":               {"held", "new", "new", "held", "same", "new"},
		"suspended, handed back 1 h ago":           {"held", "new", "new", "held", "new", "new"},
		"mark ended just now":                      {"wait", "new", "new", "held", "same", "new"},
		"late end, stored 299 s ago":               {"wait", "new", "new", "held", "same", "new"},
		"mark unknown, live":                       {"wait", "new", "new", "held", "same", "wait"},
		"mark unknown, seen 301 s ago":             {"wait", "new", "new", "held", "same", "new"},
		"mark ended 100 s ago, seen 99 s ago":      {"held", "new", "new", "held", "same", "held"},
		"late end, seen after both times":          {"held", "new", "new", "held", "same", "held"},
		"mark ended 100 s ago, seen 101 s ago":     {"wait", "new", "new", "held", "same", "new"},
		"late end, seen before both times":         {"wait", "new", "new", "held", "same", "new"},
		"late end, seen between the times":         {"wait", "new", "new", "held", "same", "wait"},
		"late end, seen when it ended":             {"wait", "new", "new", "held", "same", "wait"},
		"late end, seen when it was stored":        {"wait", "new", "new", "held", "same", "wait"},
		"mark ended 100 s ago, seen then":          {"wait", "new", "new", "held", "same", "wait"},
		"late end, seen 30 min ago, between":       {"wait", "new", "new", "held", "same", "wait"},
		"early end, seen between the times":        {"wait", "new", "new", "held", "same", "wait"},
		"mark unknown, no presence":                {"wait", "new", "new", "held", "same", "new"},
		"mark unknown, handed back 1 h, live":      {"wait", "new", "new", "wait", "new", "wait"},
		"key, suspended":                           {"held", "new", "new", "held", "new", "new"},
		"key over a gap, suspended":                {"held", "new", "new", "held", "new", "new"},
		"key, mark unknown":                        {"wait", "new", "new", "wait", "new", "new"},
		"key, mark ended 299 s ago":                {"held", "new", "new", "held", "new", "new"},
		"key, late end, stored 299 s ago":          {"held", "new", "new", "held", "new", "new"},
		"key, mark ended 299 s ago, live":          {"held", "new", "new", "held", "new", "new"},
		"key, mark ended 300 s ago":                {"new", "new", "new", "new", "new", "new"},
		"key, late end, stored 300 s ago":          {"new", "new", "new", "new", "new", "new"},
		"key, no mark":                             {"held", "new", "new", "held", "new", "new"},
		"mark ended just now, live":                {"held", "new", "new", "held", "same", "held"},
		"mark ended just now, handed back 1 h ago": {"new", "new", "new", "new", "new", "new"},
		"mark ended 300 s ago":                     {"new", "new", "new", "held", "same", "new"},
		"late end, stored 300 s ago":               {"new", "new", "new", "held", "same", "new"},
		"key, no mark, noted 299 s ago":            {"held", "new", "new", "held", "new", "new"},
		"key, no mark, noted 300 s ago":            {"new", "new", "new", "new", "new", "new"},
		"key and lease of one, no mark":            {"wait", "new", "new", "held", "same", "new"},
		"key and lease of one, noted 300 s ago":    {"new", "new", "new", "held", "same", "new"},
		"writer away, seen 300 s ago":              {"held", "new", "new", "held", "same", "held"},
		"writer away, seen 301 s ago":              {"wait", "new", "new", "held", "same", "wait"},
		"writer away, no presence":                 {"wait", "new", "new", "held", "same", "wait"},
		"writer away, no context, seen 301 s ago":  {"new", "new", "new", "held", "same", "new"},
		"writer away, no context, no presence":     {"new", "new", "new", "held", "same", "new"},
		"writer away, key, suspended":              {"held", "new", "new", "held", "new", "new"},
		"writer away, key, mark unknown":           {"wait", "new", "new", "wait", "new", "new"},
		"writer away, key, mark ended 299 s ago":   {"held", "new", "new", "held", "new", "new"},
		"writer away, key, mark ended 300 s ago":   {"new", "new", "new", "new", "new", "new"},
		"claimed 119 s ago, no presence":           {"wait", "new", "new", "held", "same", "new"},
		"claimed 120 s ago, no presence":           {"new", "new", "new", "held", "same", "new"},
		"claimed 119 s ago, seen 10 min ago":       {"wait", "new", "new", "held", "same", "new"},
		"claimed 120 s ago, seen 10 min ago":       {"new", "new", "new", "held", "same", "new"},
		"claimed 119 s ago, seen 300 s ago":        {"held", "new", "new", "held", "same", "held"},
		"key of a former holder, released":         {"new", "new", "new", "new", "new", "new"},
		"key and lease of one, suspended":          {"held", "new", "new", "held", "same", "new"},
	}
	table(t, columns, lines, func(t *testing.T, f rolelease.Facts, column, want string) {
		standing := f.Lease.Epoch
		if f.Lease.None() && f.Key != nil {
			standing = f.Key.Epoch
		}
		var d rolelease.ClaimDecision
		who, process := "s2", "p2"
		switch column {
		case "another, soft":
			d = claim(f, session(who, "ACME"), process, soft)
		case "another, hard":
			d = claim(f, session(who, "ACME"), process, hard)
		case "another, hard, epoch as seen":
			d = claim(f, session(who, "ACME"), process, hard, ifEpoch(standing))
		case "another, hard, epoch changed":
			d = claim(f, session(who, "ACME"), process, hard, ifEpoch(7))
		case "itself":
			who, process = "s1", "p1"
			d = claim(f, session(who, "ACME"), process, soft)
		case "its next process":
			who = "s1"
			d = claim(f, session(who, "ACME"), process, soft)
		}
		last := f.Lease.Epoch
		if f.Key != nil {
			last = max(last, f.Key.Epoch)
		}
		switch want {
		case "new":
			if d.Answer.Result != native.RoleClaimResultHeld || d.Answer.HolderEpoch <= last || d.Next == nil {
				t.Fatalf("answered %+v, writes %+v", d.Answer, d.Next)
			}
			if h := d.Next.Holder; h == nil || h.Session != who || h.Process != process || h.Principal != "ann" || h.Context != ctxB || !h.ClaimedAt.Equal(now) || !h.HandedBackAt.IsZero() || !reflect.DeepEqual(h.Sees, seeing("ACME")) {
				t.Errorf("the holder is %+v", d.Next.Holder)
			}
			if d.Next.Epoch != d.Answer.HolderEpoch || !d.Next.GapAt.Equal(f.Lease.GapAt) {
				t.Errorf("the lease is %+v, and the answer %+v", d.Next, d.Answer)
			}
		case "same":
			if d.Answer.Result != native.RoleClaimResultHeld || d.Answer.HolderEpoch != f.Lease.Epoch {
				t.Fatalf("answered %+v", d.Answer)
			}
		case "held":
			if d.Answer.Result != native.RoleClaimResultRefused || d.Answer.Reason != native.RoleClaimRefusalHeldByOther {
				t.Fatalf("answered %+v", d.Answer)
			}
		case "wait":
			if d.Answer.Result != native.RoleClaimResultUnavailable || d.Answer.RetryAfterMs != uint64(rolelease.RetryAfter/time.Millisecond) {
				t.Fatalf("answered %+v", d.Answer)
			}
		}
		if won := d.Answer.Result == native.RoleClaimResultHeld; !won && d.Next != nil || d.DropKey != (won && f.Key != nil && f.Key.Session != who) || d.Link != nil {
			t.Errorf("answered %+v, and writes %+v, link %+v, drops the key: %v", d.Answer, d.Next, d.Link, d.DropKey)
		}
		if d.Next != nil {
			if _, err := rolelease.EncodeLease(*d.Next); err != nil {
				t.Error(err)
			}
		}
		if _, err := native.EncodeRoleClaimAnswer(d.Answer); err != nil {
			t.Error(err)
		}
	})
}

func TestAClaimNeedsTheRolesProject(t *testing.T) {
	for _, row := range []struct {
		what   string
		by     rolelease.Caller
		public rolelease.Public
		want   native.RoleClaimAnswer
	}{
		{"the token names it", session("s2", "ACME"), nobodyKnows, native.RoleClaimAnswer{Result: "held", HolderEpoch: uint64(now.UnixMicro())}},
		{"the project is public", session("s2"), everyoneSees, native.RoleClaimAnswer{Result: "held", HolderEpoch: uint64(now.UnixMicro())}},
		{"the project is private", session("s2", "CORE"), private, native.RoleClaimAnswer{Result: "refused", Reason: "not_allowed"}},
		{"nobody can say", session("s2", "CORE"), nobodyKnows, native.RoleClaimAnswer{Result: "unavailable", RetryAfterMs: 5000}},
	} {
		d := rolelease.Claim(rolelease.ClaimInput{Facts: facts(heldBy()), By: row.by, Public: row.public, Ask: native.RoleClaimRequest{ClientInstanceID: "p2", Mode: soft}})
		if !reflect.DeepEqual(d.Answer, row.want) || (d.Next != nil) != (row.want.Result == "held") {
			t.Errorf("%s: %+v, writes %+v", row.what, d.Answer, d.Next)
		}
	}
}

func TestARefusedClaimNamesAHolderThatTheCallerSees(t *testing.T) {
	seenAt := ago(minute).UnixMilli()
	holder := &native.RoleLeaseHolder{Session: "s1", ClientInstanceID: "p1", HolderState: native.HolderLive, LastSeen: &seenAt}
	back := *holder
	back.HandedBack = true
	works := func(projects ...string) rolelease.Lease {
		return heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing(projects...) })
	}
	for _, row := range []struct {
		what string
		f    rolelease.Facts
		by   rolelease.Caller
		want *native.RoleLeaseHolder
	}{
		{"a session of the caller's project", facts(heldBy(), seen(minute)), session("s2", "ACME"), holder},
		{"its own session", facts(works("CORE"), seen(minute)), session("s1", "ACME"), holder},
		{"one that handed the role back", facts(heldBy(handedBack(minute)), seen(minute)), session("s2", "ACME"), &back},
		{"a session of another project", facts(works("CORE"), seen(minute)), session("s2", "ACME"), nil},
		{"a session whose projects nobody knows", facts(heldBy(func(l *rolelease.Lease) { l.Holder.Sees = rolelease.Visibility{} }), seen(minute)), session("s2", "ACME"), nil},
		{"a suspended one whose state nobody knows", facts(heldBy(), suspended, noPresenceAnswer), session("s2", "ACME"), nil},
	} {
		d := claim(row.f, row.by, "p2", soft)
		if d.Answer.Reason != native.RoleClaimRefusalHeldByOther || !reflect.DeepEqual(d.Answer.Holder, row.want) {
			t.Errorf("%s: %+v with holder %+v", row.what, d.Answer, d.Answer.Holder)
		}
	}
}

func TestALinkNeedsTheLeaseAndOnePrincipal(t *testing.T) {
	bob := session("s2", "ACME")
	bob.Principal = "bob"
	ann, nameless := session("s2", "ACME"), session("s2", "ACME")
	nameless.Principal = ""
	ofNobody := heldBy(func(l *rolelease.Lease) { l.Holder.Principal = "" })
	for _, row := range []struct {
		what     string
		f        rolelease.Facts
		by       rolelease.Caller
		process  string
		mode     string
		previous string
		won      bool
		link     bool
	}{
		{"a holder that has gone", facts(heldBy()), ann, "p2", soft, "s1", true, true},
		{"of another person", facts(heldBy()), bob, "p2", soft, "s1", true, false},
		{"of a person that its sign-in did not name", facts(ofNobody), ann, "p2", soft, "s1", true, false},
		{"by a session whose sign-in names nobody", facts(heldBy()), nameless, "p2", soft, "s1", true, false},
		{"where neither sign-in names anybody", facts(ofNobody), nameless, "p2", soft, "s1", true, false},
		{"a live one in the same process, where neither sign-in names anybody", facts(heldBy(func(l *rolelease.Lease) { l.Holder.Principal = "" }), seen(0)), nameless, "p1", soft, "s1", false, false},
		{"that no claim names", facts(heldBy()), ann, "p2", soft, "", true, false},
		{"another session than the holder", facts(heldBy()), ann, "p2", soft, "s0", true, false},
		{"a live one in the same process", facts(heldBy(), seen(0)), ann, "p1", soft, "s1", true, true},
		{"a live one in the same process, of another person", facts(heldBy(), seen(0)), bob, "p1", soft, "s1", false, false},
		{"a live one in another process", facts(heldBy(), seen(0)), ann, "p2", soft, "s1", false, false},
		{"a live one, by a process without an id", facts(heldBy(), seen(0)), ann, "", soft, "s1", true, true},
		{"a live one that another session names", facts(heldBy(), seen(0)), ann, "p1", soft, "s0", false, false},
		{"a live one, hard", facts(heldBy(), seen(0)), ann, "p2", hard, "s1", true, true},
		{"a suspended one", facts(heldBy(), suspended), ann, "p1", soft, "s1", false, false},
		{"a suspended one, hard", facts(heldBy(), suspended), ann, "p2", hard, "s1", true, true},
		{"one whose mark nobody knows", facts(heldBy(), markUnknown, seen(0)), ann, "p1", soft, "s1", false, false},
		{"one that handed the role back", facts(heldBy(handedBack(minute))), ann, "p2", soft, "s1", true, true},
		{"one that handed the role back long ago", facts(heldBy(handedBack(time.Hour)), seen(0)), ann, "p2", soft, "s1", true, true},
		{"one that released the role", facts(released(ago(minute), time.Time{})), ann, "p2", soft, "s1", true, false},
		{"one that only an old key names", facts(leaseless(), noted(live)), ann, "p2", soft, "s1", true, false},
		{"one that a standing key names, hard", facts(leaseless(), keyOfS1, suspended), ann, "p2", hard, "s1", true, false},
		{"itself", facts(heldBy()), session("s1", "ACME"), "p2", soft, "s1", true, false},
	} {
		d := claim(row.f, row.by, row.process, row.mode, replacing(row.previous))
		var want *rolelease.Link
		if row.link {
			want = &rolelease.Link{Session: "s2", Replaced: "s1", Principal: "ann", At: now}
		}
		if (d.Answer.Result == "held") != row.won || !reflect.DeepEqual(d.Link, want) {
			t.Errorf("%s: %+v with link %+v", row.what, d.Answer, d.Link)
		}
	}
}

func TestTheLeaseHoldsThePrincipalThatItsHolderNamedLast(t *testing.T) {
	at := func(l *rolelease.Lease) rolelease.Facts { return facts(*l, seen(0)) }
	as := func(id, principal string) rolelease.Caller {
		by := session(id, "ACME")
		by.Principal = principal
		return by
	}
	first := claim(facts(leaseless()), as("s1", "ann"), "p1", soft).Next
	named := claim(at(first), as("s1", "bob"), "p1", soft)
	if named.Next == nil || named.Next.Epoch != first.Epoch || named.Next.Holder.Principal != "bob" || !named.Next.Holder.ClaimedAt.Equal(first.Holder.ClaimedAt) {
		t.Fatalf("a claim that names another one writes %+v", named.Next)
	}
	if d := claim(at(first), as("s1", ""), "p1", soft); d.Answer.HolderEpoch != first.Epoch || d.Next != nil {
		t.Errorf("a claim that names nobody: %+v, writes %+v", d.Answer, d.Next)
	}
	for what, f := range map[string]rolelease.Facts{"the lease": facts(*first), "the key of a suspended role": facts(leaseless(), keyOfS1, suspended)} {
		if d := claim(f, as("s1", ""), "p2", soft); d.Next == nil || d.Next.Holder.Process != "p2" || d.Next.Holder.Principal != "ann" {
			t.Errorf("with %s, the next process names nobody: %+v, writes %+v", what, d.Answer, d.Next)
		}
	}
	for principal, linked := range map[string]bool{"bob": true, "ann": false} {
		if d := claim(at(named.Next), as("s2", principal), "p2", hard, replacing("s1")); d.Next == nil || (d.Link != nil) != linked {
			t.Errorf("the next session, of %s: %+v with link %+v", principal, d.Answer, d.Link)
		}
	}
}

func TestEpochRisesOnlyWithTheHolder(t *testing.T) {
	at := func(l rolelease.Lease, minutes int) rolelease.Facts {
		f := facts(l, storeAge(72*time.Hour))
		f.Now = now.Add(time.Duration(minutes) * time.Minute)
		return f
	}
	first := claim(at(leaseless(), 0), session("s1", "ACME"), "p1", soft).Next
	stays := map[string]rolelease.Lease{"a gap": first.WithGap(now.Add(minute))}
	moved := session("s1", "ACME", "CORE")
	moved.Context = ctxA
	if next := claim(at(*first, 1), moved, "p1", soft).Next; next == nil {
		t.Error("a new context is not written")
	} else {
		stays["a new context"] = *next
		if h := next.Holder; h.Context != ctxA || !reflect.DeepEqual(h.Sees, seeing("ACME", "CORE")) || !h.ClaimedAt.Equal(first.Holder.ClaimedAt) {
			t.Errorf("a new context leaves the holder as %+v", h)
		}
	}
	if d := claim(at(*first, 1), session("s1", "ACME"), "p1", soft); d.Next != nil {
		t.Errorf("a repeat writes %+v", d.Next)
	}
	if noted, tidy := rolelease.TidyLease(at(*first, 2), false); tidy != rolelease.Write {
		t.Errorf("a holder that has gone is not noted: %v", tidy)
	} else {
		stays["the note of the clean-up"] = noted
	}
	if back := rolelease.Release(at(*first, 1), session("s1"), first.Epoch, native.RoleReleaseModeHandBack).Next; back == nil {
		t.Error("a hand-back is not written")
	} else {
		stays["a hand-back"] = *back
		rises(t, "a claim after a hand-back", claim(at(*back, 2), session("s1", "ACME"), "p1", soft), first.Epoch)
	}
	for what, l := range stays {
		if l.Epoch != first.Epoch {
			t.Errorf("%s changes the epoch from %d to %d", what, first.Epoch, l.Epoch)
		}
	}
	rises(t, "another session", claim(at(*first, 2), session("s2", "ACME"), "p2", soft), first.Epoch)
	rises(t, "another process of the session", claim(at(*first, 2), session("s1", "ACME"), "p2", soft), first.Epoch)
	ahead := facts(leaseless(), keyOfS1, suspended)
	ahead.Key.Epoch = uint64(now.UnixMicro()) + 7
	rises(t, "the session of a key that is ahead of the clock", claim(ahead, session("s1", "ACME"), "p2", soft), ahead.Key.Epoch)
	slow := at(*first, 0)
	slow.Now = now.Add(-9 * time.Second)
	rises(t, "a replica whose clock is behind", claim(slow, session("s2", "ACME"), "p2", hard), first.Epoch)
}

func rises(t *testing.T, what string, d rolelease.ClaimDecision, last uint64) {
	t.Helper()
	if d.Next == nil || d.Next.Epoch <= last || d.Answer.HolderEpoch != d.Next.Epoch {
		t.Errorf("%s does not raise the epoch above %d: %+v writes %+v", what, last, d.Answer, d.Next)
	}
}

func TestReleasedLeaseKeepsItsEpoch(t *testing.T) {
	for _, mode := range []string{native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack} {
		before := heldBy(func(l *rolelease.Lease) { l.GapAt, l.GoneAt = ago(minute), ago(time.Second) })
		d := rolelease.Release(facts(before), session("s1"), oldEpoch, mode)
		if d.Answer.Result != native.RoleEndResultDone || d.Next == nil {
			t.Fatalf("%s: %+v writes %+v", mode, d.Answer, d.Next)
		}
		raw, err := rolelease.EncodeLease(*d.Next)
		if err != nil {
			t.Fatal(err)
		}
		after, err := rolelease.DecodeLease(architect, raw)
		if err != nil || after.Epoch != oldEpoch || !after.GapAt.Equal(before.GapAt) {
			t.Errorf("%s leaves %+v, %v", mode, after, err)
		}
		if mode == native.RoleReleaseModeRelease && (after.Holder != nil || !after.ReleasedAt.Equal(now)) {
			t.Errorf("a release leaves %+v", after)
		}
		if mode == native.RoleReleaseModeHandBack && (after.Holder == nil || !after.Holder.HandedBackAt.Equal(now)) {
			t.Errorf("a hand-back leaves %+v", after.Holder)
		}
		later := facts(after)
		later.Now = now.Add(live)
		rises(t, "a claim after a "+mode, claim(later, session("s2", "ACME"), "p2", soft), oldEpoch)
		if before.Holder.HandedBackAt != (time.Time{}) {
			t.Errorf("the decision changed the lease that it was given: %+v", before.Holder)
		}
	}
}

func TestAReleaseDropsAKeyWhoeverItNames(t *testing.T) {
	f := facts(heldBy(func(l *rolelease.Lease) { l.Holder.Session = "s2" }), keyOfS1)
	if d := rolelease.Release(f, session("s2"), oldEpoch, native.RoleReleaseModeRelease); !d.DropKey || d.Next == nil {
		t.Errorf("a release beside the key of a former holder: %+v", d)
	}
}

// TestWhoMayActAsTheHolder holds the one rule under a read, a receipt, a refusal and a release. In its
// table "lost" is superseded, and "again" is a role without a lease.
func TestWhoMayActAsTheHolder(t *testing.T) {
	columns := []string{"the holder", "the holder with an older epoch", "another session with this epoch"}
	held := []string{"done", "lost", "lost"}
	lines := map[string][]string{
		"no lease":                               {"again", "again", "again"},
		"a lease that only notes a gap":          {"again", "again", "again"},
		"released":                               {"lost", "lost", "lost"},
		"key, suspended":                         {"again", "again", "lost"},
		"key over a gap, suspended":              {"again", "again", "lost"},
		"key, mark unknown":                      {"again", "again", "wait"},
		"key, mark ended 299 s ago":              {"again", "again", "lost"},
		"key, late end, stored 299 s ago":        {"again", "again", "lost"},
		"key, mark ended 299 s ago, live":        {"again", "again", "lost"},
		"key, mark ended 300 s ago":              {"again", "again", "again"},
		"key, late end, stored 300 s ago":        {"again", "again", "again"},
		"key, no mark":                           {"again", "again", "lost"},
		"key, no mark, noted 299 s ago":          {"again", "again", "lost"},
		"key, no mark, noted 300 s ago":          {"again", "again", "again"},
		"key of a former holder, released":       {"lost", "lost", "lost"},
		"writer away, key, suspended":            {"again", "again", "lost"},
		"writer away, key, mark unknown":         {"again", "again", "wait"},
		"writer away, key, mark ended 299 s ago": {"again", "again", "lost"},
		"writer away, key, mark ended 300 s ago": {"again", "again", "again"},
	}
	for state := range states {
		if _, ok := lines[state]; !ok {
			lines[state] = held
		}
	}
	table(t, columns, lines, func(t *testing.T, f rolelease.Facts, column, want string) {
		by, epoch := session("s1"), f.Lease.Epoch
		if f.Lease.None() && f.Key != nil {
			epoch = f.Key.Epoch
		}
		switch column {
		case "the holder with an older epoch":
			epoch--
		case "another session with this epoch":
			by = session("s2")
		}
		standing := map[string]rolelease.Standing{
			"done": rolelease.StandingHeld, "lost": rolelease.StandingSuperseded, "again": rolelease.StandingClaimAgain, "wait": rolelease.StandingUnknown,
		}[want]
		if got := rolelease.MayAct(f, by, epoch); got != standing {
			t.Errorf("MayAct = %v, want %v", got, standing)
		}
		result := map[string]string{
			"done": native.RoleEndResultDone, "lost": native.RoleEndResultSuperseded, "again": native.RoleEndResultClaimAgain, "wait": native.RoleEndResultUnavailable,
		}[want]
		for _, mode := range []string{native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack} {
			d := rolelease.Release(f, by, epoch, mode)
			if d.Answer.Result != result {
				t.Errorf("%s: answered %+v, want %s", mode, d.Answer, result)
			}
			if _, err := native.EncodeRoleEndAnswer(d.Answer); err != nil {
				t.Error(err)
			}
			repeat := mode == native.RoleReleaseModeHandBack && f.Lease.Holder != nil && !f.Lease.Holder.HandedBackAt.IsZero()
			if (d.Next != nil) != (want == "done" && !repeat) {
				t.Errorf("%s: writes %+v", mode, d.Next)
			}
			if d.DropKey != (want == "done" && mode == native.RoleReleaseModeRelease && f.Key != nil) {
				t.Errorf("%s: drops the key: %v", mode, d.DropKey)
			}
		}
	})
}
