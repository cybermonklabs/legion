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
	resolved, err := a.store.Resolve(t.Context(), open, a.keys, authorityReader(a, &reads), cutLabel)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func authorityRow(t *testing.T, a applying) string {
	t.Helper()
	return scalar[string](t, a.store.Pool, `select row_to_json(held)::text from session_lists held where session = 'session'`)
}

func TestLateCutCompletionLeavesCurrentAuthorityAlone(t *testing.T) {
	t.Parallel()
	for _, unchanged := range []bool{false, true} {
		t.Run(map[bool]string{false: "loss-regain-loss", true: "same-ID-unchanged-expiry"}[unchanged], func(t *testing.T) {
			t.Parallel()
			a := applyFixture(t, false)
			full := lossBody(t, accesswire.Public, nil, nil)
			private := lossBody(t, accesswire.Private, nil, nil)
			apply(t, a, 10, full)
			list := sessionlist.List{Access: rights.ScopeNamed, Projects: []string{"P", "Q"}, Identity: "person:lost@example.com", Member: rights.MemberFull}
			store := sessionlist.Store{Pool: a.store.Pool, Schema: a.store.Schema}
			firstID, _, err := store.Hold(t.Context(), "session", list, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			first := apply(t, a, 11, private)
			proof := resolveCuts(t, a, first.Cuts)
			var second people.Applied
			if !unchanged {
				apply(t, a, 12, full)
				list.Projects, list.Omitted = []string{"Q"}, []string{"P"}
				if id, _, err := store.Hold(t.Context(), "session", list, time.Minute); err != nil || id == "" || id == firstID {
					t.Fatalf("renewal after regain = %q, %v; want fresh authority", id, err)
				}
				second = apply(t, a, 13, private)
			} else {
				if id, _, err := store.Hold(t.Context(), "session", list, time.Minute); err != nil || id != firstID {
					t.Fatalf("same-ID renewal = %q, %v; want %q", id, err, firstID)
				}
			}
			before := authorityRow(t, a)
			if err := a.store.FinishCuts(t.Context(), proof, first.Cuts); err != nil {
				t.Fatal(err)
			}
			if after := authorityRow(t, a); after != before {
				t.Fatal("late-first-event: completion changed present held authority")
			}
			if len(second.Cuts) != 0 && scalar[int](t, a.store.Pool, `select count(*) from nats_cuts where number = any($1) and finished_at is not null`, second.Cuts) != 0 {
				t.Fatal("late-first-event: completion finished the second loss")
			}
			if scalar[bool](t, a.store.Pool, `select finished_at is not null from nats_cuts where number = $1`, first.Cuts[0]) != unchanged {
				t.Fatalf("late-first-event: finished across changed rights = %t, want %t", !unchanged, unchanged)
			}
			current := resolveCuts(t, a, first.Cuts)
			if err := a.store.FinishCuts(t.Context(), current, append(slices.Clone(first.Cuts), second.Cuts...)); err != nil {
				t.Fatal(err)
			}
			if len(second.Cuts) != 0 && scalar[int](t, a.store.Pool, `select count(*) from nats_cuts where number = any($1) and finished_at is not null`, second.Cuts) != 0 {
				t.Fatal("unobserved-second-event: completion finished an event absent from its resolution")
			}
		})
	}
	t.Run("stale-contact-fresh-confirmation-renewal", func(t *testing.T) {
		t.Parallel()
		a := applyFixture(t, false)
		body := lossBody(t, accesswire.Private, nil, nil)
		apply(t, a, 10, body)
		holdAuthority(t, a, "session", "person:kept@example.com", []string{"P"}, rights.MemberFull)
		execute(t, a.store.Pool, `update dispatch_access_state set contact_at = clock_timestamp() - interval '601 seconds', begun_contact_at = clock_timestamp() - interval '601 seconds'`)
		lost, err := a.store.ExpireContact(t.Context())
		if err != nil || len(lost) != 1 {
			t.Fatalf("contact loss: %v, %v", lost, err)
		}
		proof := resolveCuts(t, a, lost)
		apply(t, a, 10, body)
		holdAuthority(t, a, "session", "person:kept@example.com", []string{"P"}, rights.MemberFull)
		before := authorityRow(t, a)
		if err := a.store.FinishCuts(t.Context(), proof, lost); err != nil {
			t.Fatal(err)
		}
		if scalar[bool](t, a.store.Pool, `select finished_at is not null from nats_cuts where number = $1`, lost[0]) {
			t.Fatal("contact-epoch: stale completion finished after fresh confirmation")
		}
		if after := authorityRow(t, a); after != before {
			t.Fatal("contact-epoch: completion changed renewed authority")
		}
	})
}
