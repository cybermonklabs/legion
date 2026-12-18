// Package oidc holds the OIDC rules that need no issuer: the issuer setting's checks
// (ConfigFromEnv, IssuerRefusal), the bound on a boot-time discovery read (DiscoveryTimeout),
// Workspace domain names and the longest callback code.
package oidc

// MaxCallbackCode is the longest authorization code, in bytes, a sign-in callback sends a token
// endpoint through idtoken.CodeFlow's Exchange or OnlineExchange. The code is the callback's query,
// which whoever holds the browser writes, so each callback refuses a longer one before it calls
// either: Dispatch's (internal/dispatch/auth, ParseCallback) and the broker's approval page
// (internal/cipher/approval, ServeCallback).
const MaxCallbackCode = 2048
