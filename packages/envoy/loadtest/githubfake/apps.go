package githubfake

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// appOf is the App r is made as: the issuer of its bearer when that is an App's JSON Web Token,
// or of the token that minted its installation token; "" for any other bearer. The fake checks no
// signature, so the issuer is what the token claims, which is all a count needs.
func (f *Fake) appOf(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || token == "" || (!strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token")) {
		return ""
	}
	f.mu.Lock()
	app, minted := f.tokenApps[token]
	f.mu.Unlock()
	if minted {
		return app
	}
	return jwtIssuer(token)
}

// jwtIssuer is the iss claim of token, a JSON Web Token, as a string; "" for a token that is none.
func jwtIssuer(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Issuer any `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	switch iss := claims.Issuer.(type) {
	case string:
		return iss
	case float64:
		return strconv.FormatInt(int64(iss), 10)
	}
	return ""
}
