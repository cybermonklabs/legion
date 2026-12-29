package people_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestDispatchRestoreKeepsRemovalsUntilConfirmed(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	removed := rights.Subject{Person: "removed@example.com", Member: rights.MemberFull, Scope: rights.ScopeNamed, Granted: []string{"P"}}
	kept := rights.Subject{Person: "kept@example.com", Member: rights.MemberFull, Scope: rights.ScopeNamed, Granted: []string{"P"}}
	bodyOf := func(named ...string) []byte {
		t.Helper()
		body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{{Key: "P", State: accesswire.Private, Named: named}}})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	backupBody := bodyOf(removed.Person, kept.Person)
	apply(t, a, 10, backupBody)
	backup := readApplied(t, a)
	currentBody := bodyOf(kept.Person)
	apply(t, a, 11, currentBody)
	if err := readApplied(t, a).Check(removed); !errors.Is(err, rights.ErrRenew) {
		t.Fatalf("the removed person's authority = %v, want renewal refused", err)
	}
	execute(t, a.store.Pool, `update dispatch_access_state set signed_record = $1, body = $2,
		contact_at = $3, begun_contact_at = $3, pending_cuts = '{}', generation = generation + 1`,
		backup.Source.Record.String(), backupBody, backup.ContactAt)
	old := pending(t, a)
	oldAnswer := answerFor(t, a, old, 12, currentBody)
	if err := a.store.RequireFresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	cutsBefore := scalar[int](t, a.store.Pool, `select count(*) from nats_cuts`)
	for _, name := range []string{"unknown", "higher-number-without-list", "another-question", "contradiction", "pre-restore-question"} {
		t.Run(name, func(t *testing.T) {
			p := pending(t, a)
			var answer accesswire.Answer
			var want accesswire.Outcome
			var wantError error
			var err error
			switch name {
			case "unknown":
				answer, err = a.signer.Unknown(p.Question, accesswire.MaxWait)
				want = accesswire.Unknown
			case "higher-number-without-list":
				answer = answerFor(t, a, p, 12, currentBody)
				answer.List = nil
				want = accesswire.ListMissing
			case "another-question":
				other := pending(t, a)
				answer = answerFor(t, a, other, 12, currentBody)
				wantError = accesswire.ErrOtherQuestion
			case "contradiction":
				answer = answerFor(t, a, p, 9, backupBody)
				want = accesswire.Contradicts
			case "pre-restore-question":
				p, answer, wantError = old, oldAnswer, people.ErrOldRequest
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.store.Apply(t.Context(), p, answer, a.keys)
			if wantError != nil && !errors.Is(err, wantError) || wantError == nil && (err != nil || got.Outcome != want) {
				t.Fatalf("unconfirmed restore answer = %+v, %v; want %s, %v", got, err, want, wantError)
			}
			var signed string
			var contact time.Time
			var needsFresh bool
			if err := a.store.Pool.QueryRow(t.Context(), `select signed_record, contact_at, fresh_after is not null from dispatch_access_state`).
				Scan(&signed, &contact, &needsFresh); err != nil {
				t.Fatal(err)
			}
			if signed != backup.Source.Record.String() || !contact.Equal(backup.ContactAt) || !needsFresh || scalar[int](t, a.store.Pool, `select count(*) from nats_cuts`) != cutsBefore {
				t.Fatal("an unconfirmed higher number changed restored rights, contact, restore marker or cuts")
			}
			state := readApplied(t, a)
			if state.Usable || state.Check(removed) == nil || state.Check(kept) == nil {
				t.Fatal("an unconfirmed answer made backup authority usable")
			}
		})
	}
	apply(t, a, 12, currentBody)
	confirmed := readApplied(t, a)
	if !confirmed.Usable || confirmed.Source.Record.Number() != 12 || !errors.Is(confirmed.Check(removed), rights.ErrRenew) || confirmed.Check(kept) != nil {
		t.Fatalf("confirmed current list lost the removal or refused retained authority: usable %t, removed %v, kept %v", confirmed.Usable, confirmed.Check(removed), confirmed.Check(kept))
	}
	apply(t, a, 13, backupBody)
	if err := readApplied(t, a).Check(removed); err != nil {
		t.Fatalf("a confirmed regain still refused the person: %v", err)
	}
}
