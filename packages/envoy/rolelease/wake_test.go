package rolelease_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

var secret = []byte("the service's own key")

func unread(id string, projects ...string) rolelease.Unread {
	return rolelease.Unread{ID: id, Mentions: rolelease.Mentions{Projects: projects, Placed: true}}
}

func unplaced(u rolelease.Unread) rolelease.Unread {
	u.Placed = false
	return u
}

func TestWhoIsToldThatMailWaits(t *testing.T) {
	lines := map[string][]string{
		"no lease":                                 {"role"},
		"a lease that only notes a gap":            {"role"},
		"released":                                 {"role"},
		"live":                                     {"push"},
		"seen 300 s ago":                           {"push"},
		"seen 301 s ago":                           {"role"},
		"seen 2 h ago":                             {"role"},
		"no presence":                              {"role"},
		"no presence, store 300 s old":             {"push"},
		"no presence, store 301 s old":             {"role"},
		"presence unread":                          {"push"},
		"handed back 299 s ago, live":              {"push"},
		"handed back 300 s ago, live":              {"role"},
		"suspended":                                {"nobody"},
		"suspended, seen now":                      {"push"},
		"suspended, presence unread":               {"push"},
		"suspended, handed back 1 h ago":           {"nobody"},
		"mark ended just now":                      {"push"},
		"late end, stored 299 s ago":               {"push"},
		"mark unknown, live":                       {"push"},
		"mark unknown, seen 301 s ago":             {"role"},
		"mark ended 100 s ago, seen 99 s ago":      {"push"},
		"late end, seen after both times":          {"push"},
		"mark ended 100 s ago, seen 101 s ago":     {"push"},
		"late end, seen before both times":         {"push"},
		"late end, seen between the times":         {"push"},
		"late end, seen when it ended":             {"push"},
		"late end, seen when it was stored":        {"push"},
		"mark ended 100 s ago, seen then":          {"push"},
		"late end, seen 30 min ago, between":       {"push"},
		"early end, seen between the times":        {"push"},
		"mark unknown, no presence":                {"role"},
		"mark unknown, handed back 1 h, live":      {"role"},
		"key, suspended":                           {"nobody"},
		"key over a gap, suspended":                {"nobody"},
		"key, mark unknown":                        {"role"},
		"key, mark ended 299 s ago":                {"nobody"},
		"key, late end, stored 299 s ago":          {"nobody"},
		"key, mark ended 299 s ago, live":          {"nobody"},
		"key, mark ended 300 s ago":                {"role"},
		"key, late end, stored 300 s ago":          {"role"},
		"key, no mark":                             {"nobody"},
		"mark ended just now, live":                {"push"},
		"mark ended just now, handed back 1 h ago": {"role"},
		"mark ended 300 s ago":                     {"role"},
		"late end, stored 300 s ago":               {"role"},
		"key, no mark, noted 299 s ago":            {"nobody"},
		"key, no mark, noted 300 s ago":            {"role"},
		"key and lease of one, no mark":            {"push"},
		"key and lease of one, noted 300 s ago":    {"role"},
		"writer away, seen 300 s ago":              {"push"},
		"writer away, seen 301 s ago":              {"push"},
		"writer away, no presence":                 {"push"},
		"writer away, no context, seen 301 s ago":  {"role"},
		"writer away, no context, no presence":     {"role"},
		"writer away, key, suspended":              {"nobody"},
		"writer away, key, mark unknown":           {"nobody"},
		"writer away, key, mark ended 299 s ago":   {"nobody"},
		"writer away, key, mark ended 300 s ago":   {"role"},
		"claimed 119 s ago, no presence":           {"push"},
		"claimed 120 s ago, no presence":           {"role"},
		"claimed 119 s ago, seen 10 min ago":       {"push"},
		"claimed 120 s ago, seen 10 min ago":       {"role"},
		"claimed 119 s ago, seen 300 s ago":        {"push"},
		"key of a former holder, released":         {"role"},
		"key and lease of one, suspended":          {"nobody"},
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

func gap(age time.Duration) func(*rolelease.Lease) {
	return func(l *rolelease.Lease) { l.GapAt = ago(age) }
}

func TestWhichMessageWakes(t *testing.T) {
	unknownSight := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = rolelease.Visibility{} })
	hidden, shown := unread("hidden", "ACME", "CORE"), unread("shown", "ACME")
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
		{"the holder that is gone does not see it", facts(heldBy()), []rolelease.Unread{hidden}, private, 0, ""},
		{"the holder that is gone sees the second one", facts(heldBy()), []rolelease.Unread{hidden, shown}, private, rolelease.NudgeRole, "shown"},
		{"a gap was just noted, and no mail is left", facts(heldBy(gap(5*minute-1)), seen(0)), nil, private, rolelease.NudgePush, ""},
		{"a gap was just noted, and the live holder does not see the rest", facts(heldBy(gap(minute)), seen(0)), []rolelease.Unread{hidden}, private, rolelease.NudgePush, ""},
		{"a gap was noted 5 minutes ago", facts(heldBy(gap(5*minute)), seen(0)), nil, private, 0, ""},
		{"a gap was just noted, and the holder is gone", facts(heldBy(gap(minute))), nil, private, 0, ""},
		{"a gap was just noted, and nobody holds the role", facts(onlyGap()), nil, private, 0, ""},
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
