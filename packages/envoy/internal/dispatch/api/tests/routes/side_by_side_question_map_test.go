//go:build testhooks

package routes_test

import (
	"bytes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

type sideBySideQuestionMaps struct {
	mu  sync.Mutex
	aad map[string][]byte
}

type sideBySideQuestionMapAEAD struct {
	cipher.AEAD
	captured *sideBySideQuestionMaps
}

func captureSideBySideQuestionMaps(served *api.ServerForTest) *sideBySideQuestionMaps {
	captured := &sideBySideQuestionMaps{aad: map[string][]byte{}}
	captured.Watch(served)
	return captured
}

func (captured *sideBySideQuestionMaps) Watch(served *api.ServerForTest) {
	for k, aead := range core.QuestionMapETagSealAeadsForTest(api.ServerQuestionMapSealForTest(served)) {
		core.QuestionMapETagSealAeadsForTest(api.ServerQuestionMapSealForTest(served))[k] = sideBySideQuestionMapAEAD{AEAD: aead, captured: captured}
	}
}

func (aead sideBySideQuestionMapAEAD) Seal(dst, nonce, plaintext, aad []byte) []byte {
	start := len(dst)
	sealed := aead.AEAD.Seal(dst, nonce, plaintext, aad)
	aead.captured.remember(sealed[start:], aad)
	return sealed
}

func (aead sideBySideQuestionMapAEAD) Open(dst, nonce, ciphertext, aad []byte) ([]byte, error) {
	plain, err := aead.AEAD.Open(dst, nonce, ciphertext, aad)
	if err == nil {
		// A 304 response echoes a client-supplied tag without sealing, so capture on Open too.
		aead.captured.remember(ciphertext, aad)
	}
	return plain, err
}

func (captured *sideBySideQuestionMaps) remember(sealed, aad []byte) {
	captured.mu.Lock()
	defer captured.mu.Unlock()
	captured.aad[string(sealed)] = bytes.Clone(aad)
}

func (captured *sideBySideQuestionMaps) context(tag string) (sidebyside.QuestionMapTagContext, error) {
	if captured == nil {
		return sidebyside.QuestionMapTagContext{}, errors.New("the question-map ETag has no captured producer context")
	}
	encoded, ok := strings.CutPrefix(tag, `"`+core.QuestionMapETagPrefixForTest)
	if !ok || !strings.HasSuffix(encoded, `"`) {
		return sidebyside.QuestionMapTagContext{}, errors.New("the question-map ETag has invalid framing")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(strings.TrimSuffix(encoded, `"`))
	if err != nil {
		return sidebyside.QuestionMapTagContext{}, errors.New("the question-map ETag is not base64url")
	}
	captured.mu.Lock()
	defer captured.mu.Unlock()
	aad, ok := captured.aad[string(sealed)]
	if !ok || len(aad) == 0 {
		return sidebyside.QuestionMapTagContext{}, errors.New("the question-map ETag has no captured producer context")
	}
	return sidebyside.QuestionMapTagContext{AAD: bytes.Clone(aad)}, nil
}

func (captured *sideBySideQuestionMaps) Serve(w http.ResponseWriter, tag string) {
	found, err := captured.context(tag)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	core.WriteJSON(w, http.StatusOK, found)
}

func (captured *sideBySideQuestionMaps) Answer(header http.Header) ([]byte, error) {
	tags := header.Values("ETag")
	if !slices.ContainsFunc(tags, sidebyside.IsQuestionMapTag) {
		return nil, nil
	}
	if len(tags) != 1 {
		return nil, errors.New("the question-map answer has more than one ETag")
	}
	found, err := captured.context(tags[0])
	return found.AAD, err
}

func sideBySideQuestionMapKey(keys [][]byte) []byte {
	if len(keys) == 0 {
		return nil
	}
	return keys[0]
}
