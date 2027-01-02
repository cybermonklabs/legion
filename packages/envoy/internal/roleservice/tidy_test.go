package roleservice_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const day = 24 * time.Hour

func TestALeaseEnds30DaysAfterItsHolderWentIfNoMailWaits(t *testing.T) {
	for _, row := range []struct {
		what   string
		last   func(s *passScene)
		hook   storetest.Hook
		fails  bool
		stands bool
	}{
		{"no mail waits", func(*passScene) {}, refuses(""), false, false},
		{"mail waits", func(s *passScene) { s.stores("reviewer", "m1") }, refuses(""), false, true},
		{"mail waits behind one empty answer", func(s *passScene) { s.stores("reviewer", "m1") }, emptyOnce("Mail.Subjects"), false, true},
		{"a copy cannot be read", func(s *passScene) { s.world.Mail.Break(s.stores("reviewer", "m1"), true) }, refuses(""), false, true},
		{"the mail cannot be listed", func(*passScene) {}, refuses("Mail.Subjects"), true, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
			s.world.Gone("ses_a", "p")
			s.world.Pass(2 * time.Minute)
			s.pass()
			s.world.Pass(30 * day)
			row.last(s)
			err := s.on(storetest.Around(s.world.Stores(), row.hook)).Pass(t.Context())
			if stands := record(t, &s.world.Leases, "ACME.reviewer").Found; stands != row.stands || (err != nil) != row.fails {
				t.Errorf("the lease stands: %t, want %t (Pass = %v)", stands, row.stands, err)
			}
		})
	}
}

func emptyOnce(what string) storetest.Hook {
	var asked atomic.Bool
	return func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == what && !asked.Swap(true) {
			return nil
		}
		return do()
	}
}

// Each pass has an engine of its own, as after a change of the connection.
func TestTheCleanUpRunsOnceAnHour(t *testing.T) {
	s := newPassScene(t)
	s.releases("reviewer", "ses_a", native.RoleReleaseModeRelease, s.claims("reviewer", "ses_a", native.RoleClaimModeSoft))
	s.world.Pass(3*day - 30*time.Minute)
	stands := func(after time.Duration) bool {
		s.world.Pass(after)
		s.engine = s.on(s.world.Stores())
		s.pass()
		return record(t, &s.world.Leases, "ACME.reviewer").Found
	}
	first, within := stands(0), stands(time.Hour-1)
	cut, end := context.WithCancel(t.Context())
	end()
	s.world.Pass(1)
	if err := s.engine.Pass(cut); err == nil {
		t.Error("a pass that is cut is whole")
	}
	away := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if store, _, _ := strings.Cut(call.Name, "."); slices.Contains([]string{"Leases", "Links", "Outcomes", "Held", "Mail"}, store) {
			return roleservice.ErrAway
		}
		return do()
	}))
	if err := away.Pass(t.Context()); !errors.Is(err, roleservice.ErrAway) {
		t.Errorf("a pass without the servers of the leases = %v, want %v", err, roleservice.ErrAway)
	}
	if hour := stands(0); !first || !within || hour {
		t.Errorf("the lease stands in the first pass %t, within the hour %t, and after it %t; want true, true, false", first, within, hour)
	}
}

func link(t *testing.T, s *passScene, session, replaced, principal string) {
	t.Helper()
	linkAt(t, s.world, rolelease.Link{Session: session, Replaced: replaced, Principal: principal, At: s.world.Now()})
}

func linkAt(t *testing.T, world *storetest.World, l rolelease.Link) {
	t.Helper()
	text, err := rolelease.EncodeLink(l)
	if err != nil {
		t.Fatal(err)
	}
	put(t, &world.Links, l.Key(), string(text))
}

// Another write lands between the read of the clean-up and its delete.
func TestTheCleanUpDeletesNoRecordThatChanged(t *testing.T) {
	for _, row := range []struct {
		what, key string
		call      string
		prepare   func(s *passScene)
		change    func(s *passScene)
	}{
		{"a lease", "ACME.reviewer", "Leases.Delete", func(s *passScene) {
			s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
			s.world.Gone("ses_a", "p")
			s.pass()
		}, func(s *passScene) { s.claims("reviewer", "ses_b", native.RoleClaimModeSoft) }},
		{"a link", "link.ses_b.ses_a", "Links.Delete", func(s *passScene) { link(s.T, s, "ses_b", "ses_a", "person-1") },
			func(s *passScene) { link(s.T, s, "ses_b", "ses_a", "person-1") }},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			row.prepare(s)
			s.world.Pass(30 * day)
			change := sync.OnceFunc(func() { row.change(s) })
			engine := s.on(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
				if call.Name == row.call {
					change()
				}
				return do()
			}))
			if err := engine.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !record(t, s.world.Stores().Leases, row.key).Found && !record(t, s.world.Stores().Links, row.key).Found {
				t.Error("the new record is deleted")
			}
		})
	}
}
