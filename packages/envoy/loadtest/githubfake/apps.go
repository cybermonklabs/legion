package githubfake

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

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
