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

func writerAway(f *rolelease.Facts) { f.Presence.WriterAway = true }

func noContext(l *rolelease.Lease) { l.Holder.Context = "" }

func claimed(age time.Duration) func(*rolelease.Lease) {
	return func(l *rolelease.Lease) { l.Holder.ClaimedAt = ago(age) }
}

func handedBack(age time.Duration) func(*rolelease.Lease) {
	return func(l *rolelease.Lease) { l.Holder.HandedBackAt = ago(age) }
}

const live = 300 * time.Second

func leaseless() rolelease.Lease { return rolelease.Lease{Role: architect} }

func onlyGap() rolelease.Lease { return rolelease.Lease{Role: architect, GapAt: ago(minute)} }

var states = map[string]rolelease.Facts{
	"no lease":                                facts(leaseless()),
	"a lease that only notes a gap":           facts(onlyGap()),
	"released":                                facts(released(ago(minute), time.Time{})),
	"live":                                    facts(heldBy(), seen(0)),
	"seen 300 s ago":                          facts(heldBy(), seen(live)),
	"seen 301 s ago":                          facts(heldBy(), seen(301*time.Second)),
	"seen 2 h ago":                            facts(heldBy(), seen(2*time.Hour)),
	"no presence":                             facts(heldBy()),
	"no presence, store 300 s old":            facts(heldBy(), storeAge(live)),
	"no presence, store 301 s old":            facts(heldBy(), storeAge(301*time.Second)),
	"presence unread":                         facts(heldBy(), noPresenceAnswer),
	"handed back 299 s ago, live":             facts(heldBy(handedBack(299*time.Second)), seen(0)),
	"handed back 300 s ago, live":             facts(heldBy(handedBack(live)), seen(0)),
	"claimed 119 s ago, no presence":          facts(heldBy(claimed(119 * time.Second))),
	"claimed 120 s ago, no presence":          facts(heldBy(claimed(120 * time.Second))),
	"claimed 119 s ago, seen 10 min ago":      facts(heldBy(claimed(119*time.Second)), seen(10*minute)),
	"claimed 120 s ago, seen 10 min ago":      facts(heldBy(claimed(120*time.Second)), seen(10*minute)),
	"claimed 119 s ago, seen 300 s ago":       facts(heldBy(claimed(119*time.Second)), seen(live)),
	"writer away, seen 300 s ago":             facts(heldBy(), writerAway, seen(live)),
	"writer away, seen 301 s ago":             facts(heldBy(), writerAway, seen(301*time.Second)),
	"writer away, no presence":                facts(heldBy(), writerAway),
	"writer away, no context, seen 301 s ago": facts(heldBy(noContext), writerAway, seen(301*time.Second)),
	"writer away, no context, no presence":    facts(heldBy(noContext), writerAway),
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

func limited(id string, projects ...string) rolelease.Caller {
	by := session(id, projects...)
	by.Limited = true
	return by
}

func session(id string, projects ...string) rolelease.Caller {
	return rolelease.Caller{Kind: rolelease.CallerSession, Principal: "ann", Session: id, Context: ctxB, Projects: projects}
}
