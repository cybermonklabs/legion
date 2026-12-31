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

func takes(modes ...string) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) { f.Presence.Takes = rolelease.Modes{Known: true, Names: modes} }
}

func storeAge(age time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) { f.Presence.Since = ago(age) }
}

func noPresenceAnswer(f *rolelease.Facts) { f.Presence = rolelease.Presence{} }

func suspended(f *rolelease.Facts) {
	f.Mark = rolelease.Mark{Stands: rolelease.Yes, ID: "mark-5"}
}

func markUnknown(f *rolelease.Facts) { f.Mark = rolelease.Mark{} }

func markEnded(age time.Duration) func(*rolelease.Facts) {
	return func(f *rolelease.Facts) { f.Mark = rolelease.Mark{Stands: rolelease.No, EndedAt: ago(age)} }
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
	"no lease":                            facts(leaseless()),
	"a lease that only notes a gap":       facts(onlyGap()),
	"released":                            facts(released(ago(minute), time.Time{})),
	"live":                                facts(heldBy(), seen(0)),
	"seen 300 s ago":                      facts(heldBy(), seen(live)),
	"seen 301 s ago":                      facts(heldBy(), seen(301*time.Second)),
	"seen 2 h ago":                        facts(heldBy(), seen(2*time.Hour)),
	"no presence":                         facts(heldBy()),
	"no presence, store 300 s old":        facts(heldBy(), storeAge(live)),
	"no presence, store 301 s old":        facts(heldBy(), storeAge(301*time.Second)),
	"presence unread":                     facts(heldBy(), noPresenceAnswer),
	"handed back 299 s ago, live":         facts(heldBy(handedBack(299*time.Second)), seen(0)),
	"handed back 300 s ago, live":         facts(heldBy(handedBack(live)), seen(0)),
	"suspended":                           facts(heldBy(), suspended),
	"suspended, seen now":                 facts(heldBy(), suspended, seen(0)),
	"suspended, presence unread":          facts(heldBy(), suspended, noPresenceAnswer),
	"suspended, handed back 1 h ago":      facts(heldBy(handedBack(time.Hour)), suspended),
	"mark ended just now":                 facts(heldBy(), markEnded(time.Second)),
	"mark unknown, live":                  facts(heldBy(), markUnknown, seen(0)),
	"mark unknown, no presence":           facts(heldBy(), markUnknown),
	"mark unknown, handed back 1 h, live": facts(heldBy(handedBack(time.Hour)), markUnknown, seen(0)),
	"key, suspended":                      facts(leaseless(), keyOfS1, suspended),
	"key over a gap, suspended":           facts(onlyGap(), keyOfS1, suspended),
	"key, mark unknown":                   facts(leaseless(), keyOfS1, markUnknown),
	"key, mark ended 299 s ago":           facts(leaseless(), keyOfS1, markEnded(299*time.Second)),
	"key, mark ended 299 s ago, live":     facts(leaseless(), keyOfS1, markEnded(299*time.Second), seen(0)),
	"key, mark ended 300 s ago":           facts(leaseless(), keyOfS1, markEnded(live)),
	"key, no mark":                        facts(leaseless(), keyOfS1),
	"key of a former holder, released":    facts(released(ago(minute), time.Time{}), keyOfS1),
	"key and lease of one, suspended":     facts(heldBy(), keyOfS1, suspended),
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

func limited(by rolelease.Caller) rolelease.Caller {
	by.Limited = true
	return by
}
