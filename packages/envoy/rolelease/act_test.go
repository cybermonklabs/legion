package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// TestWhoHoldsTheRole reads the holder. In its table "free" is a lease that names nobody, and "none" is
// no lease.
func TestWhoHoldsTheRole(t *testing.T) {
	columns := []string{"another session", "the holder"}
	lines := map[string][]string{
		"no lease":                                 {"none", "none"},
		"a lease that only notes a gap":            {"none", "none"},
		"released":                                 {"free", "free"},
		"live":                                     {"live", "live"},
		"seen 300 s ago":                           {"live", "live"},
		"seen 301 s ago":                           {"unresponsive", "unresponsive"},
		"seen 2 h ago":                             {"gone", "gone"},
		"no presence":                              {"gone", "gone"},
		"no presence, store 300 s old":             {"wait", "wait"},
		"no presence, store 301 s old":             {"gone", "gone"},
		"presence unread":                          {"wait", "wait"},
		"handed back 299 s ago, live":              {"live", "live"},
		"handed back 300 s ago, live":              {"free", "free"},
		"suspended":                                {"unresponsive", "unresponsive"},
		"suspended, seen now":                      {"live", "live"},
		"suspended, presence unread":               {"wait", "wait"},
		"suspended, handed back 1 h ago":           {"unresponsive", "unresponsive"},
		"mark ended just now":                      {"wait", "wait"},
		"late end, stored 299 s ago":               {"wait", "wait"},
		"mark unknown, live":                       {"live", "live"},
		"mark unknown, seen 301 s ago":             {"wait", "wait"},
		"mark ended 100 s ago, seen 99 s ago":      {"live", "live"},
		"late end, seen after both times":          {"live", "live"},
		"mark ended 100 s ago, seen 101 s ago":     {"wait", "wait"},
		"late end, seen before both times":         {"wait", "wait"},
		"late end, seen between the times":         {"wait", "wait"},
		"late end, seen when it ended":             {"wait", "wait"},
		"late end, seen when it was stored":        {"wait", "wait"},
		"mark ended 100 s ago, seen then":          {"wait", "wait"},
		"late end, seen 30 min ago, between":       {"wait", "wait"},
		"early end, seen between the times":        {"wait", "wait"},
		"mark unknown, no presence":                {"wait", "wait"},
		"mark unknown, handed back 1 h, live":      {"wait", "wait"},
		"key, suspended":                           {"unresponsive", "none"},
		"key over a gap, suspended":                {"unresponsive", "none"},
		"key, mark unknown":                        {"wait", "none"},
		"key, mark ended 299 s ago":                {"wait", "none"},
		"key, late end, stored 299 s ago":          {"wait", "none"},
		"key, mark ended 299 s ago, live":          {"live", "none"},
		"key, mark ended 300 s ago":                {"none", "none"},
		"key, late end, stored 300 s ago":          {"none", "none"},
		"key, no mark":                             {"wait", "none"},
		"mark ended just now, live":                {"live", "live"},
		"mark ended just now, handed back 1 h ago": {"free", "free"},
		"mark ended 300 s ago":                     {"gone", "gone"},
		"late end, stored 300 s ago":               {"gone", "gone"},
		"key, no mark, noted 299 s ago":            {"wait", "none"},
		"key, no mark, noted 300 s ago":            {"none", "none"},
		"key and lease of one, no mark":            {"wait", "wait"},
		"key and lease of one, noted 300 s ago":    {"gone", "gone"},
		"writer away, seen 300 s ago":              {"live", "live"},
		"writer away, seen 301 s ago":              {"wait", "wait"},
		"writer away, no presence":                 {"wait", "wait"},
		"writer away, no context, seen 301 s ago":  {"unresponsive", "unresponsive"},
		"writer away, no context, no presence":     {"gone", "gone"},
		"writer away, key, suspended":              {"wait", "none"},
		"writer away, key, mark unknown":           {"wait", "none"},
		"writer away, key, mark ended 299 s ago":   {"wait", "none"},
		"writer away, key, mark ended 300 s ago":   {"none", "none"},
		"claimed 119 s ago, no presence":           {"wait", "wait"},
		"claimed 120 s ago, no presence":           {"gone", "gone"},
		"claimed 119 s ago, seen 10 min ago":       {"wait", "wait"},
		"claimed 120 s ago, seen 10 min ago":       {"unresponsive", "unresponsive"},
		"claimed 119 s ago, seen 300 s ago":        {"live", "live"},
		"key of a former holder, released":         {"free", "free"},
		"key and lease of one, suspended":          {"unresponsive", "unresponsive"},
	}
	table(t, columns, lines, func(t *testing.T, f rolelease.Facts, column, want string) {
		by := session("s2", "ACME")
		if column == "the holder" {
			by = session("s1", "ACME")
		}
		read := rolelease.ReadHolder(f, by, private)
		if _, err := native.EncodeRoleLeaseRead(read); err != nil {
			t.Errorf("%+v: %v", read, err)
		}
		epoch := f.Lease.Epoch
		if f.Lease.None() && f.Key != nil {
			epoch = f.Key.Epoch
		}
		switch want {
		case "none":
			if read.Result != native.LeaseResultNoLease {
				t.Errorf("%+v", read)
			}
		case "wait":
			if read.Result != native.LeaseResultUnavailable {
				t.Errorf("%+v", read)
			}
		case "free":
			if read.Result != native.LeaseResultLease || read.Holder != nil || read.HolderEpoch != epoch {
				t.Errorf("%+v with holder %+v", read, read.Holder)
			}
		default:
			if read.Result != native.LeaseResultLease || read.Holder == nil || read.Holder.Session != "s1" || string(read.Holder.HolderState) != want || read.HolderEpoch != epoch {
				t.Errorf("%+v with holder %+v", read, read.Holder)
			}
		}
	})
}

func TestTheHolderIsNamedOnlyToWhoSeesIt(t *testing.T) {
	works := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing("CORE") })
	dispatch := rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch", SeesAll: true}
	daemon := rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "daemon", Projects: []string{"ACME"}}
	elsewhere := rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "daemon", Projects: []string{"CORE"}}
	for _, row := range []struct {
		what   string
		lease  rolelease.Lease
		by     rolelease.Caller
		public rolelease.Public
		want   native.LeaseResult
	}{
		{"a session of its project", heldBy(), session("s2", "ACME"), private, native.LeaseResultLease},
		{"a session that works elsewhere", works, session("s2", "ACME"), private, native.LeaseResultNoLease},
		{"Dispatch", works, dispatch, private, native.LeaseResultLease},
		{"the daemon of the project", works, daemon, private, native.LeaseResultLease},
		{"the daemon of the project, and nobody holds it", leaseless(), daemon, private, native.LeaseResultNoLease},
		{"the daemon of another project", heldBy(), elsewhere, everyoneSees, native.LeaseResultNotAllowed},
		{"who does not see the role's project", heldBy(), session("s2", "CORE"), private, native.LeaseResultNotAllowed},
		{"who does not see it, and nobody holds it", leaseless(), session("s2", "CORE"), private, native.LeaseResultNotAllowed},
		{"while nobody can say", heldBy(), session("s2", "CORE"), nobodyKnows, native.LeaseResultUnavailable},
		{"the holder itself, which no longer sees the project", heldBy(), session("s1", "CORE"), private, native.LeaseResultLease},
		{"the holder itself, while nobody can say", heldBy(), session("s1", "CORE"), nobodyKnows, native.LeaseResultLease},
		{"who no longer sees it and gave the role back", heldBy(handedBack(live)), session("s1", "CORE"), private, native.LeaseResultNotAllowed},
	} {
		read := rolelease.ReadHolder(facts(row.lease), row.by, row.public)
		if read.Result != row.want || read.Holder != nil && row.want != native.LeaseResultLease {
			t.Errorf("%s: %+v", row.what, read)
		}
	}
}

func TestALostLeaseIsNoWordOnTheRoleUntilItsAgentCanHaveClaimedAgain(t *testing.T) {
	daemon := rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "daemon", Projects: []string{"ACME"}}
	for _, row := range []struct {
		what  string
		by    rolelease.Caller
		lost  time.Time
		lease rolelease.Lease
		want  native.LeaseResult
	}{
		{"a daemon within one live window", daemon, ago(300*time.Second - 1), leaseless(), native.LeaseResultUnavailable},
		{"a daemon after it", daemon, ago(300 * time.Second), leaseless(), native.LeaseResultNoLease},
		{"a daemon, of a role that is claimed again", daemon, ago(minute), heldBy(), native.LeaseResultLease},
		{"a daemon, of a role that was released since", daemon, ago(minute), released(ago(0), time.Time{}), native.LeaseResultLease},
		{"a session, which claims again on this word", session("s1", "ACME"), ago(minute), leaseless(), native.LeaseResultNoLease},
	} {
		f := facts(row.lease)
		f.LeasesLostAt = row.lost
		if read := rolelease.ReadHolder(f, row.by, private); read.Result != row.want {
			t.Errorf("%s: %+v, want %s", row.what, read, row.want)
		}
	}
}

func TestWhenALeaseThatWasSeenMayBeGone(t *testing.T) {
	const day = 24 * time.Hour
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	held := func(claimed, back, gone time.Time) rolelease.Lease {
		return rolelease.Lease{Epoch: 1, Holder: &rolelease.Holder{ClaimedAt: claimed, HandedBackAt: back}, GoneAt: gone}
	}
	never := time.Time{}
	for name, row := range map[string]struct {
		lease rolelease.Lease
		lost  time.Time
		want  bool
	}{
		"released for 72 hours by another clock":       {rolelease.Lease{Epoch: 1, ReleasedAt: ago(72*time.Hour - 20*time.Second)}, never, true},
		"released for less":                            {rolelease.Lease{Epoch: 1, ReleasedAt: ago(72*time.Hour - 21*time.Second)}, never, false},
		"released long ago, with a gap since":          {rolelease.Lease{Epoch: 1, ReleasedAt: ago(90 * time.Hour), GapAt: ago(time.Hour)}, never, false},
		"a gap alone, 72 hours old":                    {rolelease.Lease{GapAt: ago(72 * time.Hour)}, never, true},
		"held by a session that is gone for 30 days":   {held(ago(40*day), never, ago(30*day-20*time.Second)), never, true},
		"held by a session that is gone for less":      {held(ago(40*day), never, ago(30*day-21*time.Second)), never, false},
		"held for a year":                              {held(ago(365*day), never, never), never, false},
		"held since before a loss":                     {held(ago(2*time.Hour), never, never), ago(time.Hour), true},
		"held since after a loss":                      {held(ago(time.Hour), never, never), ago(2 * time.Hour), false},
		"held since a moment after a loss":             {held(ago(time.Hour-20*time.Second), never, never), ago(time.Hour), true},
		"held since 21 seconds after a loss":           {held(ago(time.Hour-21*time.Second), never, never), ago(time.Hour), false},
		"held since before a loss, handed back since":  {held(ago(3*time.Hour), ago(time.Hour), never), ago(2 * time.Hour), false},
		"held since before a loss, with a gap since":   {held(ago(3*time.Hour), never, never).WithGap(ago(time.Hour)), ago(2 * time.Hour), true},
		"released before a loss":                       {rolelease.Lease{Epoch: 1, ReleasedAt: ago(2 * time.Hour)}, ago(time.Hour), true},
		"released after a loss":                        {rolelease.Lease{Epoch: 1, ReleasedAt: ago(time.Hour)}, ago(2 * time.Hour), false},
		"claimed after a loss, and no time of release": {rolelease.Lease{Epoch: uint64(ago(time.Hour).UnixMicro())}, ago(2 * time.Hour), false},
	} {
		if got := row.lease.MayBeGone(now, row.lost); got != row.want {
			t.Errorf("%s: a lease may be gone: %v, want %v", name, got, row.want)
		}
	}
}

func TestALeaseEndsAfterItsHolderWent(t *testing.T) {
	const day = 24 * time.Hour
	goneSince := func(age time.Duration) func(*rolelease.Lease) {
		return func(l *rolelease.Lease) { l.GoneAt = ago(age) }
	}
	for _, row := range []struct {
		what string
		f    rolelease.Facts
		mail bool
		tidy rolelease.Tidy
		gone time.Time
	}{
		{"no lease", facts(leaseless()), false, rolelease.Keep, time.Time{}},
		{"a gap of 72 h", facts(rolelease.Lease{Role: architect, GapAt: ago(72 * time.Hour)}), false, rolelease.Delete, time.Time{}},
		{"a younger gap", facts(rolelease.Lease{Role: architect, GapAt: ago(72*time.Hour - 1)}), false, rolelease.Keep, time.Time{}},
		{"released 72 h ago", facts(released(ago(72*time.Hour), time.Time{})), false, rolelease.Delete, time.Time{}},
		{"released 72 h ago with a later gap", facts(released(ago(72*time.Hour), ago(minute))), false, rolelease.Keep, time.Time{}},
		{"released later than its gap", facts(released(ago(minute), ago(80*time.Hour))), false, rolelease.Keep, time.Time{}},
		{"a holder at work", facts(heldBy(), seen(0)), false, rolelease.Keep, time.Time{}},
		{"a silent one", facts(heldBy(), seen(10*minute)), false, rolelease.Keep, time.Time{}},
		{"first found gone", facts(heldBy()), false, rolelease.Write, now},
		{"found gone again", facts(heldBy(goneSince(day))), false, rolelease.Keep, ago(day)},
		{"gone for 30 days", facts(heldBy(goneSince(30 * day))), false, rolelease.Delete, time.Time{}},
		{"gone a moment less", facts(heldBy(goneSince(30*day - 1))), false, rolelease.Keep, ago(30*day - 1)},
		{"gone for 30 days, and mail waits", facts(heldBy(goneSince(30 * day))), true, rolelease.Keep, ago(30 * day)},
		{"gone for 30 days, and its mark stands", facts(heldBy(goneSince(30*day)), suspended), false, rolelease.Write, time.Time{}},
		{"gone for 30 days, and nobody knows its mark", facts(heldBy(goneSince(30*day)), markUnknown), false, rolelease.Keep, ago(30 * day)},
		{"back after 29 days", facts(heldBy(goneSince(29*day)), seen(minute)), false, rolelease.Write, time.Time{}},
		{"gone for 30 days, and the presences are lost", facts(heldBy(goneSince(30*day)), storeAge(minute)), false, rolelease.Keep, ago(30 * day)},
		{"gone, and its mark has just ended", facts(heldBy(), markEnded(minute)), false, rolelease.Keep, time.Time{}},
		{"gone, and the writer of the presences is away", facts(heldBy(), writerAway), false, rolelease.Keep, time.Time{}},
		{"suspended for the first time", facts(heldBy(), suspended), false, rolelease.Keep, time.Time{}},
	} {
		next, tidy := rolelease.TidyLease(row.f, row.mail)
		if tidy != row.tidy {
			t.Errorf("%s: %v, want %v", row.what, tidy, row.tidy)
		} else if tidy != rolelease.Delete && !next.GoneAt.Equal(row.gone) {
			t.Errorf("%s: gone since %v, want %v", row.what, next.GoneAt, row.gone)
		}
	}
}
