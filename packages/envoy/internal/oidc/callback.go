// Package oidc holds the OIDC rules that need no issuer: the issuer setting's checks
// (ConfigFromEnv, IssuerRefusal), the bound on a boot-time discovery read (DiscoveryTimeout),
// Workspace domain names and the longest callback code.
package oidc

import "strings"

// MaxCallbackCode is the longest authorization code, in bytes, a sign-in callback sends a token
// endpoint through idtoken.CodeFlow's Exchange or OnlineExchange. The code is the callback's query,
// which whoever holds the browser writes, so each callback refuses a longer one before it calls
// either: Dispatch's (internal/dispatch/auth, ParseCallback) and the broker's approval page
// (internal/cipher/approval, ServeCallback).
const MaxCallbackCode = 2048

// LooksLikeJWT reports whether s is three dot-separated non-empty segments. It
// is the callers' cheap discriminator between a JWT and the other bearer shapes
// they accept, none of which contain a dot.
func LooksLikeJWT(s string) bool {
	header := strings.IndexByte(s, '.')
	if header <= 0 {
		return false
	}
	payload := strings.IndexByte(s[header+1:], '.')
	if payload <= 0 {
		return false
	}
	signature := s[header+1+payload+1:]
	return signature != "" && !strings.Contains(signature, ".")
}
