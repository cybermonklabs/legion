package people_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestOnlyFreshAppliedStateRenewsContact(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body := accessList(t, true)
	initial := apply(t, a, 10, body)
	if initial.Outcome != accesswire.NewList {
		t.Fatalf("first Apply = %+v", initial)
	}
	p := pending(t, a)
	answer := answerFor(t, a, p, 10, body)
	got, err := a.store.Apply(t.Context(), p, answer, a.keys)
	if err != nil || got.Outcome != accesswire.Current || len(got.Cuts) != 0 || !readApplied(t, a).ContactAt.Equal(p.SentAt) {
		t.Fatalf("fresh current = %+v, %v", got, err)
	}
	p = pending(t, a)
	got, err = a.store.Apply(t.Context(), p, answerFor(t, a, p, 11, body), a.keys)
	if err != nil || got.Outcome != accesswire.Renumbered || len(got.Cuts) != 0 || !bytes.Equal(readApplied(t, a).Source.Body, body) {
		t.Fatalf("same-hash higher = %+v, %v", got, err)
	}
	contact := readApplied(t, a).ContactAt
	for _, kind := range []string{"unknown", "missing_body", "contradiction", "invalid_signature", "old_request"} {
		t.Run(kind, func(t *testing.T) {
			p := pending(t, a)
			var answer accesswire.Answer
			var want accesswire.Outcome
			var wantError bool
			switch kind {
			case "unknown":
				answer, err = a.signer.Unknown(p.Question, accesswire.MaxWait)
				want = accesswire.Unknown
			case "missing_body":
				answer = answerFor(t, a, p, 12, accessList(t, false))
				answer.List = nil
				want = accesswire.ListMissing
			case "contradiction":
				answer = answerFor(t, a, p, 9, body)
				want = accesswire.Contradicts
			case "invalid_signature":
				answer = answerFor(t, a, p, 12, body)
				answer.Signed = "not-signed"
				wantError = true
			case "old_request":
				p.SentAt = p.SentAt.Add(-10 * time.Minute)
				answer = answerFor(t, a, p, 11, body)
				wantError = true
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.store.Apply(t.Context(), p, answer, a.keys)
			if (err != nil) != wantError || !wantError && got.Outcome != want {
				t.Fatalf("Apply = %+v, %v; want outcome %s, error %v", got, err, want, wantError)
			}
			if state := readApplied(t, a); !state.ContactAt.Equal(contact) || state.Source.Record.Number() != 11 {
				t.Fatalf("unusable answer moved record or contact: %+v", state)
			}
		})
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := accesswire.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	rotatedKeys, err := accesswire.NewKeys(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	p = pending(t, a)
	answer, err = rotated.Answer(p.Question, 11, body, accesswire.MaxWait)
	if err != nil {
		t.Fatal(err)
	}
	got, err = a.store.Apply(t.Context(), p, answer, rotatedKeys)
	if err != nil || got.Outcome != accesswire.Current {
		t.Fatalf("same-number new-key confirmation = %+v, %v", got, err)
	}
	a.keys = rotatedKeys
	if state := readApplied(t, a); state.Source.Record.Number() != 11 || !state.ContactAt.Equal(p.SentAt) || !state.Usable {
		t.Fatalf("restart with the new key alone = %+v", state)
	}
}

func TestUnreadableAppliedStateRefusesDependentAuthority(t *testing.T) {
	t.Parallel()
	for _, damaged := range []string{"cold_unknown", "missing_row", "record", "signature", "body", "restored"} {
		t.Run(damaged, func(t *testing.T) {
			t.Parallel()
			a := applyFixture(t, false)
			body := accessList(t, true)
			if damaged != "cold_unknown" {
				apply(t, a, 10, body)
			}
			switch damaged {
			case "cold_unknown":
				p := pending(t, a)
				answer, err := a.signer.Unknown(p.Question, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.store.Apply(t.Context(), p, answer, a.keys); err != nil {
					t.Fatal(err)
				}
			case "missing_row":
				execute(t, a.store.Pool, `delete from dispatch_access_state`)
			case "record":
				execute(t, a.store.Pool, `update dispatch_access_state set signed_record = 'not-a-record'`)
			case "signature":
				other := applyFixture(t, false)
				a.keys = other.keys
			case "body":
				execute(t, a.store.Pool, `update dispatch_access_state set body = '\x00'`)
			case "restored":
				if err := a.store.RequireFresh(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			subject := rights.Subject{Person: "person@example.com", Member: rights.MemberFull, Scope: rights.ScopePerson, Granted: []string{"P"}}
			state, err := a.store.Read(t.Context(), a.keys)
			if state.Usable || err == nil && state.Check(subject) == nil {
				t.Fatalf("%s admitted dependent authority: %+v, %v", damaged, state, err)
			}
			if damaged == "restored" {
				p := pending(t, a)
				unknown, err := a.signer.Unknown(p.Question, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.store.Apply(t.Context(), p, unknown, a.keys); err != nil || readApplied(t, a).Usable {
					t.Fatalf("signed unknown repaired a restored store: %v", err)
				}
				apply(t, a, 10, body)
				if state := readApplied(t, a); !state.Usable || state.Check(subject) != nil {
					t.Fatal("fresh current confirmation did not restore authority")
				}
			}
		})
	}
}

func TestContactEpochChangesOnceAtLossAndRecovery(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body := accessList(t, false)
	apply(t, a, 10, body)
	first := readApplied(t, a)
	execute(t, a.store.Pool, `update dispatch_access_state set contact_at = clock_timestamp() - interval '601 seconds'`)
	cuts, err := a.store.ExpireContact(t.Context())
	if err != nil || len(cuts) != 1 {
		t.Fatalf("stale transition = %v, %v", cuts, err)
	}
	stale := readApplied(t, a)
	if stale.Usable || stale.Epoch <= first.Epoch {
		t.Fatalf("stale state = %+v after %+v", stale, first)
	}
	again, err := a.store.ExpireContact(t.Context())
	if err != nil || len(again) != 0 || readApplied(t, a).Epoch != stale.Epoch {
		t.Fatalf("another poll repeated the stale transition: %v, %v", again, err)
	}
	apply(t, a, 10, body)
	fresh := readApplied(t, a)
	if !fresh.Usable || fresh.Epoch <= stale.Epoch {
		t.Fatalf("same-record recovery = %+v", fresh)
	}
	if err := fresh.Check(rights.Subject{Person: "nobody@example.com", Member: rights.MemberFull, Scope: rights.ScopePerson, Granted: []string{"P"}}); !errors.Is(err, rights.ErrRenew) {
		t.Fatalf("freshness widened source rights: %v", err)
	}
}

func TestLostContactEndsDependentAuthorityAlone(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body, err := accesswire.Encode(accesswire.List{
		Projects: []accesswire.Project{
			{Key: "OPEN", State: accesswire.Public, Named: []string{"limited@example.com", "outsider@example.net"}},
			{Key: "SOON", State: accesswire.Preparing, Named: []string{"full@example.com"}},
			{Key: "CLOSED", State: accesswire.Private, Named: []string{"full@example.com", "example-job"}},
		},
		Limited: []string{"limited@example.com"},
		OnHold:  []string{"held@example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, 10, body)
	inContact := readApplied(t, a)
	execute(t, a.store.Pool, `update dispatch_access_state set contact_at = clock_timestamp() - interval '601 seconds'`)
	lost := readApplied(t, a)
	person := func(name string, member rights.Member, projects ...string) rights.Subject {
		return rights.Subject{Person: name, Member: member, Scope: rights.ScopePerson, Granted: projects}
	}
	for _, row := range []struct {
		name          string
		subject       rights.Subject
		before, after error
	}{
		{"a full member with a public project", person("full@example.com", rights.MemberFull, "OPEN"), nil, nil},
		{"a full member with no project", person("full@example.com", rights.MemberFull), nil, nil},
		{"a full member with a project that turns private", person("full@example.com", rights.MemberFull, "OPEN", "SOON"), nil, people.ErrContact},
		{"a full member with a private project", person("full@example.com", rights.MemberFull, "CLOSED"), nil, people.ErrContact},
		{"a limited member with a public project", person("limited@example.com", rights.MemberLimited, "OPEN"), nil, people.ErrContact},
		{"a limited member with no project", person("limited@example.com", rights.MemberLimited), nil, people.ErrContact},
		{"an outsider whom a public project names", person("outsider@example.net", rights.MemberLimited, "OPEN"), nil, people.ErrContact},
		{"a held person", person("held@example.com", rights.MemberFull, "OPEN"), rights.ErrHeld, rights.ErrHeld},
		{"a job with a public project", rights.Subject{Service: "example-job", Scope: rights.ScopePublic, Granted: []string{"OPEN"}}, nil, nil},
		{"a job with a private project", rights.Subject{Service: "example-job", Scope: rights.ScopePublic, Granted: []string{"CLOSED"}}, nil, people.ErrContact},
		{"a service with no project", rights.Subject{Service: "example-platform", Scope: rights.ScopePerson}, nil, nil},
	} {
		if err := inContact.Check(row.subject); !errors.Is(err, row.before) {
			t.Errorf("in contact, %s: %v, want %v", row.name, err, row.before)
		}
		if err := lost.Check(row.subject); !errors.Is(err, row.after) {
			t.Errorf("without contact, %s: %v, want %v", row.name, err, row.after)
		}
	}
}
