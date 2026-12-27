package roleservice_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const day = 24 * time.Hour

func TestALeaseEndsWhenItsTimeIsOver(t *testing.T) {
	released := func(s *passScene) {
		s.releases("reviewer", "ses_a", native.RoleReleaseModeRelease, s.claims("reviewer", "ses_a", native.RoleClaimModeSoft))
	}
	gone := func(s *passScene) {
		s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
		s.world.Gone("ses_a", "p")
		s.pass()
	}
	nothing := func(*passScene) {}
	for _, row := range []struct {
		what    string
		prepare func(s *passScene)
		wait    time.Duration
		last    func(s *passScene)
		stands  bool
	}{
		{"released less than 72 hours ago", released, 3*day - time.Second, nothing, true},
		{"released 72 hours ago", released, 3 * day, nothing, false},
		{"its holder is gone for less than 30 days", gone, 30*day - time.Second, nothing, true},
		{"its holder is gone for 30 days", gone, 30 * day, nothing, false},
		{"its holder is gone for 30 days, and mail waits", gone, 30 * day, func(s *passScene) { s.stores("reviewer", "m1") }, true},
		{"its holder is gone for 30 days, and a copy cannot be read", gone, 30 * day, func(s *passScene) {
			s.world.Mail.Break(s.stores("reviewer", "m1"), true)
		}, true},
		{"its holder is gone for 30 days, and is suspended", gone, 30 * day, func(s *passScene) { s.marks("ses_a", 5) }, true},
		{"its holder came back", gone, 30 * day, func(s *passScene) { s.world.Seen("ses_a", "p") }, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := newPassScene(t)
			row.prepare(s)
			s.world.Pass(row.wait)
			row.last(s)
			s.pass()
			if stands := record(t, &s.world.Leases, "ACME.reviewer").Found; stands != row.stands {
				t.Errorf("the lease stands: %t, want %t", stands, row.stands)
			}
		})
	}
}

func TestNobodyKnowsWhetherMailWaitsSoTheLeaseStays(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", "ses_a", native.RoleClaimModeSoft)
	s.world.Gone("ses_a", "p")
	s.pass()
	s.world.Pass(30 * day)
	if err := s.on(storetest.Around(s.world.Stores(), refuses("Mail.Subjects"))).Pass(t.Context()); err == nil {
		t.Error("a pass that cannot list the mail is whole")
	}
	if !record(t, &s.world.Leases, "ACME.reviewer").Found {
		t.Error("the lease is deleted although nobody knows whether mail waits")
	}
}

func TestTheCleanUpRunsOnceAnHour(t *testing.T) {
	s := newPassScene(t)
	s.releases("reviewer", "ses_a", native.RoleReleaseModeRelease, s.claims("reviewer", "ses_a", native.RoleClaimModeSoft))
	s.world.Pass(3*day - 30*time.Minute)
	stands := func(after time.Duration) bool {
		s.world.Pass(after)
		s.pass()
		return record(t, &s.world.Leases, "ACME.reviewer").Found
	}
	first, within, hour := stands(0), stands(time.Hour-1), stands(1)
	if !first || !within || hour {
		t.Errorf("the lease stands in the first pass %t, within the hour %t, and after it %t; want true, true, false", first, within, hour)
	}
}

func link(t *testing.T, s *passScene, session, replaced, principal string) {
	t.Helper()
	linkAt(t, s, rolelease.Link{Session: session, Replaced: replaced, Principal: principal, At: s.world.Now()})
}

func linkAt(t *testing.T, s *passScene, l rolelease.Link) {
	t.Helper()
	text, err := rolelease.EncodeLink(l)
	if err != nil {
		t.Fatal(err)
	}
	put(t, &s.world.Links, l.Key(), string(text))
}

func TestALinkEndsAfter30Days(t *testing.T) {
	s := newPassScene(t)
	link(t, s, "ses_b", "ses_a", "person-1")
	s.world.Pass(time.Second)
	link(t, s, "ses_c", "ses_b", "person-1")
	s.world.Pass(30*day - time.Second)
	s.pass()
	if first, second := record(t, &s.world.Links, "link.ses_b.ses_a").Found, record(t, &s.world.Links, "link.ses_c.ses_b").Found; first || !second {
		t.Errorf("the link of 30 days stands %t and the younger one %t, want false and true", first, second)
	}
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
