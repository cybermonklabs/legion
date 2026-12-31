//go:build testhooks

package processcontrol

import (
	"bytes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"sync"
)

const observationBytes = 4 << 20

var processObserver *observer

type observer struct {
	mu    sync.Mutex
	aad   map[string][]byte
	bytes int
	full  bool
}

func newObserver() *observer {
	return &observer{aad: make(map[string][]byte)}
}

func Observe(aeads []cipher.AEAD) {
	if processObserver == nil {
		return
	}
	for i, inner := range aeads {
		aeads[i] = processObserver.wrap(inner)
	}
}

func (observer *observer) wrap(inner cipher.AEAD) cipher.AEAD {
	return observedAEAD{AEAD: inner, observer: observer}
}

type observedAEAD struct {
	cipher.AEAD
	observer *observer
}

func (aead observedAEAD) Seal(dst, nonce, plaintext, aad []byte) []byte {
	start := len(dst)
	sealed := aead.AEAD.Seal(dst, nonce, plaintext, aad)
	aead.observer.rememberTag(questionMapTag(sealed[start:]), aad)
	return sealed
}

func (aead observedAEAD) Open(dst, nonce, ciphertext, aad []byte) ([]byte, error) {
	tag := questionMapTag(ciphertext)
	plain, err := aead.AEAD.Open(dst, nonce, ciphertext, aad)
	if err == nil {
		aead.observer.rememberTag(tag, aad)
	}
	return plain, err
}

func questionMapTag(sealed []byte) string {
	return `"qm3.` + base64.RawURLEncoding.EncodeToString(sealed) + `"`
}

func (observer *observer) rememberTag(tag string, aad []byte) {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	if observer.full {
		return
	}
	if _, found := observer.aad[tag]; found {
		return
	}
	next := observer.bytes + len(tag) + len(aad)
	if next > observationBytes {
		observer.full = true
		return
	}
	observer.aad[tag] = bytes.Clone(aad)
	observer.bytes = next
}

func (observer *observer) aadFor(tag string) ([]byte, error) {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	if observer.full {
		return nil, errors.New("the producer observation exceeded its byte bound")
	}
	aad, found := observer.aad[tag]
	if !found || len(aad) == 0 {
		return nil, errors.New("the tag has no observed producer context")
	}
	return bytes.Clone(aad), nil
}
