package roleservice_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/sessiontiming"
)

func refuses(what string) storetest.Hook {
	return func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == what || call.Name+" "+call.Key == what {
			return rolemailbox.ErrTryAgain
		}
		return do()
	}
}

func suspendedAgent(s *passScene) uint64 {
	epoch := s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.marks("ses_a")
	return epoch
}

func suspendedByKey(s *passScene) {
	suspend(s.T, s.world, agent("ses_a"), "reviewer", suspendedAgent(s))
	s.world.Leases.Lose()
}

func keyOf(s *passScene) rolelease.SuspendedRole {
	s.Helper()
	got := record(s.T, &s.world.Links, suspendedKey)
	if !got.Found {
		return rolelease.SuspendedRole{}
	}
	key, err := rolelease.DecodeSuspendedRole(acme("reviewer"), got.Value)
	if err != nil {
		s.Fatal(err)
	}
	return key
}

func TestAPassKeepsTheKeyOfASuspendedRoleInStep(t *testing.T) {
	for _, row := range []struct {
		what    string
		prepare func(s *passScene)
		refused string
		key     string
		whole   bool
	}{
		{"another session took it, and the key was left", func(s *passScene) {
			epoch := suspendedAgent(s)
			s.claims("reviewer", "ses_b", native.RoleClaimModeHard)
			suspend(s.T, s.world, agent("ses_a"), "reviewer", epoch)
		}, "", "", true},
		{"nobody serves its group", func(s *passScene) {
			suspendedAgent(s)
			s.world.Serve(roleservice.Groups{
				Rest: roleservice.Group{Side: roleservice.SideService}, InSmall: map[string]bool{"ACME.reviewer": true},
			})
		}, "", "", true},
		{"the lease was lost, and the mark cannot be read", suspendedByKey, "Marks.Read", "ses_a", false},
		{"the keys cannot be listed", func(s *passScene) { suspendedAgent(s) }, "Links.Keys " + rolelease.SuspendedKeys, "ses_a", false},
		{"another lease cannot be decoded", func(s *passScene) {
			suspendedAgent(s)
			put(s.T, &s.world.Leases, "ACME.tester", "{}")
		}, "", "ses_a", false},
		{"the key of another role cannot be decoded", func(s *passScene) {
			suspendedAgent(s)
			put(s.T, &s.world.Links, "suspended.ACME.tester", "{}")
		}, "", "ses_a", false},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			row.prepare(s)
			err := s.on(storetest.Around(s.world.Stores(), refuses(row.refused))).Pass(t.Context())
			if key := keyOf(s).Session; key != row.key || (err == nil) != row.whole {
				t.Errorf("the key names %q, want %q (Pass = %v)", key, row.key, err)
			}
		})
	}
}

func TestAKeySaysWhoSuspendsTheSessionAndWhatItSees(t *testing.T) {
	s := newPassScene(t)
	want := rolelease.SuspendedRole{
		Role: acme("reviewer"), Session: "ses_a", Process: "p", Principal: "person-1", Owner: "owner-1",
		Sees: rolelease.Visibility{Known: true, Projects: []string{"ACME"}}, Epoch: suspendedAgent(s),
	}
	for _, want.Mark = range []string{randomID("mark-1"), randomID("mark-2")} {
		s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: want.Mark, SetAt: s.world.Now()})
		s.pass()
		if key := keyOf(s); !reflect.DeepEqual(key, want) {
			t.Errorf("the key is %+v, want %+v", key, want)
		}
	}
	s.world.Leases.Lose()
	s.world.Private("OTHER", rolelease.No)
	s.stores("reviewer", "m1", "OTHER")
	s.pass()
	hidden := answerAt(t, s.world, answerOfA).State
	s.stores("reviewer", "m2")
	s.pass()
	if seen := answerAt(t, s.world, answerOfA).State; hidden != native.AnswerStateNone || seen != native.AnswerStateWaits {
		t.Errorf("the owner hears %q of a message that the session may not see, and %q with one that it may", hidden, seen)
	}
}

// The session is suspended again after a pass has read that its first mark ended, and before that pass
// deletes the key.
func TestALateDeleteLeavesTheKeyOfTheNextMark(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	s.pass()
	s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.No, EndedAt: s.world.Now()})
	s.world.Pass(300 * time.Second)
	late := s.on(storetest.Around(s.world.Stores(), during("Marks.Read", func() {
		s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: randomID("mark-2"), SetAt: s.world.Now()})
		s.pass()
	})))
	if err := late.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if key := keyOf(s); key.Mark != randomID("mark-2") {
		t.Errorf("the key is %+v, want that of the second mark", key)
	}
}

// A pass is about to delete the key of a mark that ended. A new mark is set, and another pass reads it wrongly once, so
// that it leaves the old key as it is.
func TestAPassCountsNoKeyOfAnOlderMark(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	s.pass()
	s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.No, EndedAt: s.world.Now()})
	s.world.Pass(300 * time.Second)
	failed := false
	beside := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Marks.Read" && !failed {
			failed = true
			return rolemailbox.ErrTryAgain
		}
		return do()
	}))
	met := false
	late := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Links.Delete" && call.Key == suspendedKey && !met {
			met = true
			s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.Yes, ID: randomID("mark-2"), SetAt: s.world.Now()})
			if err := beside.Pass(t.Context()); err != nil {
				t.Errorf("the pass beside it: %v", err)
			}
		}
		return do()
	}))
	if err := late.Pass(t.Context()); err != nil || !met || !failed {
		t.Fatalf("the late pass = %v, met %t, with a failed read %t", err, met, failed)
	}
	if record(t, &s.world.Links, suspendedKey).Found {
		t.Fatal("the late pass left the key")
	}
	if got := answerAt(t, s.world, answerOfA); got.ID == randomID("mark-2") && got.State == native.AnswerStateNone {
		t.Errorf("the role has no key, and the owner reads %+v", got)
	}
}

// An end that is dated before the one it replaces lands late. An agent has its whole live window after the newer end.
func TestAnOlderEndThatLandsLateLeavesTheWindowWhole(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	end := rolelease.Mark{Stands: rolelease.No, ID: standing.ID, EndedAt: s.world.Now()}
	s.world.Mark(markOfA, end)
	end.EndedAt = end.EndedAt.Add(-time.Minute)
	s.world.Mark(markOfA, end)
	for _, row := range []struct {
		pass time.Duration
		want string
	}{{sessiontiming.LiveWindow - time.Second, native.RoleClaimResultUnavailable}, {time.Second, native.RoleClaimResultHeld}} {
		s.world.Pass(row.pass)
		s.world.Seen("ses_b", "p")
		if got := s.claimsOn(s.on(s.world.Stores()), agent("ses_b"), "reviewer", native.RoleClaimModeSoft); got.Result != row.want {
			t.Errorf("%v after the newer end the soft claim of another session = %+v, want %s", s.world.Now().Sub(end.EndedAt)-time.Minute, got, row.want)
		}
	}
}

// The first write of the key expects none, so it lands also after the role's next holder deleted the key.
func TestAKeyThatALateWriteBringsBackGoesWithTheNextPass(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	var late func() error
	unanswered := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name != "Links.Write" || call.Key != suspendedKey {
			return do()
		}
		late = do
		return rolemailbox.ErrTryAgain
	}))
	if err := unanswered.Pass(t.Context()); err == nil || late == nil {
		t.Fatalf("a pass whose write of the key has no answer = %v", err)
	}
	s.pass()
	written := keyOf(s).Session
	epoch := s.claims("reviewer", "ses_b", native.RoleClaimModeHard)
	deleted := keyOf(s).Session
	err := late()
	if back := keyOf(s).Session; err != nil || written != "ses_a" || deleted != "" || back != "ses_a" {
		t.Fatalf("the key names %q, %q after the claim of ses_b and %q after the late write (%v), want ses_a, nobody and ses_a", written, deleted, back, err)
	}
	s.pass()
	if key := keyOf(s).Session; key != "" {
		t.Errorf("after the next pass the key names %q, and ses_b holds the role", key)
	}
	if again := s.claims("reviewer", "ses_b", native.RoleClaimModeSoft); again != epoch {
		t.Errorf("the repeated claim of ses_b hears epoch %d, want its own %d", again, epoch)
	}
}

// The holder repeats its claim, and the pass looks at the role, both with the lease from before a suspended
// session took it. The key that they find is newer than that lease.
func TestAnActWithAnOlderLeaseLeavesTheKeyOfTheNextHolder(t *testing.T) {
	for what, act := range map[string]func(s *passScene, e *roleservice.Engine) error{
		"a pass": func(s *passScene, e *roleservice.Engine) error { return e.Pass(s.Context()) },
		"a repeated claim": func(s *passScene, e *roleservice.Engine) error {
			s.claimsOn(e, agent("ses_b"), "reviewer", native.RoleClaimModeSoft)
			return nil
		},
	} {
		t.Run(what, func(t *testing.T) {
			s := newPassScene(t)
			s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
			s.claims("reviewer", "ses_b", native.RoleClaimModeHard)
			s.marks("ses_a")
			s.marks("ses_b")
			s.pass()
			late := s.on(storetest.Around(s.world.Stores(), during("Leases.Read ACME.reviewer", func() {
				s.claims("reviewer", "ses_a", native.RoleClaimModeHard)
			})))
			if err := act(s, late); err != nil {
				t.Fatal(err)
			}
			if key := keyOf(s).Session; key != "ses_a" {
				t.Errorf("the key names %q, and ses_a holds the role", key)
			}
		})
	}
}

// The agent claims with one project more between the two reads of the pass, whichever comes first.
func TestAPassWritesNoOlderKey(t *testing.T) {
	for _, first := range []string{"Links.Read " + suspendedKey, "Leases.Read ACME.reviewer"} {
		t.Run("after "+first, func(t *testing.T) {
			s := newPassScene(t)
			suspendedAgent(s)
			s.pass()
			now := agent("ses_a")
			now.Projects = []string{"ACME", "CORE"}
			late := s.on(storetest.Around(s.world.Stores(), during(first, func() {
				if got := s.claimsOn(s.world.Engine(), now, "reviewer", native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
					t.Errorf("the agent's repeated claim hears %+v", got)
				}
			})))
			if err := late.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if key := keyOf(s); !slices.Equal(key.Sees.Projects, now.Projects) {
				t.Errorf("the key says that the agent sees %q, and its claim says %q", key.Sees.Projects, now.Projects)
			}
		})
	}
}

// The store of marks gives no answer after the lease of one more role is written, so the claim cannot write the
// role's key. If the owner may have frozen the agent, a claim that is held has to outlast a loss of the leases.
func TestAClaimWithoutItsKeyIsNotHeld(t *testing.T) {
	const second = "tester"
	outage := func(s *passScene) *roleservice.Engine {
		var written atomic.Bool
		return s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
			if call.Name == "Marks.Read" && written.Load() {
				return rolemailbox.ErrTryAgain
			}
			err := do()
			if call.Name == "Leases.Write" {
				written.Store(true)
			}
			return err
		}))
	}
	t.Run("the owner has heard that nothing waits", func(t *testing.T) {
		s := newPassScene(t)
		s.quiet()
		got := s.claimsOn(outage(s), agent("ses_a"), second, native.RoleClaimModeSoft).Result
		if got != native.RoleClaimResultUnavailable {
			t.Errorf("the claim hears %q, want unavailable", got)
		} else if got = s.claimsOn(s.world.Engine(), agent("ses_a"), second, native.RoleClaimModeSoft).Result; got != native.RoleClaimResultHeld {
			t.Fatalf("the claim repeated with an answer hears %q, want held", got)
		}
		s.world.Leases.Lose()
		lost := roleservice.Group{Side: roleservice.SideService, LeasesLostAt: s.world.Now()}
		s.world.Serve(roleservice.Groups{Small: lost, Rest: lost})
		s.world.Pass(time.Minute)
		s.world.Seen("ses_b", "p")
		if got := s.claimsOn(s.world.Engine(), agent("ses_b"), second, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("after a loss of the leases the soft claim of another session hears %+v", got)
		}
	})
	t.Run("the key stands, and the claim adds a project", func(t *testing.T) {
		s := newPassScene(t)
		s.quiet()
		more := agent("ses_a")
		more.Projects = []string{"ACME", "CORE"}
		if got := s.claimsOn(outage(s), more, "reviewer", native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable {
			t.Errorf("beside a key with the old projects the claim hears %+v", got)
		}
		if got := s.claimsOn(s.world.Engine(), more, "reviewer", native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || !slices.Equal(keyOf(s).Sees.Projects, more.Projects) {
			t.Errorf("the claim repeated with an answer hears %+v, and the key is %+v", got, keyOf(s))
		}
		if got := s.claimsOn(s.on(storetest.Around(s.world.Stores(), refuses("Marks.Read"))), more, "reviewer", native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
			t.Errorf("beside a key that says what the lease says the claim hears %+v", got)
		}
	})
	for _, silent := range []bool{false, true} {
		t.Run(fmt.Sprintf("the owner has heard nothing, and the mailbox gives no answer: %t", silent), func(t *testing.T) {
			s := newPassScene(t)
			suspendedAgent(s)
			s.world.Mail.StopLeader(silent, rolemailbox.Name(acme(second).Mailbox()))
			if got := s.claimsOn(outage(s), agent("ses_a"), second, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
				t.Errorf("the claim hears %+v, want held", got)
			}
		})
	}
}

// The copy of the leases can be behind. It still names ses_a, and the lease names ses_b.
func TestAKeyFollowsTheLeaseAndNotItsCopy(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	copied, err := s.world.Leases.All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.claims("reviewer", "ses_b", native.RoleClaimModeHard)
	stores := s.world.Stores()
	stores.Held = heldBefore(copied)
	if err := s.on(stores).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if key := keyOf(s).Session; key != "" {
		t.Errorf("a key names %q, and ses_b holds the role", key)
	}
}

type heldBefore map[string][]byte

func (h heldBefore) All(context.Context) (map[string][]byte, error) { return h, nil }
