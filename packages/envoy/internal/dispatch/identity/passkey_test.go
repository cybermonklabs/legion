package identity

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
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
		party := p.relyingParties[origin]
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
