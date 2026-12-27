package roleservice_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// refuses fails each call of this name.
func refuses(name string) storetest.Hook {
	return func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == name {
			return rolemailbox.ErrTryAgain
		}
		return do()
	}
}

func suspendedAgent(s *passScene) uint64 {
	epoch := s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.marks("ses_a", 7)
	return epoch
}

func suspendedByKey(s *passScene) {
	suspend(s.T, s.world, agent("ses_a"), "p", s.claims("reviewer", "ses_a", native.RoleClaimModeSoft))
	s.marks("ses_a", 7)
	s.world.Leases.Lose()
}

// keyOf is the session that the key of the role names, "" for no key.
func keyOf(s *passScene) string {
	s.Helper()
	got := record(s.T, &s.world.Links, suspendedKey)
	if !got.Found {
		return ""
	}
	key, err := rolelease.DecodeSuspendedRole(acme("reviewer"), got.Value)
	if err != nil {
		s.Fatal(err)
	}
	return key.Session
}

func TestTheOwnerHearsThatNoneWaitsOnlyIfNoneDoes(t *testing.T) {
	for _, row := range []struct {
		what    string
		prepare func(s *passScene)
		hook    storetest.Hook
		told    bool
		key     string
	}{
		{"nothing waits", func(s *passScene) { suspendedAgent(s) }, nil, true, "ses_a"},
		{"a message waits", func(s *passScene) {
			suspendedAgent(s)
			s.stores("reviewer", "m1")
		}, nil, false, "ses_a"},
		{"a message waits at its second role", func(s *passScene) {
			s.claims("tester", "ses_a", native.RoleClaimModeSoft)
			suspendedAgent(s)
			s.stores("tester", "m1")
		}, nil, false, "ses_a"},
		{"the mark may not see the message that waits", func(s *passScene) {
			suspendedAgent(s)
			s.world.Private("OTHER", rolelease.No)
			s.stores("reviewer", "m1", "OTHER")
		}, nil, true, "ses_a"},
		{"nobody can say whether the mark may see it", func(s *passScene) {
			suspendedAgent(s)
			s.world.Private("OTHER", rolelease.Unknown)
			s.stores("reviewer", "m1", "OTHER")
		}, nil, false, "ses_a"},
		{"a copy cannot be read", func(s *passScene) {
			suspendedAgent(s)
			s.world.Mail.Break(s.stores("reviewer", "m1"), true)
		}, nil, false, "ses_a"},
		{"the record of a copy cannot be read", func(s *passScene) {
			suspendedAgent(s)
			s.storesAs(acme("reviewer").Mailbox()+".c1", "{}")
		}, nil, false, "ses_a"},
		{"the leases were lost", suspendedByKey, nil, true, "ses_a"},
		{"the leases were lost, and a message waits", func(s *passScene) {
			suspendedByKey(s)
			s.stores("reviewer", "m1")
		}, nil, false, "ses_a"},
		{"another session took its role, and the key was left", func(s *passScene) {
			epoch := suspendedAgent(s)
			s.claims("reviewer", "ses_b", native.RoleClaimModeHard)
			suspend(s.T, s.world, agent("ses_a"), "p", epoch)
			s.marks("ses_a", 7)
			s.stores("reviewer", "m1")
		}, nil, true, ""},
		{"its role was released, and the key was left", func(s *passScene) {
			epoch := suspendedAgent(s)
			s.releases("reviewer", "ses_a", native.RoleReleaseModeRelease, epoch)
			suspend(s.T, s.world, agent("ses_a"), "p", epoch)
			s.marks("ses_a", 7)
		}, nil, true, ""},
		{"it handed its role back", func(s *passScene) {
			s.releases("reviewer", "ses_a", native.RoleReleaseModeHandBack, suspendedAgent(s))
			s.world.Pass(time.Hour)
		}, nil, true, "ses_a"},
		{"nobody serves the group of its role", func(s *passScene) {
			suspendedAgent(s)
			s.world.Serve(roleservice.Groups{
				Rest: roleservice.Group{Side: roleservice.SideService}, InSmall: map[string]bool{"ACME.reviewer": true},
			})
		}, nil, false, ""},
		{"its key is not written", func(s *passScene) { suspendedAgent(s) }, refuses("Links.Write"), false, ""},
		{"the marks cannot be listed", func(s *passScene) { suspendedAgent(s) }, refuses("Marks.Standing"), false, ""},
		{"its mark cannot be read", func(s *passScene) { suspendedAgent(s) }, refuses("Marks.Read"), false, ""},
		{"the copy of the leases is not whole", func(s *passScene) { suspendedAgent(s) }, refuses("Held.All"), false, ""},
		{"the keys cannot be listed", func(s *passScene) { suspendedAgent(s) }, refuses("Links.Keys"), false, "ses_a"},
		{"another lease cannot be decoded", func(s *passScene) {
			suspendedAgent(s)
			put(s.T, &s.world.Leases, "ACME.tester", "{}")
		}, nil, false, "ses_a"},
		{"the key of another role cannot be decoded", func(s *passScene) {
			suspendedAgent(s)
			put(s.T, &s.world.Links, "suspended.ACME.tester", "{}")
		}, nil, false, "ses_a"},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			row.prepare(s)
			engine := s.engine
			if row.hook != nil {
				engine = s.on(storetest.Around(s.world.Stores(), row.hook))
			}
			err := engine.Pass(t.Context())
			if told := s.stored(noneWaits, "ses_a") == 1; told != row.told {
				t.Errorf("the owner is told that none waits: %t, want %t (Pass = %v)", told, row.told, err)
			}
			if key := keyOf(s); key != row.key {
				t.Errorf("the key of the role names %q, want %q (Pass = %v)", key, row.key, err)
			}
		})
	}
}

// A listener can hold a role of the session, with mail that no store of this service shows.
func TestNoOwnerIsAnsweredUnlessTheServiceServesBothGroups(t *testing.T) {
	for _, sides := range [][2]roleservice.Side{
		{roleservice.SideService, roleservice.SideService},
		{roleservice.SideListener, roleservice.SideService}, {roleservice.SideService, roleservice.SideListener},
		{roleservice.SideMoving, roleservice.SideService}, {roleservice.SideService, roleservice.SideMoving},
	} {
		s := newPassScene(t)
		suspendedAgent(s)
		s.marks("ses_idle", 3)
		small := map[string]bool{"ACME.reviewer": sides[0] == roleservice.SideService}
		s.world.Serve(roleservice.Groups{Small: roleservice.Group{Side: sides[0]}, Rest: roleservice.Group{Side: sides[1]}, InSmall: small})
		s.pass()
		want := 0
		if sides[0] == sides[1] {
			want = 1
		}
		for _, session := range []string{"ses_a", "ses_idle"} {
			if told := s.stored(noneWaits, session); told != want {
				t.Errorf("with the groups on the sides %v the owner of %s is told %d times that none waits, want %d", sides, session, told, want)
			}
		}
		if key := keyOf(s); key != "ses_a" {
			t.Errorf("with the groups on the sides %v the key names %q, want ses_a", sides, key)
		}
	}
}

// A message that comes before the key lands has to be seen: the key goes first, then the look.
func TestTheKeyIsWrittenBeforeTheLookIntoTheMailbox(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	engine := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Links.Write" {
			s.stores("reviewer", "m1")
		}
		return do()
	}))
	if err := engine.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if keyOf(s) != "ses_a" || s.stored(noneWaits, "") != 0 {
		t.Errorf("the key names %q, and the owner is told %d times that none waits although a message came before the key", keyOf(s), s.stored(noneWaits, ""))
	}
}

func TestTheOwnerHearsOnceForEachMarkAndAfterTheMailIsGone(t *testing.T) {
	s := newPassScene(t)
	suspendedAgent(s)
	sent := 0
	engine := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Notices.Store" {
			sent++
		}
		return do()
	}))
	mark := func(number, binding uint64, actor string) func() {
		return func() {
			s.world.Mark("ses_a", rolelease.Mark{Stands: rolelease.Yes, Number: number, Binding: binding, Actor: actor, Lane: passLane})
		}
	}
	for _, step := range []struct {
		what   string
		change func()
		want   int
	}{
		{"the first pass", func() {}, 1},
		{"the same mark", func() {}, 1},
		{"a new number", mark(8, 0, "actor-1"), 2},
		{"another actor with that number", mark(8, 0, "actor-2"), 3},
		{"another binding of that actor with that number", mark(8, 1, "actor-2"), 4},
		{"the mark has ended", func() { s.world.Mark("ses_a", rolelease.Mark{Stands: rolelease.No, EndedAt: s.world.Now()}) }, 4},
	} {
		step.change()
		if err := engine.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if sent != step.want {
			t.Errorf("after %s %d answers are sent, want %d", step.what, sent, step.want)
		}
	}
	mark(9, 1, "actor-1")()
	subject := s.stores("reviewer", "m1")
	s.pass()
	early := s.stored(noneWaits, "ses_a")
	copied, err := s.world.Mail.Read(t.Context(), subject)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.world.Mail.End(t.Context(), subject, copied.Sequence); err != nil {
		t.Fatal(err)
	}
	s.pass()
	if after := s.stored(noneWaits, "ses_a"); after != early+1 {
		t.Errorf("%d answers while the message waits and %d once it is gone, want one more", early, after)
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
	if key := keyOf(s); key != "" {
		t.Errorf("a key names %q, and ses_b holds the role", key)
	}
}

type heldBefore map[string][]byte

func (h heldBefore) All(context.Context) (map[string][]byte, error) { return h, nil }

func TestAKeyEndsOneLiveWindowAfterItsMark(t *testing.T) {
	for _, lost := range []bool{false, true} {
		s := newPassScene(t)
		suspendedAgent(s)
		s.pass()
		if lost {
			s.world.Leases.Lose()
		}
		s.world.Mark("ses_a", rolelease.Mark{Stands: rolelease.No, EndedAt: s.world.Now()})
		s.world.Pass(300*time.Second - 1)
		s.pass()
		within := keyOf(s)
		s.world.Pass(1)
		s.pass()
		if after := keyOf(s); within != "ses_a" || after != "" {
			t.Errorf("leases lost %t: the key names %q within the live window and %q after it", lost, within, after)
		}
	}
}
