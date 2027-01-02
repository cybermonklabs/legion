package rolelease_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var secret = []byte("the service's own key")

func unread(id string, projects ...string) rolelease.Unread {
	return rolelease.Unread{ID: id, DeliveryID: "delivery-of-" + id, Mentions: rolelease.Mentions{Projects: projects, Placed: true}}
}

func unplaced(u rolelease.Unread) rolelease.Unread {
	u.Placed = false
	return u
}

func TestWhoIsToldThatMailWaits(t *testing.T) {
	lines := map[string][]string{
		"no lease":                            {"role"},
		"a lease that only notes a gap":       {"role"},
		"released":                            {"role"},
		"live":                                {"push"},
		"seen 300 s ago":                      {"push"},
		"seen 301 s ago":                      {"role"},
		"seen 2 h ago":                        {"role"},
		"no presence":                         {"role"},
		"no presence, store 300 s old":        {"push"},
		"no presence, store 301 s old":        {"role"},
		"presence unread":                     {"push"},
		"handed back 299 s ago, live":         {"push"},
		"handed back 300 s ago, live":         {"role"},
		"suspended":                           {"nobody"},
		"suspended, seen now":                 {"push"},
		"suspended, presence unread":          {"push"},
		"suspended, handed back 1 h ago":      {"nobody"},
		"mark ended just now":                 {"role"},
		"mark unknown, live":                  {"push"},
		"mark unknown, no presence":           {"nobody"},
		"mark unknown, handed back 1 h, live": {"nobody"},
		"key, suspended":                      {"nobody"},
		"key over a gap, suspended":           {"nobody"},
		"key, mark unknown":                   {"nobody"},
		"key, mark ended 299 s ago":           {"role"},
		"key, mark ended 299 s ago, live":     {"nobody"},
		"key, mark ended 300 s ago":           {"role"},
		"key, no mark":                        {"role"},
		"key of a former holder, released":    {"role"},
		"key and lease of one, suspended":     {"nobody"},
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
		if wakes := got.Kind == rolelease.NudgeRole; wakes != slices.Equal(got.Messages, []string{"delivery-of-c1"}) {
			t.Errorf("%+v: a wake names delivery-of-c1, and a push names none", got)
		}
		if len(got.PublicMessages) != 0 {
			t.Errorf("%+v: a private copy names no delivery on a public wake lane", got)
		}
		if got.ID, got.Messages = "", nil; !reflect.DeepEqual(got, wants[want]) {
			t.Errorf("%+v, want %+v", got, wants[want])
		}
	})
}

func TestWhichMessageWakes(t *testing.T) {
	unknownSight := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = rolelease.Visibility{} })
	noContext := heldBy(func(l *rolelease.Lease) { l.Holder.Context = "" })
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
		{"nobody knows the live holder's context", facts(noContext, seen(0)), []rolelease.Unread{shown}, private, 0, ""},
		{"the holder that is gone does not see it", facts(heldBy()), []rolelease.Unread{hidden}, private, 0, ""},
		{"the holder that is gone sees the second one", facts(heldBy()), []rolelease.Unread{hidden, shown}, private, rolelease.NudgeRole, "shown"},
		{"after a loss, the key's session that is gone does not see it", facts(leaseless(), keyOfS1, markEnded(minute)), []rolelease.Unread{hidden}, private, 0, ""},
		{"after a loss, the key's session that is gone sees the second one", facts(leaseless(), keyOfS1, markEnded(minute)), []rolelease.Unread{hidden, shown}, private, rolelease.NudgeRole, "shown"},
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

func TestAWakeNamesEachMessageItsAgentCanSeeOnce(t *testing.T) {
	hidden, shown, other := unread("hidden", "ACME", "CORE"), unread("shown", "ACME"), unread("other", "ACME")
	for _, row := range []struct {
		what string
		f    rolelease.Facts
		mail []rolelease.Unread
		want []string
	}{
		{"nobody holds the role", facts(leaseless()), []rolelease.Unread{hidden, shown, other}, []string{"delivery-of-shown", "delivery-of-other"}},
		{"the holder that is gone sees two of them", facts(heldBy()), []rolelease.Unread{hidden, shown, other}, []string{"delivery-of-shown", "delivery-of-other"}},
		{"one that nobody can ever see, a copy twice, and one whose delivery id nobody read", facts(leaseless()), []rolelease.Unread{unplaced(hidden), shown, shown, {ID: "unread-delivery", Mentions: shown.Mentions}}, []string{"delivery-of-shown"}},
	} {
		n := rolelease.NudgeFor(row.f, row.mail, private, secret)
		if n == nil || n.Kind != rolelease.NudgeRole || !slices.Equal(n.Messages, row.want) {
			t.Errorf("%s: %+v, want a wake that names %v", row.what, n, row.want)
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
