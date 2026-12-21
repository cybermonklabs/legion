package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	recordSize    = 4096
	saltSize      = 16
	publicKeySize = 65
	headerSize    = saltSize + 4 + 1 + publicKeySize
	tagSize       = 16

	// MaxPlaintextSize leaves room for the RFC 8188 header, final delimiter, and AEAD tag.
	MaxPlaintextSize = recordSize - headerSize - 1 - tagSize
)

// Encrypt produces one RFC 8291 aes128gcm record for the subscription.
// random must supply cryptographically secure bytes; it supplies the salt first
// and then the ephemeral scalar so the published fixed vectors are usable.
func Encrypt(plaintext, p256dh, auth []byte, random io.Reader) ([]byte, error) {
	if len(plaintext) > MaxPlaintextSize {
		return nil, fmt.Errorf("web push plaintext exceeds %d bytes", MaxPlaintextSize)
	}
	if len(auth) != 16 {
		return nil, errors.New("web push authentication secret must contain 16 bytes")
	}
	receiver, err := ecdh.P256().NewPublicKey(p256dh)
	if err != nil {
		return nil, fmt.Errorf("web push subscription public key: %w", err)
	}

	body := make([]byte, headerSize+len(plaintext)+1, headerSize+len(plaintext)+1+tagSize)
	salt := body[:saltSize]
	if _, err := io.ReadFull(random, salt); err != nil {
		return nil, fmt.Errorf("read web push salt: %w", err)
	}
	sender, err := ephemeralKey(random)
	if err != nil {
		return nil, err
	}
	shared, err := sender.ECDH(receiver)
	if err != nil {
		return nil, err
	}

	binary.BigEndian.PutUint32(body[saltSize:], recordSize)
	body[saltSize+4] = publicKeySize
	senderPublic := body[saltSize+5 : headerSize]
	copy(senderPublic, sender.PublicKey().Bytes())
	info := "WebPush: info\x00" + string(p256dh) + string(senderPublic)
	ikm, err := hkdf.Key(sha256.New, shared, auth, info, 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	record := body[headerSize:]
	copy(record, plaintext)
	record[len(plaintext)] = 2
	return gcm.Seal(body[:headerSize], nonce, record, nil), nil
}

func ephemeralKey(random io.Reader) (*ecdh.PrivateKey, error) {
	// Go's GenerateKey no longer takes entropy from the supplied reader.
	// NewPrivateKey rejects a sample outside P-256's scalar range without reducing it.
	var scalar [32]byte
	for {
		if _, err := io.ReadFull(random, scalar[:]); err != nil {
			return nil, fmt.Errorf("read web push ephemeral key: %w", err)
		}
		if key, err := ecdh.P256().NewPrivateKey(scalar[:]); err == nil {
			return key, nil
		}
	}
}
