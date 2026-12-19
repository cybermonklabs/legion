// Package oidc verifies OIDC tokens — a Kubernetes pod's projected service-account
// token among them — against one issuer and one or more audiences (Verifier,
// LazyVerifier), as the Dispatch server and the Envoy listener do. An IssuerSet
// reads the key sets of several named issuers, each in the background, and answers
// each issuer's keys (IssuerSet.Key), which a Verifier of that issuer checks its
// tokens against, as the secrets broker does for the clusters it trusts. It also
// signs a person in to Dispatch with the authorization code flow against its
// sign-in issuer (CodeFlow).
package oidc

import (
	"context"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
)

// The class of every Verify failure. A caller logs the class and answers 401;
// no error carries the token. ErrNotYetValid is IAPVerifier's alone: an
// assertion issued further ahead of this process's clock than the skew allows.
var (
	ErrMalformed   = errors.New("oidc: malformed token")
	ErrIssuer      = errors.New("oidc: token from another issuer")
	ErrAudience    = errors.New("oidc: token for another audience")
	ErrExpired     = errors.New("oidc: token expired")
	ErrNotYetValid = errors.New("oidc: token issued in the future")
	ErrCancelled   = errors.New("oidc: verification context ended")
	ErrSignature   = errors.New("oidc: token signature not verified")
)

// Reason names the class of a Verify failure in one word, for the log line and
// the error a caller returns. It never repeats any part of the token.
//
// An error carrying no sentinel is reported as a signature failure, because
// classify leaves that class as the residue. Two neighbours of that class are
// named rather than left in it. A request whose context has ended is
// ErrCancelled, so the alarming word is not spent on a caller that hung up;
// an issuer whose key set could not be read — the issuer down, its JWKS
// 500ing, TLS refused — is ErrIssuerUnavailable, reported as unavailable,
// because the key source's own ErrKeySet reaches classify (keyset.go) where
// go-oidc flattened it with %v. What stays in the signature class is a token
// the issuer never signed, a token naming a key id it publishes nothing under
// among them. The trade runs the other way too: classify reads the context
// before the error, so a genuinely bad token presented on an ended request
// reads cancelled. Both of the named classes mean "no verdict is
// trustworthy", not "the token was sound".
func Reason(err error) string {
	switch {
	case errors.Is(err, ErrMalformed):
		return "malformed"
	case errors.Is(err, ErrIssuer):
		return "issuer"
	case errors.Is(err, ErrAudience):
		return "audience"
	case errors.Is(err, ErrExpired):
		return "expired"
	case errors.Is(err, ErrNotYetValid):
		return "not-yet-valid"
	case errors.Is(err, ErrCancelled):
		return "cancelled"
	case errors.Is(err, ErrIssuerUnavailable):
		return "unavailable"
	default:
		return "signature"
	}
}

// Claims are the verified claims of a token. For a projected service-account
// token Subject is the Kubernetes subject, "system:serviceaccount:<namespace>:<name>".
// For a Cognito ID token, Username is `cognito:username` (for a person federated
// from an identity provider, `<provider>_<id>`), Groups is `cognito:groups`,
// Providers names the providers of its `identities`, and Nonce is the sign-in's
// nonce; a token that carries none of them leaves them empty. Name is the `name` claim a CodeFlow
// session reads from a verified ID token. For a Google ID token a domain-mode CodeFlow reads,
// Email is `email`, EmailVerified is `email_verified` (true only for the JSON true or the string
// "true"), and HostedDomain is `hd`, the account's Workspace domain; Verify never reads Name or
// these three, so it leaves them empty.
type Claims struct {
	Subject       string
	Issuer        string
	Audience      []string
	Expiry        time.Time
	Username      string
	Groups        []string
	Providers     []string
	Nonce         string
	Name          string
	Email         string
	EmailVerified bool
	HostedDomain  string
}

// cognitoClaims are the claims beyond the standard ones that Claims carries.
type cognitoClaims struct {
	Username   string   `json:"cognito:username"`
	Groups     []string `json:"cognito:groups"`
	Nonce      string   `json:"nonce"`
	Identities []struct {
		ProviderName string `json:"providerName"`
	} `json:"identities"`
}

// Verifier verifies bearer tokens issued by one issuer to one or more audiences.
type Verifier struct {
	// byAudience holds one entry for each audience a token may be issued to, in the order the
	// caller listed them, each with go-oidc's verifier of that audience: the same issuer, the same
	// keys, and the audience as ClientID. Each constructor builds its own, so it shares no memory
	// with a caller's list, and it holds one or more. verify checks each token with one of them
	// (verifierOf).
	byAudience []audienceVerifier
	issuer     string
	// skipExpiry is set when byAudience's verifiers skip the exp check
	// (gooidc.Config.SkipExpiryCheck), as IAPVerifier's does, which checks the verified exp
	// itself. classify then reports no failure as ErrExpired: an exp it reads is from a payload
	// whose signature, issuer or audience failed, and says nothing about a token's age.
	skipExpiry bool
	// clock is the present a token's exp is judged against, by go-oidc's check
	// (gooidc.Config.Now) and by classify: nil is the real clock, which is every process's, and
	// a test sets a fake (NewWithKeysOn).
	clock clock.Clock
}

// now is the present the verifier judges a token's exp against: its clock's, or the real clock's
// when it has none.
func (v *Verifier) now() time.Time {
	if v.clock == nil {
		return time.Now()
	}
	return v.clock.Now()
}

// audienceVerifier is one audience a Verifier lists and go-oidc's verifier of the tokens issued
// to it.
type audienceVerifier struct {
	audience string
	verifier *gooidc.IDTokenVerifier
}

// New reads the issuer's OIDC discovery document now and returns a verifier for
// tokens issued to audience, over a key cache of its own (NewKeys). ctx bounds
// discovery only: no key is fetched here, the first Verify reads the key set,
// and that set refreshes on whatever context the verification runs on, so a
// boot context cancelling later never disables key rotation.
func New(ctx context.Context, issuer, audience string) (*Verifier, error) {
	return NewOn(ctx, issuer, audience, nil)
}

// NewOn is New judging a token's exp against c's present, as NewWithKeysOn does: nil is the real
// clock, as New's, and a test's clocktest.Fake names the moment a token is judged at, so a row
// whose issuer stamps its tokens on that fake (oidctest.NewOn) verifies them on it too.
func NewOn(ctx context.Context, issuer, audience string, c clock.Clock) (*Verifier, error) {
	keys, err := NewKeys(ctx, issuer)
	if err != nil {
		return nil, err
	}
	return NewWithKeysOn(issuer, audience, keys, c), nil
}

// KeySource answers the public key a token naming kid and signed with alg is checked against. A
// *Keys is one, reading the issuer's published set. So is one issuer of an IssuerSet read through
// the set (IssuerSet.Key), whose error matches ErrIssuerUnavailable while that issuer cannot be
// read.
type KeySource interface {
	Key(ctx context.Context, kid, alg string) (crypto.PublicKey, error)
}

// NewWithKeys returns a verifier for tokens issuer issued to audience, checking
// every signature against keys. It exists so that one key cache serves a
// process's whole use of an issuer: the broker reads Google's set both to
// verify a listed caller's Google identity token and, for the RFC 8693
// exchange, to hand the key itself to the OAuth provider (Keys), and building
// both from one *Keys makes one discovery read at boot, keeps one set in
// memory, and bounds the reads a token naming an unpublished key id prompts at
// one per MinRefresh while reads succeed, and one per FailureSpacing while they
// fail, across both of them. Over one issuer of an IssuerSet read through the set
// (IssuerSet.Key), it reads that issuer's discovery document and key set only as
// the set reads them.
func NewWithKeys(issuer, audience string, keys KeySource) *Verifier {
	return NewWithKeysOn(issuer, audience, keys, nil)
}

// NewWithKeysOn is NewWithKeys judging a token's exp against c's present: nil is the real clock,
// as NewWithKeys's, and a test's clocktest.Fake names the moment a token is judged at, so a row
// moves it past a token's exp rather than waiting for the wall clock to pass it.
func NewWithKeysOn(issuer, audience string, keys KeySource, c clock.Clock) *Verifier {
	return newWithKeys(issuer, []string{audience}, keys, c)
}

// NewWithKeysFor is NewWithKeys for tokens issuer issued to any of audiences, all checked against
// the one keys: a *Keys, or one issuer of an IssuerSet read through the set (IssuerSet.Key). The
// caller passes one or more audiences and none of them twice; config.Load holds that for the
// broker's BROKER_K8S_OIDC_AUDIENCE. An empty list is refused with an error here, where the
// verifier is built, since a verifier of no audience could take no token. The verifier keeps no
// reference to audiences.
func NewWithKeysFor(issuer string, audiences []string, keys KeySource) (*Verifier, error) {
	return NewWithKeysForOn(issuer, audiences, keys, nil)
}

// NewWithKeysForOn is NewWithKeysFor judging a token's exp against c's present, as NewWithKeysOn
// is NewWithKeys: nil is the real clock, as NewWithKeysFor's, and a test's clocktest.Fake names the
// moment a token is judged at, so a row whose issuer stamps its tokens on that fake verifies them
// on it too.
func NewWithKeysForOn(issuer string, audiences []string, keys KeySource, c clock.Clock) (*Verifier, error) {
	if len(audiences) == 0 {
		return nil, errors.New("oidc: a verifier needs one or more audiences")
	}
	return newWithKeys(issuer, audiences, keys, c), nil
}

// newWithKeys is the verifier NewWithKeys, NewWithKeysOn, NewWithKeysFor and NewWithKeysForOn
// return, and the code flow's ID-token verifier (discoverCodeFlow), of audiences, which holds one
// or more: one go-oidc verifier of each audience, in the order listed, all on keys, judging exp
// against the verifier's now, as classify does.
//
// A token is judged by the listed audience it carries, so a token fails for the reason it fails
// at a verifier of that audience alone: Verify checks it with the go-oidc verifier of the first
// listed audience its own aud names, or of the first listed audience when it names none
// (verifierOf). An expired token of the second listed audience is thus ErrExpired, and a token of
// an audience the list does not hold is ErrAudience, expired or not, as at a verifier of one
// audience. Each token gets one signature check. An aud written into a forged token gains
// nothing, because the verifier chosen checks aud again on the payload the signature covers.
func newWithKeys(issuer string, audiences []string, keys KeySource, c clock.Clock) *Verifier {
	v := &Verifier{byAudience: make([]audienceVerifier, len(audiences)), issuer: issuer, clock: c}
	set := keySet{keys: keys}
	// SupportedSigningAlgs is set because gooidc.NewVerifier, unlike the verifier a discovered
	// provider builds, defaults to RS256 alone: the pair named here is the pair keySet parses and
	// the pair a cluster signs its projected tokens with, so an ES256 cluster's tokens go on
	// verifying.
	algs := supportedSigningAlgs()
	for i, audience := range audiences {
		config := &gooidc.Config{
			ClientID:             audience,
			SupportedSigningAlgs: algs,
			Now:                  v.now,
		}
		v.byAudience[i] = audienceVerifier{audience: audience, verifier: gooidc.NewVerifier(issuer, set, config)}
	}
	return v
}

// supportedSigningAlgs names keySetAlgorithms as go-oidc's configuration takes them.
func supportedSigningAlgs() []string {
	algs := make([]string, 0, len(keySetAlgorithms))
	for _, alg := range keySetAlgorithms {
		algs = append(algs, string(alg))
	}
	return algs
}

// UnverifiedIssuer is raw's iss claim, read without verifying anything, from raw with every space
// removed (stripSpaces) as Verify reads it. A raw that is not three dot-separated segments whose
// middle one is a base64url claim set answers an empty iss and the reason. A caller that trusts
// several issuers picks with it the one verifier a token is for, as LazyVerifier.Issues, the
// broker's Kubernetes provider, its NATS audiences and natscallout's PlatformTokens do; no claim
// anyone is admitted on comes from it.
func UnverifiedIssuer(raw string) (string, error) {
	claims, err := decodeUnverifiedClaims(stripSpaces(raw))
	if err != nil {
		return "", err
	}
	return claims.Issuer, nil
}

// Verify checks raw against the issuer's published keys, a listed audience
// (newWithKeys), and the token's expiry. Every error wraps exactly one of
// ErrMalformed, ErrIssuer, ErrAudience, ErrExpired, ErrCancelled,
// ErrIssuerUnavailable, and ErrSignature.
func (v *Verifier) Verify(ctx context.Context, raw string) (Claims, error) {
	_, claims, err := v.verify(ctx, raw)
	return claims, err
}

// VerifyClaims is Verify that also unmarshals the verified token's payload into each of into: the
// one way a caller reads a claim Claims does not carry, a private claim or iat. The payload is the
// one the signature covers, never the token's text read again, so no claim a caller acts on can
// differ from what the issuer signed. A payload a target cannot hold is ErrMalformed.
func (v *Verifier) VerifyClaims(ctx context.Context, raw string, into ...any) (Claims, error) {
	token, claims, err := v.verify(ctx, raw)
	if err != nil {
		return Claims{}, err
	}
	for _, target := range into {
		s := redact.Scope[struct{}](ctx)
		if _, err := redact.OAuth2(s.Read(struct{}{}, token.Claims(target))); err != nil {
			return Claims{}, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
	}
	return claims, nil
}

// verify is Verify's whole check, and it answers the verified token too: token.Claims reads the
// payload the signature covers (go-oidc keeps the bytes the key set returned), which is where
// every claim a caller is admitted on is read from.
//
// raw is read as go-jose's ParseSigned read a compact token before this check existed: every
// space is removed (stripSpaces), so a token with a trailing line feed or an inner space verifies
// as it always did. What is left must be the compact serialization, three base64url segments
// joined by dots, and anything else is refused as malformed before go-oidc sees it: go-jose also
// verifies the JWS JSON serialization, whose text can carry a second, unsigned claim set between
// dots, so the one serialization taken is the one whose middle segment is the signed payload.
// A refusal's class is read from raw as given, as it was before.
func (v *Verifier) verify(ctx context.Context, raw string) (*gooidc.IDToken, Claims, error) {
	compact := stripSpaces(raw)
	if !compactSerialization(compact) {
		return nil, Claims{}, fmt.Errorf("%w: not a JWS compact serialization", ErrMalformed)
	}
	// The slot the key source's own error comes back in: go-oidc flattens it
	// (keyset.go, keySetError).
	keyCtx, keySetErr := withKeySetError(ctx)
	s := redact.Scope[*gooidc.IDToken](keyCtx)
	token, err := redact.OAuth2(s.Read(v.verifierOf(compact).Verify(s.Context(), compact)))
	if err != nil {
		return nil, Claims{}, v.classify(ctx, raw, err, keySetErr.err)
	}
	var person cognitoClaims
	claims := redact.Scope[struct{}](ctx)
	if _, err := redact.OAuth2(claims.Read(struct{}{}, token.Claims(&person))); err != nil {
		return nil, Claims{}, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	var providers []string
	for _, identity := range person.Identities {
		providers = append(providers, identity.ProviderName)
	}
	return token, Claims{
		Subject:   token.Subject,
		Issuer:    token.Issuer,
		Audience:  token.Audience,
		Expiry:    token.Expiry,
		Username:  person.Username,
		Groups:    person.Groups,
		Providers: providers,
		Nonce:     person.Nonce,
	}, nil
}

// verifierOf is the go-oidc verifier verify checks compact with. A verifier of one audience has
// one, and verifierOf reads nothing of compact to pick it. Of a list it is the verifier of the
// first listed audience that compact's own aud names, read unverified, else the first listed
// audience's, so a token whose payload cannot be read is refused by go-oidc as it always was. The
// unverified aud picks a verifier and admits nothing: the verifier picked checks aud again on the
// payload the signature covers.
func (v *Verifier) verifierOf(compact string) *gooidc.IDTokenVerifier {
	if len(v.byAudience) > 1 {
		if claims, err := decodeUnverifiedClaims(compact); err == nil {
			if i := slices.IndexFunc(v.byAudience, func(listed audienceVerifier) bool { return slices.Contains(claims.Audience, listed.audience) }); i >= 0 {
				return v.byAudience[i].verifier
			}
		}
	}
	return v.byAudience[0].verifier
}

// classify decides the failure class from the token's own claims rather than
// from the verification library's error text, so the reason a caller logs is
// the same across library versions. The library checks the signature before any
// claim, so a token that is wrong in two ways is reported by its claims first
// and only an otherwise-sound token is left as a signature failure — or, where
// the issuer's key set could not be read at all, as ErrIssuerUnavailable:
// keySetErr is the key source's own error, which keyset.go carries past the %v
// go-oidc formats it with, and an ErrKeySet in it means no verdict was reached.
// A source that answers ErrIssuerUnavailable itself, an IssuerSet's issuer it
// has not read or whose key set it cannot read, is answered with that error.
// ErrNoKey is not that case and stays in the signature class, a token signed by
// something the issuer never had.
//
// An ended context is decided first and on the context, never on the error:
// every fmt.Errorf in go-oidc v3.21.0's verify.go formats with %v, so no error
// leaving IDTokenVerifier.Verify preserves a wrapped context sentinel and
// errors.Is could not find one. The cost of reading the context instead is that
// a token that is genuinely bad, presented on a request whose context is
// already done, is reported cancelled rather than by its fault — every
// signature failure routes through the cancellable key-set fetch, so this is
// deterministic, not a race. It is the deliberate side to be wrong on:
// cancelled says "no verdict is trustworthy", where the alternative spends
// "signature" — the word an operator reads as a forgery attempt — on callers
// that merely hung up.
//
// A verifier that skips the exp check (skipExpiry) has no ErrExpired here at all: go-oidc returns
// it no TokenExpiredError, and the exp case below is passed over, so a token whose signature
// failed is a signature failure (or ErrIssuerUnavailable) whatever its payload's exp says.
func (v *Verifier) classify(ctx context.Context, raw string, err, keySetErr error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%w: %v", ErrCancelled, ctxErr)
	}
	var expired *gooidc.TokenExpiredError
	if errors.As(err, &expired) {
		return fmt.Errorf("%w at %s", ErrExpired, expired.Expiry.UTC().Format(time.RFC3339))
	}
	claims, decodeErr := decodeUnverifiedClaims(raw)
	switch {
	case decodeErr != nil:
		return fmt.Errorf("%w: %v", ErrMalformed, decodeErr)
	case !v.namesIssuer(claims.Issuer):
		return fmt.Errorf("%w: %q, want %q", ErrIssuer, claims.Issuer, v.issuer)
	case !slices.ContainsFunc(claims.Audience, v.lists):
		if len(v.byAudience) == 1 {
			return fmt.Errorf("%w: %q, want %q", ErrAudience, []string(claims.Audience), v.byAudience[0].audience)
		}
		listed := make([]string, len(v.byAudience))
		for i, each := range v.byAudience {
			listed[i] = each.audience
		}
		return fmt.Errorf("%w: %q, want one of %q", ErrAudience, []string(claims.Audience), listed)
	case !v.skipExpiry && claims.Expiry != 0 && time.Unix(int64(claims.Expiry), 0).Before(v.now()):
		return fmt.Errorf("%w at %s", ErrExpired, time.Unix(int64(claims.Expiry), 0).UTC().Format(time.RFC3339))
	case errors.Is(keySetErr, ErrIssuerUnavailable):
		return keySetErr
	case errors.Is(keySetErr, ErrKeySet):
		return fmt.Errorf("%w: %w", ErrIssuerUnavailable, keySetErr)
	default:
		return ErrSignature
	}
}

// lists reports whether audience is one of the verifier's listed audiences.
func (v *Verifier) lists(audience string) bool {
	return slices.ContainsFunc(v.byAudience, func(listed audienceVerifier) bool { return listed.audience == audience })
}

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

// tokenClaims are the claims a token carries about itself. They are read
// without verifying the signature and are used to classify a failure, never to
// authenticate anything.
type tokenClaims struct {
	Issuer   string   `json:"iss"`
	Audience audience `json:"aud"`
	Expiry   float64  `json:"exp"`
}

// audience is the "aud" claim, which OIDC allows to be a string or an array of
// strings.
type audience []string

func (a *audience) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

func decodeUnverifiedClaims(raw string) (tokenClaims, error) {
	var claims tokenClaims
	payload, err := tokenPayload(raw)
	if err != nil {
		return claims, err
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return claims, fmt.Errorf("payload is not a claim set: %w", err)
	}
	return claims, nil
}

// tokenPayload is the JSON payload of raw, a compact JWT, decoded from base64url without verifying
// anything.
func tokenPayload(raw string) ([]byte, error) {
	if !LooksLikeJWT(raw) {
		return nil, errors.New("not three dot-separated segments")
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw[strings.IndexByte(raw, '.')+1 : strings.LastIndexByte(raw, '.')])
	if err != nil {
		return nil, fmt.Errorf("payload is not base64url: %w", err)
	}
	return payload, nil
}

// stripSpaces is raw with every space removed (unicode.IsSpace), go-jose's own stripWhitespace,
// which its ParseSigned applied to every compact token before verify took the compact
// serialization only; verify applies it first so a token verifies exactly when it did before,
// the JSON serialization apart.
func stripSpaces(raw string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, raw)
}

// compactSerialization reports whether raw is a JWS in the compact serialization: three non-empty
// segments of the base64url alphabet, separated by dots. The JSON serialization, and anything
// else, is not.
func compactSerialization(raw string) bool {
	if !LooksLikeJWT(raw) {
		return false
	}
	for _, r := range raw {
		if r != '.' && r != '-' && r != '_' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}
