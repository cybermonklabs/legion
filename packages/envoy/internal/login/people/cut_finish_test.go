package people_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func resolveCuts(t *testing.T, a applying, numbers []int64) people.Resolution {
	t.Helper()
	open, err := (ends.Store{Pool: a.store.Pool, Schema: a.store.Schema}).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	open = slices.DeleteFunc(open, func(row ends.Row) bool { return !slices.Contains(numbers, row.Number) })
	reads := 0
	resolved, err := a.store.Resolve(t.Context(), open, &people.Access{Keys: a.keys}, authorityReader(a, &reads), cutLabel, isPersonCutLabel)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func (a applying) finish(t *testing.T, resolved people.Resolution, numbers ...int64) {
	t.Helper()
	before := a.heldRow(t)
	if err := a.store.FinishCuts(t.Context(), resolved, numbers); err != nil {
		t.Fatal(err)
	}
	if after := a.heldRow(t); after != before {
		t.Fatalf("the end of the cut %v changed the session's list from %s to %s", numbers, before, after)
	}
}

func (a applying) heldRow(t *testing.T) string {
	t.Helper()
	return scalar[string](t, a.store.Pool, `select row_to_json(held)::text from session_lists held where session = 'session'`)
}

func (a applying) requireFinished(t *testing.T, number int64, want bool, when string) {
	t.Helper()
	if finished := scalar[bool](t, a.store.Pool, `select finished_at is not null from nats_cuts where number = $1`, number); finished != want {
		t.Fatalf("%s the row %d is finished: %t, want %t", when, number, finished, want)
	}
}

func TestLateCutCompletionLeavesCurrentAuthorityAlone(t *testing.T) {
	t.Parallel()
	full, private := lossBody(t, accesswire.Public, nil, nil), lossBody(t, accesswire.Private, nil, nil)
	const lostP = "person:lost@example.com"
	t.Run("loss-regain-loss", func(t *testing.T) {
		t.Parallel()
		a := applyFixture(t, false)
		apply(t, a, 10, full)
		first := holdAuthority(t, a, "session", lostP, []string{"P", "Q"}, rights.MemberFull)
		firstLoss := apply(t, a, 11, private).Cuts[0]
		proof := resolveCuts(t, a, []int64{firstLoss})

		apply(t, a, 12, full)
		a.finish(t, proof, firstLoss)
		a.requireFinished(t, firstLoss, false, "once P is back, by an answer from before,")

		renewed, differs, err := (sessionlist.Store{Pool: a.store.Pool, Schema: a.store.Schema}).Hold(t.Context(), "session",
			sessionlist.List{Access: rights.ScopeNamed, Projects: []string{"Q"}, Omitted: []string{"P"}, Identity: lostP, Member: rights.MemberFull}, time.Minute)
		if err != nil || differs != nil || renewed == first {
			t.Fatalf("the renewed list = %q, %q, %v; want another id than %q", renewed, differs, err, first)
		}
		secondLoss := apply(t, a, 13, private).Cuts[0]
		a.finish(t, proof, firstLoss, secondLoss)
		a.requireFinished(t, secondLoss, false, "by an answer about the first loss")
	})
	t.Run("same-id-and-end-and-a-confirmation", func(t *testing.T) {
		t.Parallel()
		a := applyFixture(t, false)
		apply(t, a, 10, full)
		id := holdAuthority(t, a, "session", lostP, []string{"P", "Q"}, rights.MemberFull)
		loss := apply(t, a, 11, private).Cuts[0]
		proof := resolveCuts(t, a, []int64{loss})
		before := a.heldRow(t)
		again, differs, err := (sessionlist.Store{Pool: a.store.Pool, Schema: a.store.Schema}).Hold(t.Context(), "session",
			sessionlist.List{Access: rights.ScopeNamed, Identity: lostP, Projects: []string{"P", "Q"}, Member: rights.MemberFull}, time.Minute)
		if err != nil || differs != nil || again != id {
			t.Fatalf("the shorter renewal = %q, %q, %v; want the same id %q", again, differs, err, id)
		}
		var ends, previousEnds time.Time
		if err := a.store.Pool.QueryRow(t.Context(), `select ends_at, ($1::jsonb->>'ends_at')::timestamptz from session_lists where session = 'session'`, before).Scan(&ends, &previousEnds); err != nil || !ends.Equal(previousEnds) {
			t.Fatalf("the shorter renewal changed the greatest expiry from %s to %s: %v", previousEnds, ends, err)
		}
		apply(t, a, 11, private)
		a.finish(t, proof, loss)
		a.requireFinished(t, loss, true, "after a confirmation of the same rights")
	})
	t.Run("lost-contact-and-a-fresh-confirmation", func(t *testing.T) {
		t.Parallel()
		a := applyFixture(t, false)
		apply(t, a, 10, private)
		holdAuthority(t, a, "session", "person:kept@example.com", []string{"P"}, rights.MemberFull)
		lost := a.loseContact(t)
		proof := resolveCuts(t, a, []int64{lost})
		apply(t, a, 10, private)
		holdAuthority(t, a, "session", "person:kept@example.com", []string{"P"}, rights.MemberFull)
		a.finish(t, proof, lost)
		a.requireFinished(t, lost, false, "once Dispatch has confirmed the same list, by an answer from before,")
		a.finish(t, resolveCuts(t, a, []int64{lost}), lost)
		a.requireFinished(t, lost, true, "by an answer from after the confirmation")
	})
}

func (a applying) loseContact(t *testing.T) int64 {
	t.Helper()
	execute(t, a.store.Pool, `update dispatch_access_state set contact_at = contact_at - interval '601 seconds', begun_contact_at = begun_contact_at - interval '601 seconds'`)
	lost, err := a.store.ExpireContact(t.Context())
	if err != nil || len(lost) != 1 {
		t.Fatalf("the loss of the contact = %v, %v; want one row", lost, err)
	}
	return lost[0]
}

func TestALostContactAndAFirstListReachTheOldPathByThePersonAlone(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]accesswire.ProjectState{"P-is-private": accesswire.Private, "every-project-is-public": accesswire.Public} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireWholeListCuts(t, state)
		})
	}
}

func requireWholeListCuts(t *testing.T, state accesswire.ProjectState) {
	t.Helper()
	a, private := applyFixture(t, false), state == accesswire.Private
	limited := lossBody(t, state, []string{"limited@example.com"}, []string{"held@example.com"})
	firstList := apply(t, a, 10, limited).Cuts[0]
	native := func(person string, projects ...string) []string {
		id := holdAuthority(t, a, "native-"+person, "person:"+person+"@example.com", projects, rights.MemberFull)
		return []string{cutLabel("person", person+"@example.com"), cutLabel("list", id)}
	}
	old := func(person string) []string {
		return []string{cutLabel("person", person+"@example.com"), cutLabel("path", "known-legacy")}
	}
	onNative := func(person string, more ...string) []string {
		return append([]string{cutLabel("person", person+"@example.com"), cutLabel("path", "native-path")}, more...)
	}
	holdsNone := cutLabel("list", people.NoList)
	machine := []string{cutLabel("service", "example-fleet"), cutLabel("list", holdAuthority(t, a, "machine", "service:example-fleet", []string{"Q"}, rights.MemberUnknown))}
	under := func(person string) []string {
		return append(slices.Clone(machine), cutLabel("hold", person+"@example.com"))
	}
	connections := map[string]struct {
		user                string
		labels              []string
		byList, byNoContact bool
	}{
		"P-kept":                    {"session/native-kept", native("kept", "P"), false, private},
		"P-not-allowed":             {"session/native-lost", native("lost", "P"), private, private},
		"public-Q-alone":            {"session/native-other", native("other", "Q"), false, false},
		"limited":                   {"session/native-limited", native("limited"), true, true},
		"unknown-list":              {"session/unknown", []string{cutLabel("person", "kept@example.com"), cutLabel("list", "unknown")}, true, true},
		"old-path-of-a-full-member": {"session/old-path", old("other"), false, false},
		"old-path-without-kind-loses-a-current-limit-as-full": {"session/old-path", old("limited"), true, true},
		"old-path-limited-kind-keeps-its-membership":          {"session/old-path", append(old("limited"), cutLabel("member", "limited")), false, true},
		"old-path-of-a-held-person":                           {"session/old-path", old("held"), true, true},
		"old-program-on-native":                               {"session/old-program", onNative("other", holdsNone, cutLabel("member", "full")), false, false},
		"old-program-on-native-of-an-outsider":                {"session/old-program", onNative("other", holdsNone, cutLabel("member", "limited")), false, true},
		"old-program-on-native-of-a-limited-person":           {"session/old-program", onNative("limited", holdsNone, cutLabel("member", "full")), true, true},
		"old-program-on-native-of-a-held-person":              {"session/old-program", onNative("held", holdsNone, cutLabel("member", "full")), true, true},
		"native-without-a-word-of-its-list":                   {"session/old-program", onNative("other", cutLabel("member", "full")), true, true},
		"machine-from-before-the-hold-label":                  {"session/machine", machine, false, false},
		"machine-under-the-name-of-a-held-person":             {"session/machine", under("held"), true, true},
		"machine-under-the-name-of-a-limited-person":          {"session/machine", under("limited"), false, false},
		"machine-on-the-old-path-under-a-held-name":           {"session/old-path", []string{cutLabel("path", "known-legacy"), cutLabel("hold", "held@example.com")}, true, true},
		"machine-on-the-old-path-under-a-limited-name":        {"session/old-path", []string{cutLabel("path", "known-legacy"), cutLabel("hold", "limited@example.com")}, false, false},
	}
	require := func(row people.Resolved, when string, want func(name string) bool) {
		t.Helper()
		for name, connection := range connections {
			if got := row.Holds(connection.user, connection.labels); got != want(name) {
				t.Errorf("%s the connection %s belongs to the row: %t, want %t", when, name, got, want(name))
			}
		}
	}
	require(resolveCuts(t, a, []int64{firstList}).Rows[0], "by the first list", func(name string) bool { return connections[name].byList })
	noContact := a.loseContact(t)
	require(resolveCuts(t, a, []int64{noContact}).Rows[0], "without contact", func(name string) bool { return connections[name].byNoContact })
	apply(t, a, 10, limited)
	require(resolveCuts(t, a, []int64{noContact}).Rows[0], "once the contact is back", func(string) bool { return false })
}
