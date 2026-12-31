//go:build testhooks

package processcontrol

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const unknownTag = `"qm3.dW5rbm93bg"`

func fixtureAEAD(t *testing.T) cipher.AEAD {
	t.Helper()
	block, err := aes.NewCipher(bytes.Repeat([]byte{0x37}, 32))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return aead
}

func openTag(aead cipher.AEAD, aad []byte, tag string) (core.QuestionMapTagState, error) {
	return core.QuestionMapETagSeal{Aeads: []cipher.AEAD{aead}}.OpenOpaque(aad, strings.Trim(tag, `"`))
}

func TestConcurrentSealsKeepTheirOwnAssociatedData(t *testing.T) {
	t.Parallel()
	inner := fixtureAEAD(t)
	observer := newObserver()
	seal := core.QuestionMapETagSeal{Aeads: []cipher.AEAD{observer.wrap(inner)}}
	var requests sync.WaitGroup
	for _, id := range []string{"document-a", "document-b"} {
		requests.Go(func() {
			tag, err := seal.Seal([]byte("fixture request for "+id), core.QuestionMapTagState{DocID: id, DocRev: 7})
			if err != nil {
				t.Error(err)
				return
			}
			aad, err := observer.aadFor(tag)
			if err != nil || string(aad) != "fixture request for "+id {
				t.Errorf("the tag of %s answered the associated data %q (%v)", id, aad, err)
				return
			}
			if state, err := openTag(inner, aad, tag); err != nil || state.DocID != id {
				t.Errorf("the tag of %s opened as %+v (%v)", id, state, err)
			}
			aad[0] ^= 1
			if again, err := observer.aadFor(tag); err != nil || string(again) != "fixture request for "+id {
				t.Errorf("a caller changed what the observer holds for %s to %q (%v)", id, again, err)
			}
		})
	}
	requests.Wait()
	if aad, err := observer.aadFor(unknownTag); err == nil || aad != nil {
		t.Errorf("an unknown tag answered %q (%v), want an error alone", aad, err)
	}
}

func TestOnlyAnAcceptedOpenRecordsItsAssociatedData(t *testing.T) {
	t.Parallel()
	inner := fixtureAEAD(t)
	sealed := inner.Seal(nil, nil, []byte(`{"d":"document"}`), []byte("fixture accepted open"))
	tag := `"qm3.` + base64.RawURLEncoding.EncodeToString(sealed) + `"`
	observer := newObserver()
	wrapped := observer.wrap(inner)
	if _, err := wrapped.Open(nil, nil, sealed, []byte("another request")); err == nil {
		t.Fatal("the inner AEAD accepted other associated data")
	}
	if aad, err := observer.aadFor(tag); err == nil {
		t.Fatalf("a failed open recorded %q", aad)
	}
	if _, err := wrapped.Open(nil, nil, sealed, []byte("fixture accepted open")); err != nil {
		t.Fatal(err)
	}
	if aad, err := observer.aadFor(tag); err != nil || string(aad) != "fixture accepted open" {
		t.Fatalf("an accepted open recorded %q (%v)", aad, err)
	}
}

func TestPastItsBoundTheObserverAnswersNoTagAndStillSeals(t *testing.T) {
	t.Parallel()
	inner := fixtureAEAD(t)
	observer := newObserver()
	seal := core.QuestionMapETagSeal{Aeads: []cipher.AEAD{observer.wrap(inner)}}
	held, err := seal.Seal([]byte("fixture request"), core.QuestionMapTagState{DocID: "held"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := observer.aadFor(held); err != nil {
		t.Fatal(err)
	}
	large := make([]byte, observationBytes)
	past, err := seal.Seal(large, core.QuestionMapTagState{DocID: "past"})
	if err != nil {
		t.Fatal(err)
	}
	if state, err := openTag(inner, large, past); err != nil || state.DocID != "past" {
		t.Errorf("the tag sealed past the bound opened as %+v (%v)", state, err)
	}
	for _, tag := range []string{held, past} {
		if _, err := observer.aadFor(tag); err == nil {
			t.Errorf("the observer answered a tag after it dropped one")
		}
	}
}

type returningAEAD struct {
	sealed, opened []byte
	err            error
}

func (a returningAEAD) NonceSize() int {
	return 0
}

func (a returningAEAD) Overhead() int {
	return 0
}

func (a returningAEAD) Seal([]byte, []byte, []byte, []byte) []byte {
	return a.sealed
}

func (a returningAEAD) Open(_, _, _, _ []byte) ([]byte, error) {
	return a.opened, a.err
}

func TestTheObserverReturnsTheInnerResultsAndErrors(t *testing.T) {
	t.Parallel()
	refused := returningAEAD{sealed: []byte("prefix-sealed"), opened: []byte("inner result"), err: errors.New("inner error")}
	accepted := refused
	accepted.err = nil
	for name, inner := range map[string]returningAEAD{"refused": refused, "accepted": accepted} {
		wrapped := newObserver().wrap(inner)
		if sealed := wrapped.Seal([]byte("prefix-"), nil, nil, []byte("fixture")); len(sealed) != len(inner.sealed) || &sealed[0] != &inner.sealed[0] {
			t.Errorf("%s: Seal returned %q, want the inner AEAD's own slice", name, sealed)
		}
		opened, err := wrapped.Open(nil, nil, []byte("sealed"), []byte("fixture"))
		if err != inner.err || len(opened) != len(inner.opened) || &opened[0] != &inner.opened[0] {
			t.Errorf("%s: Open returned %q (%v), want the inner AEAD's own slice and error", name, opened, err)
		}
	}
}
