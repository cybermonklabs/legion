package natscred

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type claims struct {
	Subject string `json:"sub"`
	Email   string `json:"email"`
	Expiry  int64  `json:"exp"`
}

var errNotAJWT = errors.New("natscred: the token is not a JWT whose claims can be read")

func claimsOf(raw string) (claims, error) {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 3 {
		return claims{}, errNotAJWT
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims{}, errNotAJWT
	}
	var read claims
	if err := json.Unmarshal(payload, &read); err != nil {
		return claims{}, errNotAJWT
	}
	return read, nil
}

// TokenExpiry is when the platform token raw ends, by its own exp claim, which is not verified.
func TokenExpiry(raw string) (time.Time, error) {
	read, err := claimsOf(raw)
	if err != nil {
		return time.Time{}, err
	}
	if read.Expiry <= 0 {
		return time.Time{}, errors.New("natscred: the token names no expiry")
	}
	return time.Unix(read.Expiry, 0), nil
}

func Identity(raw string) (string, error) {
	read, err := claimsOf(raw)
	if err != nil {
		return "", err
	}
	switch {
	case read.Email != "":
		return read.Email, nil
	case read.Subject != "":
		return read.Subject, nil
	}
	return "", errors.New("natscred: the token names no account")
}
