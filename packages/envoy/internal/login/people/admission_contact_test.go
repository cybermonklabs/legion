package people_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestAdmissionReadsTheRemainingDatabaseContact(t *testing.T) {
	t.Parallel()
	s := signInFixture(t)
	programs := []sessionpath.Path{sessionpath.Native}
	first := s.read(t.Context(), sessionpath.Native, programs).state(t)
	if !first.Usable || first.Left <= 9*time.Minute || first.Left > 10*time.Minute {
		t.Fatalf("fresh statement contact = %s, usable %t", first.Left, first.Usable)
	}
	execute(t, s.store.Pool, `update dispatch_access_state set contact_at = clock_timestamp() - interval '540 seconds'`)
	aged := s.read(t.Context(), sessionpath.Native, programs).state(t)
	if !aged.Usable || aged.Left <= 50*time.Second || aged.Left > time.Minute {
		t.Fatalf("minute-nine statement contact = %s, usable %t, want the remaining minute", aged.Left, aged.Usable)
	}
	execute(t, s.store.Pool, `update dispatch_access_state set contact_at = clock_timestamp() - interval '601 seconds'`)
	stale := s.read(t.Context(), sessionpath.Native, programs).state(t)
	limited := rights.Subject{Person: "limited@example.com", Member: rights.MemberLimited, Scope: rights.ScopePerson}
	if stale.Usable || stale.Left != 0 || !errors.Is(stale.Check(limited), people.ErrContact) {
		t.Fatalf("expired statement contact = %s, usable %t, verdict %v", stale.Left, stale.Usable, stale.Check(limited))
	}
	if err := stale.Check(bothProjects); err != nil {
		t.Fatalf("contact expiry refused full-member public authority: %v", err)
	}
}

func TestAdmissionCannotReuseACachedListAfterItsRecordBreaks(t *testing.T) {
	t.Parallel()
	for _, broken := range []string{"missing", "signature", "another_body"} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			s := signInFixture(t)
			programs := []sessionpath.Path{sessionpath.Native}
			first := s.read(t.Context(), sessionpath.Native, programs).state(t)
			switch broken {
			case "missing":
				execute(t, s.store.Pool, `delete from dispatch_access_state`)
			case "signature":
				execute(t, s.store.Pool, `update dispatch_access_state set signed_record = 'not-a-record'`)
			case "another_body":
				record, err := s.signer.Record(11, accessList(t, false))
				if err != nil {
					t.Fatal(err)
				}
				execute(t, s.store.Pool, `update dispatch_access_state set signed_record = $1`, record.String())
			}
			state := s.read(t.Context(), sessionpath.Native, programs).state(t)
			if state.Unread == nil || state.Usable || state.Check(bothProjects) == nil {
				t.Fatalf("%s record reused cached authority: usable=%t error=%v verdict=%v", broken, state.Usable, state.Unread, state.Check(bothProjects))
			}
			if id, _, err := s.hold(t.Context(), first, bothProjects.Granted, nil); err == nil || id != "" {
				t.Fatalf("%s record let a list in that was judged before it broke: id=%q error=%v", broken, id, err)
			}
		})
	}
}
