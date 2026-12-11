package identity

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPasskeyRelyingPartiesBindEachServedOrigin(t *testing.T) {
	t.Parallel()
	origins := []string{"https://dispatch.example", "https://served.example:8443"}
	p, err := NewPasskeys(origins, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for index, origin := range origins {
		options, ceremony, err := p.BeginSignIn(origin)
		if err != nil {
			t.Fatal(err)
		}
		wantID := []string{"dispatch.example", "served.example"}[index]
		if options.Response.RelyingPartyID != wantID || len(options.Response.AllowedCredentials) != 0 || ceremony.Origin != origin || ceremony.Enrollment {
			t.Fatalf("begin at %s: options %+v, ceremony %+v; want discoverable sign-in for %s", origin, options, ceremony, wantID)
		}
		party := p.relyingParties[origin].party
		if !slices.Equal(party.Config.RPOrigins, []string{origin}) {
			t.Fatalf("RP origins %v, want only %s", party.Config.RPOrigins, origin)
		}
	}
	if _, _, err := p.BeginSignIn("https://unserved.example"); !errors.Is(err, ErrPasskeyRefused) {
		t.Fatalf("begin at an unserved origin = %v, want ErrPasskeyRefused", err)
	}
}

func TestPasskeysWithoutConfiguredOriginsUseTheResolvedRequestOrigin(t *testing.T) {
	t.Parallel()
	for _, configured := range [][]string{nil, {}, {""}} {
		p, err := NewPasskeys(configured, nil, nil, nil)
		if err != nil {
			t.Fatalf("no configured origin: %v", err)
		}
		for _, origin := range []string{"http://localhost:1234", "https://dispatch.example"} {
			options, ceremony, err := p.BeginSignIn(origin)
			if err != nil || ceremony.Origin != origin || options == nil {
				t.Fatalf("begin at resolved origin %s = %+v, %+v, %v", origin, options, ceremony, err)
			}
		}
		if len(p.relyingParties) != 0 {
			t.Fatalf("request-resolved origins populated a host cache: %v", p.relyingParties)
		}
	}
}

func TestUnusablePasskeyOriginsRefuseBeforeAnyStoreAccess(t *testing.T) {
	t.Parallel()
	const ipv4 = "http://127.0.0.1:1234"
	const ipv6 = "http://[::1]:1234"
	const dns = "https://dispatch.example"
	for _, row := range []struct {
		name    string
		origins []string
		allowed string
	}{
		{name: "request_resolved", allowed: dns},
		{name: "ipv4_only", origins: []string{ipv4}},
		{name: "ipv6_only", origins: []string{ipv6}},
		{name: "ip_only", origins: []string{ipv4, ipv6}},
		{name: "mixed", origins: []string{ipv4, dns, ipv6}, allowed: dns},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// Nil dependencies make any store access fail; an unusable RP must be refused first.
			p, err := NewPasskeys(row.origins, nil, nil, nil)
			if err != nil {
				t.Fatalf("routing-valid origins must not prevent startup: %v", err)
			}
			for _, origin := range []string{ipv4, ipv6} {
				options, ceremony, err := p.BeginSignIn(origin)
				if !errors.Is(err, ErrPasskeyRefused) || options != nil || ceremony.Session.Challenge != "" {
					t.Errorf("sign-in begin at %s = %+v, %+v, %v; want typed refusal and no challenge", origin, options, ceremony, err)
				}
				enrollment, ceremony, err := p.BeginEnrollment(t.Context(), origin, "")
				if !errors.Is(err, ErrPasskeyRefused) || enrollment.CredentialCreation != nil || ceremony.Session.Challenge != "" {
					t.Errorf("enrollment begin at %s = %+v, %+v, %v; want typed refusal and no challenge", origin, enrollment, ceremony, err)
				}
				ceremony.Origin = origin
				ceremony.Session.Expires = time.Now().Add(time.Hour)
				ceremony.Session.Challenge = "unusable-origin"
				if _, _, err := p.FinishSignIn(t.Context(), origin, ceremony, strings.NewReader("{}")); !errors.Is(err, ErrPasskeyRefused) {
					t.Errorf("sign-in finish at %s = %v, want typed refusal before consuming a challenge", origin, err)
				}
				ceremony.Enrollment = true
				ceremony.LinkHash = make([]byte, sha256.Size)
				ceremony.UserHandle = make([]byte, 16)
				if _, _, err := p.FinishEnrollment(t.Context(), origin, ceremony, strings.NewReader("{}")); !errors.Is(err, ErrPasskeyRefused) {
					t.Errorf("enrollment finish at %s = %v, want typed refusal before any store access", origin, err)
				}
			}
			if row.allowed != "" {
				options, ceremony, err := p.BeginSignIn(row.allowed)
				if err != nil || options == nil || options.Response.RelyingPartyID != "dispatch.example" || ceremony.Session.Challenge == "" {
					t.Errorf("the DNS origin's own ceremony = %+v, %+v, %v", options, ceremony, err)
				}
			}
			if len(row.origins) != 0 {
				if _, _, err := p.BeginSignIn("https://unlisted.example"); !errors.Is(err, ErrPasskeyRefused) {
					t.Errorf("configured unusable origins admitted an unlisted DNS origin: %v", err)
				}
			}
		})
	}
}

func TestPasskeysStillRejectMalformedConfiguredOrigins(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"not-an-origin", "http://[invalid"} {
		if _, err := NewPasskeys([]string{"https://dispatch.example", origin}, nil, nil, nil); err == nil || errors.Is(err, ErrPasskeyRefused) {
			t.Errorf("malformed configured origin %q = %v, want a startup error, not a ceremony refusal", origin, err)
		}
	}
}

func TestPasskeyLinkHashRequiresTheUnpaddedTokenBytes(t *testing.T) {
	t.Parallel()
	token, hash, err := NewLinkToken()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 || hash != sha256.Sum256(raw) {
		t.Fatalf("token length %d, hash %x, decode %v; want the SHA-256 of 32 decoded bytes", len(raw), hash, err)
	}
	if got, ok := LinkHash(token); !ok || got != hash {
		t.Fatalf("LinkHash = %x, %t; want %x, true", got, ok, hash)
	}
	for _, malformed := range []string{"", token + "=", token + "\n", token[:10] + "\r\n" + token[10:], token[:42], strings.Repeat("A", 42) + "B", strings.Repeat("+", 43)} {
		if got, ok := LinkHash(malformed); ok || got != [32]byte{} {
			t.Errorf("malformed token %q names a link: %x, %t", malformed, got, ok)
		}
	}
}
