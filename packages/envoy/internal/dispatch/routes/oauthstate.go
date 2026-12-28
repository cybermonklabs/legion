package routes

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
)

const (
	oauthStateCookie  = "dispatch_oauth_state"
	oauthStateMaxAge  = 10 * 60
	oauthStateFormat  = "s1"
	oauthStatePurpose = "dispatch oauth state v1"
	maxNextBytes      = 1024
)

type oauthState struct {
	State string `json:"state"`
	Nonce string `json:"nonce"`
	Next  string `json:"next"`
	Exp   int64  `json:"exp"`
}

func signInNext(raw string) string {
	if len(raw) > maxNextBytes || !utf8.ValidString(raw) {
		return "/"
	}
	return sanitizeNext(raw)
}

func signOAuthState(keys auth.SigningKeys, state oauthState) (string, error) {
	return signValue(keys, oauthStateFormat, oauthStatePurpose, state)
}

func verifyOAuthState(keys auth.SigningKeys, value string, now time.Time) (oauthState, bool) {
	var state oauthState
	if !openValue(keys, oauthStateFormat, oauthStatePurpose, value, &state) || state.State == "" || state.Nonce == "" || now.Unix() >= state.Exp {
		return oauthState{}, false
	}
	return state, true
}

func signValue(keys auth.SigningKeys, format, purpose string, value any) (string, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	payload := format + "." + base64.RawURLEncoding.EncodeToString(bytes.TrimSuffix(body.Bytes(), []byte("\n")))
	return payload + "." + keys.SignFor(purpose, payload), nil
}

func openValue(keys auth.SigningKeys, format, purpose, signed string, value any) bool {
	parts := strings.Split(signed, ".")
	if len(parts) != 3 || parts[0] != format {
		return false
	}
	if !keys.VerifyFor(purpose, parts[0]+"."+parts[1], parts[2]) {
		return false
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	return json.Unmarshal(body, value) == nil
}
