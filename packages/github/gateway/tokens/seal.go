package tokens

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
)

// sealed is value sealed under the seal key, the nonce first. The installation and generation are
// its additional data, so a sealed token copied to another row does not open there.
func (t *Tokens) sealed(installation, generation int64, value string) []byte {
	nonce := make([]byte, t.seal.NonceSize(), t.seal.NonceSize()+len(value)+t.seal.Overhead())
	_, _ = rand.Read(nonce) // crypto/rand.Read never fails
	return t.seal.Seal(nonce, nonce, []byte(value), sealedFor(installation, generation))
}

func (t *Tokens) open(installation, generation int64, sealed []byte) (string, error) {
	size := t.seal.NonceSize()
	if len(sealed) < size {
		return "", errors.New("tokens: a stored token shorter than its nonce")
	}
	value, err := t.seal.Open(nil, sealed[:size], sealed[size:], sealedFor(installation, generation))
	if err != nil {
		return "", fmt.Errorf("tokens: installation %d's stored token does not open under this seal key: %w", installation, err)
	}
	return string(value), nil
}

func sealedFor(installation, generation int64) []byte {
	return []byte("gateway.installation_tokens:" + strconv.FormatInt(installation, 10) + ":" + strconv.FormatInt(generation, 10))
}
