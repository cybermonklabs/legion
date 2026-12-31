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
		"no lease":                            {"none", "none"},
		"a lease that only notes a gap":       {"none", "none"},
		"released":                            {"free", "free"},
		"live":                                {"live", "live"},
		"seen 300 s ago":                      {"live", "live"},
		"seen 301 s ago":                      {"unresponsive", "unresponsive"},
		"seen 2 h ago":                        {"gone", "gone"},
		"no presence":                         {"gone", "gone"},
		"no presence, store 300 s old":        {"wait", "wait"},
		"no presence, store 301 s old":        {"gone", "gone"},
		"presence unread":                     {"wait", "wait"},
		"handed back 299 s ago, live":         {"live", "live"},
		"handed back 300 s ago, live":         {"free", "free"},
		"suspended":                           {"unresponsive", "unresponsive"},
		"suspended, seen now":                 {"live", "live"},
		"suspended, presence unread":          {"wait", "wait"},
		"suspended, handed back 1 h ago":      {"unresponsive", "unresponsive"},
		"mark ended just now":                 {"gone", "gone"},
		"mark unknown, live":                  {"live", "live"},
		"mark unknown, no presence":           {"wait", "wait"},
		"mark unknown, handed back 1 h, live": {"wait", "wait"},
		"key, suspended":                      {"unresponsive", "none"},
		"key over a gap, suspended":           {"unresponsive", "none"},
		"key, mark unknown":                   {"wait", "none"},
		"key, mark ended 299 s ago":           {"gone", "none"},
		"key, mark ended 299 s ago, live":     {"live", "none"},
		"key, mark ended 300 s ago":           {"none", "none"},
		"key, no mark":                        {"none", "none"},
		"key of a former holder, released":    {"free", "free"},
		"key and lease of one, suspended":     {"unresponsive", "unresponsive"},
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
	forNobody := rolelease.Caller{Kind: rolelease.CallerListener, Principal: "listener", SeesAll: true}
	throughEdge, daemonThroughEdge := session("s2", "ACME"), daemon
	throughEdge.Ceiling, daemonThroughEdge.Ceiling = seeing("ACME"), seeing("ACME")
	secret := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing("PRIV") })
	projectless := heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing() })
	ofNoProject := heldBy(func(l *rolelease.Lease) { l.Role = rolelease.Role{Project: "_", Name: "reviewer"} })
	for _, row := range []struct {
		what   string
		lease  rolelease.Lease
		by     rolelease.Caller
		public rolelease.Public
		want   native.LeaseResult
	}{
		{"a session of its project", heldBy(), session("s2", "ACME"), private, native.LeaseResultLease},
		{"a session that works elsewhere", works, session("s2", "ACME"), private, native.LeaseResultNoLease},
		{"a session that works elsewhere, on a public project", works, session("s2", "ACME"), everyoneSees, native.LeaseResultLease},
		{"a session that works elsewhere, while nobody can say on what", works, session("s2", "ACME"), nobodyKnows, native.LeaseResultUnavailable},
		{"a session that names no project", projectless, session("s2", "ACME"), private, native.LeaseResultLease},
		{"a session that names no project, through an edge listener", projectless, throughEdge, everyoneSees, native.LeaseResultNoLease},
		{"a session of the project of a limited member's", heldBy(), limited(session("s2", "ACME")), everyoneSees, native.LeaseResultNoLease},
		{"a session that names no project, to a limited member's", projectless, limited(session("s2", "ACME")), everyoneSees, native.LeaseResultNoLease},
		{"the holder of a role with no project, to a limited member's", ofNoProject, limited(session("s2", "ACME")), everyoneSees, native.LeaseResultNoLease},
		{"a limited member's session, to itself", heldBy(), limited(session("s1", "ACME")), private, native.LeaseResultLease},
		{"a public project's role, to a limited member's session that does not name it", heldBy(), limited(session("s2", "CORE")), everyoneSees, native.LeaseResultNotAllowed},
		{"a session of the edge listener's project, through it", heldBy(), throughEdge, everyoneSees, native.LeaseResultLease},
		{"a session of a public project that the edge listener does not serve", works, throughEdge, everyoneSees, native.LeaseResultNoLease},
		{"a session of a private project that the edge listener does not serve", secret, throughEdge, private, native.LeaseResultNoLease},
		{"a session of a public project, to the daemon through an edge listener that does not serve it", works, daemonThroughEdge, everyoneSees, native.LeaseResultLease},
		{"a session of a private project, to the daemon through an edge listener that does not serve it", secret, daemonThroughEdge, private, native.LeaseResultLease},
		{"a session that names no project, to the daemon through an edge listener", projectless, daemonThroughEdge, everyoneSees, native.LeaseResultLease},
		{"Dispatch", works, dispatch, private, native.LeaseResultLease},
		{"the daemon of the project", works, daemon, private, native.LeaseResultLease},
		{"the daemon of the project, and nobody holds it", leaseless(), daemon, private, native.LeaseResultNoLease},
		{"the daemon of another project", heldBy(), elsewhere, everyoneSees, native.LeaseResultNotAllowed},
		{"a daemon, of a role with no project", ofNoProject, daemon, everyoneSees, native.LeaseResultNotAllowed},
		{"who does not see the role's project", heldBy(), session("s2", "CORE"), private, native.LeaseResultNotAllowed},
		{"who does not see it, and nobody holds it", leaseless(), session("s2", "CORE"), private, native.LeaseResultNotAllowed},
		{"while nobody can say", heldBy(), session("s2", "CORE"), nobodyKnows, native.LeaseResultUnavailable},
		{"a listener of every project that names nobody, of a private project", heldBy(), forNobody, private, native.LeaseResultNotAllowed},
		{"a listener of every project that names nobody, of a public one", heldBy(), forNobody, everyoneSees, native.LeaseResultLease},
		{"a listener of every project that names nobody, of a public one that nobody holds", leaseless(), forNobody, everyoneSees, native.LeaseResultNoLease},
	} {
		read := rolelease.ReadHolder(facts(row.lease), row.by, row.public)
		holder, wantHolder, wantEpoch := "", "", uint64(0)
		if read.Holder != nil {
			holder = read.Holder.Session
		}
		if row.want == native.LeaseResultLease {
			wantHolder, wantEpoch = "s1", oldEpoch
		}
		if read.Result != row.want || holder != wantHolder || read.HolderEpoch != wantEpoch {
			t.Errorf("%s: %+v with holder %+v", row.what, read, read.Holder)
		}
	}
}

// TestAListenerReachesNoRoleOutsideItsCeiling calls about a held role through a listener that does not serve the
// role's project. Each caller would see the role without the ceiling.
func TestAListenerReachesNoRoleOutsideItsCeiling(t *testing.T) {
	f := facts(heldBy(), seen(0))
	for what, by := range map[string]rolelease.Caller{
		"a session whose token names the project":   session("s1", "ACME"),
		"a session that sees every public project":  session("s1"),
		"a caller that sees every project":          {Kind: rolelease.CallerDispatch, Principal: "dispatch", SeesAll: true},
		"a daemon of the project":                   {Kind: rolelease.CallerDaemon, Principal: "acme", Projects: []string{"ACME"}},
		"an unnamed sender of every public project": {Kind: rolelease.CallerUnnamed},
		"a listener that names nobody":              {Kind: rolelease.CallerListener, SeesAll: true},
	} {
		by.Ceiling = seeing("CORE")
		for _, project := range []string{"ACME", "_"} {
			if got := by.Sees(project, everyoneSees); got != rolelease.No {
				t.Errorf("%s sees project %s: %v", what, project, got)
			}
		}
		if got := by.Sees("CORE", everyoneSees); got != rolelease.Yes {
			t.Errorf("%s does not see the listener's own project: %v", what, got)
		}
		for _, mode := range []string{soft, hard} {
			d := rolelease.Claim(rolelease.ClaimInput{Facts: f, By: by, Public: everyoneSees, Ask: native.RoleClaimRequest{ClientInstanceID: "p1", Mode: mode}})
			if d.Answer.Reason != native.RoleClaimRefusalNotAllowed || d.Answer.Holder != nil || d.Next != nil || d.Link != nil || d.DropKey {
				t.Errorf("a %s claim of %s: %+v", mode, what, d)
			}
		}
		for _, mode := range []string{native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack} {
			if d := rolelease.Release(f, by, oldEpoch, mode); d.Answer.Result != native.RoleEndResultUnavailable || d.Next != nil || d.DropKey {
				t.Errorf("a %s of %s: %+v", mode, what, d)
			}
		}
		if read := rolelease.ReadHolder(f, by, everyoneSees); read.Result != native.LeaseResultNotAllowed || read.Holder != nil {
			t.Errorf("a read of %s: %+v", what, read)
		}
		for _, found := range []bool{false, true} {
			in := sending(t, f, fromSession)
			in.By, in.Public, in.Found = by, everyoneSees, found
			if d := rolelease.Send(in); d.Answer != (rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendNotInProject}) || d.Store || d.Record != nil {
				t.Errorf("a send of %s, stored before: %t: %+v", what, found, d)
			}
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
