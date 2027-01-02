package storetest

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/sessiontiming"
)

// PresenceRig is an empty store of presences with what happens to it. Seen writes a record that cannot be
// decoded, and Takes one that names the delivery modes of its process. The writer of the presences has been at
// work for longer than one live window. Back says that it came back this long ago.
type PresenceRig struct {
	Store      roleservice.Presence
	Seen, Gone func(session, process string)
	Takes      func(session, process string, modes ...string)
	Lose       func()
	Back       func(ago time.Duration)
}

// TestPresence runs the cases of the store of presences on a rig of its own for each.
func TestPresence(t *testing.T, open func(t *testing.T) PresenceRig) {
	const session, process = "ses_1", "b6f0/ä"
	for name, run := range map[string]func(t *testing.T, r PresenceRig){
		"a process without a record was not seen": func(t *testing.T, r PresenceRig) {
			r.Seen("ses_2", process)
			r.Seen(session, "another")
			r.read(t, session, process, false)
		},
		"a record says when": func(t *testing.T, r PresenceRig) {
			before := time.Now()
			r.Seen(session, process)
			r.Seen(session, "another")
			first := r.read(t, session, process, true)
			if first.Before(before) || first.After(time.Now()) {
				t.Errorf("it was seen at %s, and its record was written after %s", first, before)
			}
			r.Seen(session, process)
			if second := r.read(t, session, process, true); !second.After(first) {
				t.Errorf("the second record is of %s, and the first of %s", second, first)
			}
		},
		"a process without an id has a record too": func(t *testing.T, r PresenceRig) {
			r.Seen(session, "")
			r.read(t, session, "", true)
			r.read(t, session, process, false)
		},
		"a record says which delivery modes its process takes": func(t *testing.T, r PresenceRig) {
			r.Takes(session, process, "steer", "aside")
			r.Takes(session, "another")
			r.Seen(session, "a third")
			for id, want := range map[string]rolelease.Modes{
				process: {Known: true, Names: []string{"steer", "aside"}}, "another": {Known: true}, "a third": {}, "no record": {},
			} {
				got, err := r.Store.Read(t.Context(), session, id)
				if err != nil || got.Takes.Known != want.Known || !slices.Equal(got.Takes.Names, want.Names) {
					t.Errorf("process %q takes %+v (%v), want %+v", id, got.Takes, err, want)
				}
			}
		},
		"a process that stopped was not seen": func(t *testing.T, r PresenceRig) {
			r.Seen(session, process)
			r.Gone(session, process)
			r.read(t, session, process, false)
			if known, err := r.Store.Known(t.Context()); err != nil || !known[roleservice.Process{Session: session, ID: process}] {
				t.Errorf("right after its stop, known are %v (%v), without it", known, err)
			}
		},
		"a store that was made again says so": func(t *testing.T, r PresenceRig) {
			r.Seen(session, process)
			lost := time.Now()
			r.Lose()
			r.read(t, session, process, false)
			answer, err := r.Store.Read(t.Context(), session, process)
			if err != nil || answer.Since.Before(lost) {
				t.Errorf("the store that was lost at %s says %+v (%v)", lost, answer, err)
			}
		},
		"the writer of the presences was away": func(t *testing.T, r PresenceRig) {
			r.Seen(session, process)
			for ago, away := range map[time.Duration]bool{0: true, sessiontiming.LiveWindow - time.Minute: true, sessiontiming.LiveWindow + time.Minute: false} {
				r.Back(ago)
				for _, id := range []string{process, "another"} {
					if answer, err := r.Store.Read(t.Context(), session, id); err != nil || answer.WriterAway != away {
						t.Errorf("its writer is back since %s, and process %q is read as %+v (%v)", ago, id, answer, err)
					}
				}
			}
		},
		"each process with a record is known": func(t *testing.T, r PresenceRig) {
			want := []roleservice.Process{{Session: session, ID: process}, {Session: session}, {Session: "ses_2", ID: "another"}}
			for _, p := range want {
				r.Seen(p.Session, p.ID)
			}
			known, err := r.Store.Known(t.Context())
			if err != nil || len(known) != len(want) {
				t.Fatalf("known are %v (%v), want %v", known, err, want)
			}
			for _, p := range want {
				if !known[p] {
					t.Errorf("known are %v, without %v", known, p)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) { run(t, open(t)) })
	}
}

func (r PresenceRig) read(t *testing.T, session, process string, seen bool) time.Time {
	t.Helper()
	answer, err := r.Store.Read(t.Context(), session, process)
	if err != nil || !answer.Read || answer.WriterAway || answer.Seen.IsZero() == seen || answer.Since.IsZero() || answer.Since.After(time.Now()) {
		t.Fatalf("process %q of %s is read as %+v (%v), want seen %t", process, session, answer, err, seen)
	}
	return answer.Seen
}
