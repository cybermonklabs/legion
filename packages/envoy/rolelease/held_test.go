package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

const minute = time.Minute

func facts(lease rolelease.Lease, change ...func(*rolelease.Facts)) rolelease.Facts {
	f := rolelease.Facts{
		Lease: lease, Now: now,
		Mark:     rolelease.Mark{Stands: rolelease.No},
		Presence: rolelease.Presence{Read: true, Since: ago(24 * time.Hour)},
	}
	for _, c := range change {
		c(&f)
	}
	return f
}

func seen(age time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) { f.Presence.Seen = ago(age) }
}

func storeAge(age time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) { f.Presence.Since = ago(age) }
}

func noPresenceAnswer(f *rolelease.Facts) { f.Presence = rolelease.Presence{} }

func suspended(f *rolelease.Facts) {
	f.Mark = rolelease.Mark{Stands: rolelease.Yes, ID: "mark-5"}
}

func markUnknown(f *rolelease.Facts) { f.Mark = rolelease.Mark{} }

func markEnded(age time.Duration) func(*rolelease.Facts) { return endStored(age, age) }

func endStored(age, stored time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) {
		f.Mark = rolelease.Mark{Stands: rolelease.No, EndedAt: ago(age), StoredAt: ago(stored)}
	}
}

func noted(age time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) {
		keyOfS1(f)
		f.Key.EndedAt = ago(age)
	}
}

func writerAway(f *rolelease.Facts) { f.Presence.WriterAway = true }

func noContext(l *rolelease.Lease) { l.Holder.Context = "" }

func claimed(age time.Duration) func(*rolelease.Lease) {
	return func(l *rolelease.Lease) { l.Holder.ClaimedAt = ago(age) }
}

func handedBack(age time.Duration) func(*rolelease.Lease) {
	return func(l *rolelease.Lease) { l.Holder.HandedBackAt = ago(age) }
}

func keyOfS1(f *rolelease.Facts) {
	f.Key = &rolelease.SuspendedRole{Role: architect, Session: "s1", Process: "p1", Principal: "ann", Owner: "watch-1", Sees: seeing("ACME"), Epoch: oldEpoch + 3, Mark: "mark-5"}
}

const live = 300 * time.Second

func leaseless() rolelease.Lease { return rolelease.Lease{Role: architect} }

func onlyGap() rolelease.Lease { return rolelease.Lease{Role: architect, GapAt: ago(minute)} }

var states = map[string]rolelease.Facts{
	"no lease":                                 facts(leaseless()),
	"a lease that only notes a gap":            facts(onlyGap()),
	"released":                                 facts(released(ago(minute), time.Time{})),
	"live":                                     facts(heldBy(), seen(0)),
	"seen 300 s ago":                           facts(heldBy(), seen(live)),
	"seen 301 s ago":                           facts(heldBy(), seen(301*time.Second)),
	"seen 2 h ago":                             facts(heldBy(), seen(2*time.Hour)),
	"no presence":                              facts(heldBy()),
	"no presence, store 300 s old":             facts(heldBy(), storeAge(live)),
	"no presence, store 301 s old":             facts(heldBy(), storeAge(301*time.Second)),
	"presence unread":                          facts(heldBy(), noPresenceAnswer),
	"handed back 299 s ago, live":              facts(heldBy(handedBack(299*time.Second)), seen(0)),
	"handed back 300 s ago, live":              facts(heldBy(handedBack(live)), seen(0)),
	"suspended":                                facts(heldBy(), suspended),
	"suspended, seen now":                      facts(heldBy(), suspended, seen(0)),
	"suspended, presence unread":               facts(heldBy(), suspended, noPresenceAnswer),
	"suspended, handed back 1 h ago":           facts(heldBy(handedBack(time.Hour)), suspended),
	"mark ended just now":                      facts(heldBy(), markEnded(time.Second)),
	"mark ended just now, live":                facts(heldBy(), markEnded(time.Second), seen(0)),
	"mark ended just now, handed back 1 h ago": facts(heldBy(handedBack(time.Hour)), markEnded(time.Second)),
	"mark ended 300 s ago":                     facts(heldBy(), markEnded(live)),
	"mark unknown, live":                       facts(heldBy(), markUnknown, seen(0)),
	"mark unknown, no presence":                facts(heldBy(), markUnknown),
	"mark unknown, seen 301 s ago":             facts(heldBy(), markUnknown, seen(301*time.Second)),
	"mark ended 100 s ago, seen 99 s ago":      facts(heldBy(), markEnded(100*time.Second), seen(99*time.Second)),
	"mark ended 100 s ago, seen 101 s ago":     facts(heldBy(), markEnded(100*time.Second), seen(101*time.Second)),
	"late end, stored 299 s ago":               facts(heldBy(), endStored(time.Hour, 299*time.Second)),
	"late end, stored 300 s ago":               facts(heldBy(), endStored(time.Hour, live)),
	"late end, seen before both times":         facts(heldBy(), endStored(3*minute, minute), seen(4*minute)),
	"late end, seen between the times":         facts(heldBy(), endStored(3*minute, minute), seen(2*minute)),
	"late end, seen when it ended":             facts(heldBy(), endStored(3*minute, minute), seen(3*minute)),
	"late end, seen when it was stored":        facts(heldBy(), endStored(3*minute, minute), seen(minute)),
	"mark ended 100 s ago, seen then":          facts(heldBy(), markEnded(100*time.Second), seen(100*time.Second)),
	"late end, seen after both times":          facts(heldBy(), endStored(3*minute, minute), seen(30*time.Second)),
	"late end, seen 30 min ago, between":       facts(heldBy(), endStored(time.Hour, minute), seen(30*minute)),
	"early end, seen between the times":        facts(heldBy(), endStored(minute, 3*minute), seen(2*minute)),
	"key, late end, stored 299 s ago":          facts(leaseless(), keyOfS1, endStored(time.Hour, 299*time.Second)),
	"key, late end, stored 300 s ago":          facts(leaseless(), keyOfS1, endStored(time.Hour, live)),
	"mark unknown, handed back 1 h, live":      facts(heldBy(handedBack(time.Hour)), markUnknown, seen(0)),
	"key, suspended":                           facts(leaseless(), keyOfS1, suspended),
	"key over a gap, suspended":                facts(onlyGap(), keyOfS1, suspended),
	"key, mark unknown":                        facts(leaseless(), keyOfS1, markUnknown),
	"key, mark ended 299 s ago":                facts(leaseless(), keyOfS1, markEnded(299*time.Second)),
	"key, mark ended 299 s ago, live":          facts(leaseless(), keyOfS1, markEnded(299*time.Second), seen(0)),
	"key, mark ended 300 s ago":                facts(leaseless(), keyOfS1, markEnded(live)),
	"key, no mark":                             facts(leaseless(), keyOfS1),
	"key, no mark, noted 299 s ago":            facts(leaseless(), noted(299*time.Second)),
	"key, no mark, noted 300 s ago":            facts(leaseless(), noted(live)),
	"key and lease of one, no mark":            facts(heldBy(), keyOfS1),
	"key and lease of one, noted 300 s ago":    facts(heldBy(), noted(live)),
	"writer away, seen 300 s ago":              facts(heldBy(), writerAway, seen(live)),
	"writer away, seen 301 s ago":              facts(heldBy(), writerAway, seen(301*time.Second)),
	"writer away, no presence":                 facts(heldBy(), writerAway),
	"writer away, no context, seen 301 s ago":  facts(heldBy(noContext), writerAway, seen(301*time.Second)),
	"writer away, no context, no presence":     facts(heldBy(noContext), writerAway),
	"writer away, key, suspended":              facts(leaseless(), keyOfS1, writerAway, suspended),
	"writer away, key, mark unknown":           facts(leaseless(), keyOfS1, writerAway, markUnknown),
	"writer away, key, mark ended 299 s ago":   facts(leaseless(), keyOfS1, writerAway, markEnded(299*time.Second)),
	"writer away, key, mark ended 300 s ago":   facts(leaseless(), keyOfS1, writerAway, markEnded(live)),
	"claimed 119 s ago, no presence":           facts(heldBy(claimed(119 * time.Second))),
	"claimed 120 s ago, no presence":           facts(heldBy(claimed(120 * time.Second))),
	"claimed 119 s ago, seen 10 min ago":       facts(heldBy(claimed(119*time.Second)), seen(10*minute)),
	"claimed 120 s ago, seen 10 min ago":       facts(heldBy(claimed(120*time.Second)), seen(10*minute)),
	"claimed 119 s ago, seen 300 s ago":        facts(heldBy(claimed(119*time.Second)), seen(live)),
	"key of a former holder, released":         facts(released(ago(minute), time.Time{}), keyOfS1),
	"key and lease of one, suspended":          facts(heldBy(), keyOfS1, suspended),
}

func table(t *testing.T, columns []string, lines map[string][]string, check func(t *testing.T, f rolelease.Facts, column, want string)) {
	t.Helper()
	for state, f := range states {
		words, ok := lines[state]
		if !ok || len(words) != len(columns) {
			t.Errorf("state %q has %d words, and there are %d columns", state, len(words), len(columns))
			continue
		}
		for i, column := range columns {
			t.Run(state+"/"+column, func(t *testing.T) { check(t, f, column, words[i]) })
		}
	}
	for state := range lines {
		if _, ok := states[state]; !ok {
			t.Errorf("there is no state %q", state)
		}
	}
}

func private(string) rolelease.Answer { return rolelease.No }

func nobodyKnows(string) rolelease.Answer { return rolelease.Unknown }

func everyoneSees(string) rolelease.Answer { return rolelease.Yes }

func session(id string, projects ...string) rolelease.Caller {
	return rolelease.Caller{Kind: rolelease.CallerSession, Principal: "ann", Session: id, Context: ctxB, Projects: projects}
}
