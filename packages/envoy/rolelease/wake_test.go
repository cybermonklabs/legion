package rolelease_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var secret = []byte("the service's own key")

func unread(id string, minutes int, projects ...string) rolelease.Unread {
	return rolelease.Unread{ID: id, First: ago(time.Duration(minutes) * minute), Copy: rolelease.CopyRecord{Projects: projects, Placed: true}}
}

func unplaced(u rolelease.Unread) rolelease.Unread {
	u.Copy.Placed = false
	return u
}

func TestWhoIsToldThatMailWaits(t *testing.T) {
	kinds := map[string][]rolelease.NudgeKind{
		"push": {rolelease.NudgePush}, "owner": {rolelease.NudgeOwner}, "role": {rolelease.NudgeRole}, "nobody": nil,
		"both": {rolelease.NudgeOwner, rolelease.NudgePush},
	}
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
		"suspended":                           {"owner"},
		"suspended, seen now":                 {"both"},
		"suspended, presence unread":          {"both"},
		"suspended, handed back 1 h ago":      {"owner"},
		"mark ended just now":                 {"role"},
		"mark unknown, live":                  {"push"},
		"mark unknown, no presence":           {"nobody"},
		"mark unknown, handed back 1 h, live": {"nobody"},
		"key, suspended":                      {"owner"},
		"key over a gap, suspended":           {"owner"},
		"key, mark unknown":                   {"nobody"},
		"key, mark ended 299 s ago":           {"role"},
		"key, mark ended 299 s ago, live":     {"nobody"},
		"key, mark ended 300 s ago":           {"role"},
		"key, no mark":                        {"role"},
		"key of a former holder, released":    {"role"},
		"key and lease of one, suspended":     {"owner"},
	}
	table(t, []string{"a message of the role's project"}, lines, func(t *testing.T, f rolelease.Facts, _, want string) {
		f.Mark.Lane = "notifications.envoy.ownerwake.owner"
		nudges := rolelease.Nudges(f, []rolelease.Unread{unread("c1", 7, "ACME")}, private, secret)
		var got []rolelease.NudgeKind
		for _, n := range nudges {
			got = append(got, n.Kind)
			want := rolelease.Nudge{Kind: n.Kind, ID: n.ID}
			switch n.Kind {
			case rolelease.NudgePush:
				want.Role, want.Epoch, want.Session, want.Context = architect.Key(), oldEpoch, "s1", ctxA
			case rolelease.NudgeOwner:
				want.Session, want.Lane, want.Since = "s1", f.Mark.Lane, ago(7*minute)
			case rolelease.NudgeRole:
				want.Role = architect.Key()
			}
			if n != want || (n.ID == "") != (n.Kind == rolelease.NudgePush) || n.Kind == rolelease.NudgeOwner && !strings.HasPrefix(n.ID, "envoy-roles:") {
				t.Errorf("%+v, want %+v", n, want)
			}
		}
		if !slices.Equal(got, kinds[want]) {
			t.Errorf("%+v, want %s", nudges, want)
		}
	})
}

func TestWhichMessageWakes(t *testing.T) {
	unknownSight := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = native.Visibility{} })
	noContext := heldBy(func(l *rolelease.Lease) { l.Holder.Context = "" })
	hidden, shown := unread("hidden", 9, "ACME", "CORE"), unread("shown", 5, "ACME")
	markSaysNothing := func(f *rolelease.Facts) { f.Mark.Sees = native.Visibility{} }
	at := func(f rolelease.Facts, id string) string {
		return rolelease.Nudges(f, []rolelease.Unread{{ID: id, Copy: rolelease.CopyRecord{Placed: true}}}, private, secret)[0].ID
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
		{"the mark does not list it", facts(heldBy(), suspended), []rolelease.Unread{hidden}, private, 0, ""},
		{"the mark lists the second one", facts(heldBy(), suspended), []rolelease.Unread{hidden, shown}, private, rolelease.NudgeOwner, "shown"},
		{"the mark does not list a public one", facts(heldBy(), suspended), []rolelease.Unread{hidden}, everyoneSees, rolelease.NudgeOwner, "hidden"},
		{"nobody can say whether the marked one sees it", facts(heldBy(), suspended), []rolelease.Unread{hidden}, nobodyKnows, 0, ""},
		{"nobody knows what the mark lists", facts(heldBy(), suspended, markSaysNothing), []rolelease.Unread{shown}, private, 0, ""},
	} {
		var n rolelease.Nudge
		if nudges := rolelease.Nudges(row.f, row.mail, row.public, secret); len(nudges) > 0 {
			n = nudges[0]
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
		return rolelease.Nudges(f, []rolelease.Unread{unread(id, 7, "ACME")}, private, key)[0].ID
	}
	none := func(*rolelease.Facts) {}
	first := wake(none, "c1", secret)
	if later := wake(func(f *rolelease.Facts) { f.Now = now.Add(59 * minute) }, "c1", secret); later != first {
		t.Error("the same hour gives a second wake")
	}
	reviewer := func(f *rolelease.Facts) { f.Lease.Role = rolelease.Role{Project: "ACME", Name: "reviewer"} }
	ids := map[string]string{first: "the first wake"}
	for what, id := range map[string]string{
		"the next hour":                    wake(func(f *rolelease.Facts) { f.Now = now.Add(60 * minute) }, "c1", secret),
		"the agent woke and crashed":       wake(func(f *rolelease.Facts) { f.Presence.Seen = ago(6 * minute) }, "c1", secret),
		"the first copy was handled":       wake(none, "c2", secret),
		"another role":                     wake(reviewer, "c1", secret),
		"who does not know the key":        wake(none, "c1", []byte("a guess")),
		"its owner, while it is suspended": wake(suspended, "c1", secret),
		"its owner, for another role":      wake(func(f *rolelease.Facts) { suspended(f); reviewer(f) }, "c1", secret),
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
