package roleservice_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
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
			by := agent("ses_b")
			by.Context = strings.Repeat("c", 64)
			e.Claim(s.Context(), by, native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft})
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
