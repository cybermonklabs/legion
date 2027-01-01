package rolelease_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var secret = []byte("the service's own key")

func unread(id string, projects ...string) rolelease.Unread {
	return rolelease.Unread{ID: id, Mentions: rolelease.Mentions{Projects: projects, Placed: true}}
}

func gap(age time.Duration) func(*rolelease.Lease) {
	return func(l *rolelease.Lease) { l.GapAt = ago(age) }
}

func restored(age time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) { f.RestoredAt = ago(age) }
}

func told(age time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) { f.GapTold = ago(age) }
}

func unplaced(u rolelease.Unread) rolelease.Unread {
	u.Placed = false
	return u
}

func TestWhoIsToldThatMailWaits(t *testing.T) {
	lines := map[string][]string{
		"no lease":                                {"role"},
		"a lease that only notes a gap":           {"role"},
		"released":                                {"role"},
		"live":                                    {"push"},
		"seen 300 s ago":                          {"push"},
		"seen 301 s ago":                          {"role"},
		"seen 2 h ago":                            {"role"},
		"no presence":                             {"role"},
		"no presence, store 300 s old":            {"push"},
		"no presence, store 301 s old":            {"role"},
		"presence unread":                         {"push"},
		"handed back 299 s ago, live":             {"push"},
		"handed back 300 s ago, live":             {"role"},
		"claimed 119 s ago, no presence":          {"push"},
		"claimed 120 s ago, no presence":          {"role"},
		"claimed 119 s ago, seen 10 min ago":      {"push"},
		"claimed 120 s ago, seen 10 min ago":      {"role"},
		"claimed 119 s ago, seen 300 s ago":       {"push"},
		"writer away, seen 300 s ago":             {"push"},
		"writer away, seen 301 s ago":             {"push"},
		"writer away, no presence":                {"push"},
		"writer away, no context, seen 301 s ago": {"role"},
		"writer away, no context, no presence":    {"role"},
	}
	table(t, []string{"a message of the role's project"}, lines, func(t *testing.T, f rolelease.Facts, _, want string) {
		wants := map[string]rolelease.Nudge{
			"push": {Kind: rolelease.NudgePush, Role: architect, Epoch: oldEpoch, Session: "s1", Context: ctxA},
			"role": {Kind: rolelease.NudgeRole, Role: architect},
		}
		var got rolelease.Nudge
		if n := rolelease.NudgeFor(f, []rolelease.Unread{unread("c1", "ACME")}, private, secret); n != nil {
			got = *n
		}
		if (got.ID != "") != (got.Kind == rolelease.NudgeRole) {
			t.Errorf("%+v: a wake has an id, and a push has none", got)
		}
		if got.ID = ""; got != wants[want] {
			t.Errorf("%+v, want %+v", got, wants[want])
		}
	})
}

func TestWhichMessageWakes(t *testing.T) {
	unknownSight := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = rolelease.Visibility{} })
	hidden, shown := unread("hidden", "ACME", "CORE"), unread("shown", "ACME")
	entry := func(asked native.LoginEntry) rolelease.Unread {
		u := unread(string(asked), "ACME")
		u.Login = asked
		return u
	}
	at := func(f rolelease.Facts, id string) string {
		return rolelease.NudgeFor(f, []rolelease.Unread{{ID: id, Mentions: rolelease.Mentions{Placed: true}}}, private, secret).ID
	}
	for _, row := range []struct {
		what   string
		f      rolelease.Facts
		mail   []rolelease.Unread
		public rolelease.Public
		kind   rolelease.NudgeKind
		first  string
	}{
		{"nothing waits", facts(leaseless()), nil, private, 0, ""},
		{"nobody holds the role: the first one", facts(leaseless()), []rolelease.Unread{hidden, shown}, private, rolelease.NudgeRole, "hidden"},
		{"one that nobody can ever see", facts(leaseless()), []rolelease.Unread{unplaced(hidden)}, private, 0, ""},
		{"behind one that nobody can ever see", facts(leaseless()), []rolelease.Unread{unplaced(hidden), shown}, private, rolelease.NudgeRole, "shown"},
		{"the live holder does not see it", facts(heldBy(), seen(0)), []rolelease.Unread{hidden}, private, 0, ""},
		{"the live holder sees the second one", facts(heldBy(), seen(0)), []rolelease.Unread{hidden, shown}, private, rolelease.NudgePush, ""},
		{"nobody can say whether the live holder sees it", facts(heldBy(), seen(0)), []rolelease.Unread{hidden}, nobodyKnows, rolelease.NudgePush, ""},
		{"nobody knows what the live holder sees", facts(unknownSight, seen(0)), []rolelease.Unread{hidden}, private, rolelease.NudgePush, ""},
		{"nobody knows the live holder's context", facts(heldBy(noContext), seen(0)), []rolelease.Unread{shown}, private, 0, ""},
		{"a gap was just noted, and no mail is left", facts(heldBy(gap(5*minute-1)), seen(0)), nil, private, rolelease.NudgePush, ""},
		{"a gap was just noted, and the live holder does not see the rest", facts(heldBy(gap(minute)), seen(0)), []rolelease.Unread{hidden}, private, rolelease.NudgePush, ""},
		{"a gap was just noted, and the holder was told", facts(heldBy(gap(5*minute-1)), seen(0), told(5*minute-1)), nil, private, rolelease.NudgePush, ""},
		{"a gap was noted 5 minutes ago, and the holder was told", facts(heldBy(gap(5*minute)), seen(0), told(5*minute)), nil, private, 0, ""},
		{"a gap was noted 5 minutes ago, and nobody was told", facts(heldBy(gap(5*minute)), seen(0)), nil, private, rolelease.NudgePush, ""},
		{"a gap was noted just within 72 hours, and the holder was told of an older one", facts(heldBy(gap(rolelease.CopyAge-1)), seen(0), told(rolelease.CopyAge)), nil, private, rolelease.NudgePush, ""},
		{"a gap was noted 72 hours ago, and nobody was told", facts(heldBy(gap(rolelease.CopyAge)), seen(0)), nil, private, 0, ""},
		{"the store was just restored, and no mail is left", facts(heldBy(), seen(0), restored(5*minute-1)), nil, private, rolelease.NudgePush, ""},
		{"the store was just restored, after an older gap", facts(heldBy(gap(10*minute)), seen(0), restored(minute)), nil, private, rolelease.NudgePush, ""},
		{"the store was restored 5 minutes ago, and the holder was told", facts(heldBy(), seen(0), restored(5*minute), told(5*minute)), nil, private, 0, ""},
		{"the store was restored 5 minutes ago, and nobody was told", facts(heldBy(), seen(0), restored(5*minute)), nil, private, rolelease.NudgePush, ""},
		{"the store was just restored, and the holder is gone", facts(heldBy(), restored(minute)), nil, private, 0, ""},
		{"a gap was just noted, and the holder is gone", facts(heldBy(gap(minute))), nil, private, 0, ""},
		{"a gap was just noted, and nobody holds the role", facts(onlyGap()), nil, private, 0, ""},
		{"the holder that is gone does not see it", facts(heldBy()), []rolelease.Unread{hidden}, private, 0, ""},
		{"the holder that is gone sees the second one", facts(heldBy()), []rolelease.Unread{hidden, shown}, private, rolelease.NudgeRole, "shown"},
		{"the live holder's login names one of the projects that it asks for", facts(heldBy(), seen(0)), []rolelease.Unread{entry("login:ACME,CORE")}, everyoneSees, rolelease.NudgePush, ""},
		{"the live holder's login names none of the projects that it asks for", facts(heldBy(), seen(0)), []rolelease.Unread{entry("login:CORE")}, everyoneSees, 0, ""},
		{"the login of the holder that is gone names none of them, and the second one's project", facts(heldBy()), []rolelease.Unread{entry("login:CORE"), entry("login:ACME")}, everyoneSees, rolelease.NudgeRole, "login:ACME"},
		{"nobody knows what the live holder's login names", facts(unknownSight, seen(0)), []rolelease.Unread{entry("login:CORE")}, everyoneSees, rolelease.NudgePush, ""},
		{"one for no login, and nobody knows what the live holder's names", facts(unknownSight, seen(0)), []rolelease.Unread{entry("login:")}, everyoneSees, 0, ""},
		{"one for no login, and nobody holds the role", facts(leaseless()), []rolelease.Unread{entry("login:")}, everyoneSees, 0, ""},
		{"behind one for no login", facts(leaseless()), []rolelease.Unread{entry("login:"), shown}, everyoneSees, rolelease.NudgeRole, "shown"},
	} {
		var n rolelease.Nudge
		if got := rolelease.NudgeFor(row.f, row.mail, row.public, secret); got != nil {
			n = *got
		}
		if n.Kind != row.kind {
			t.Errorf("%s: %+v", row.what, n)
		}
		if row.first != "" && n.ID != at(row.f, row.first) {
			t.Errorf("%s: the wake is not that of the copy %q", row.what, row.first)
		}
	}
}

func TestAWakeIsRepeatedEachHourAndAfterACrash(t *testing.T) {
	wake := func(change func(f *rolelease.Facts), id string, key []byte) string {
		f := facts(heldBy(), seen(10*minute))
		change(&f)
		return rolelease.NudgeFor(f, []rolelease.Unread{unread(id, "ACME")}, private, key).ID
	}
	none := func(*rolelease.Facts) {}
	first := wake(none, "c1", secret)
	if later := wake(func(f *rolelease.Facts) { f.Now = now.Add(59 * minute) }, "c1", secret); later != first {
		t.Error("the same hour gives a second wake")
	}
	reviewer := func(f *rolelease.Facts) { f.Lease.Role = rolelease.Role{Project: "ACME", Name: "reviewer"} }
	ids := map[string]string{first: "the first wake"}
	for what, id := range map[string]string{
		"the next hour":              wake(func(f *rolelease.Facts) { f.Now = now.Add(60 * minute) }, "c1", secret),
		"the agent woke and crashed": wake(func(f *rolelease.Facts) { f.Presence.Seen = ago(6 * minute) }, "c1", secret),
		"the first copy was handled": wake(none, "c2", secret),
		"another role":               wake(reviewer, "c1", secret),
		"who does not know the key":  wake(none, "c1", []byte("a guess")),
	} {
		if id == "" || strings.Contains(id, "architect") || strings.Contains(id, "s1") {
			t.Errorf("%s: %q", what, id)
		}
		if other, twice := ids[id]; twice {
			t.Errorf("%s has the id of %s", what, other)
		}
		ids[id] = what
	}
}
