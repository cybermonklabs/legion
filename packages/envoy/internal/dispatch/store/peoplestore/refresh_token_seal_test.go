package peoplestore

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
)

func testSigningKey() auth.SigningKeys { return auth.SingleSigningKey("signing-key") }

func signingKeys(t *testing.T, setting string) auth.SigningKeys {
	t.Helper()
	keys, err := auth.ParseSigningKeys(setting)
	if err != nil {
		t.Fatalf("ParseSigningKeys(%q): %v", setting, err)
	}
	return keys
}

func TestRefreshTokenSealDrawsAFreshNonce(t *testing.T) {
	t.Parallel()
	seal := newRefreshTokenSeal(testSigningKey())
	if a, b := seal.seal("alice@d.example", "refresh-v1"), seal.seal("alice@d.example", "refresh-v1"); a == b {
		t.Fatalf("sealing one token twice stored %q both times, want a fresh nonce each time", a)
	}
}

func TestRefreshTokenSealOpensAStoredV1Value(t *testing.T) {
	t.Parallel()
	for _, keys := range []auth.SigningKeys{testSigningKey(), signingKeys(t, "rotated-signing-key signing-key")} {
		token, err := newRefreshTokenSeal(keys).open("alice@d.example", "v1:r0BoP-FEdLZtGu05-m8CAo8qzvy77FVWOv8itleQYmrMtd_r_rQ")
		if err != nil || token != "refresh-v1" {
			t.Fatalf("open under %d keys = %q, %v; want refresh-v1", len(keys.Fingerprints()), token, err)
		}
	}
}

func TestRefreshTokenSealOpensASealMadeUnderEitherKey(t *testing.T) {
	t.Parallel()
	for _, sealer := range []string{"K0", "K1 K0", "K0 K1"} {
		sealed := newRefreshTokenSeal(signingKeys(t, sealer)).seal("alice@d.example", "refresh-"+sealer)
		for _, opener := range []string{"K1 K0", "K0 K1"} {
			token, err := newRefreshTokenSeal(signingKeys(t, opener)).open("alice@d.example", sealed)
			if err != nil || token != "refresh-"+sealer {
				t.Errorf("a seal made under %q, opened under %q = %q, %v; want refresh-%s", sealer, opener, token, err, sealer)
			}
		}
	}
	if _, err := newRefreshTokenSeal(signingKeys(t, "K0")).open("alice@d.example", newRefreshTokenSeal(signingKeys(t, "K1 K0")).seal("alice@d.example", "refresh")); err == nil {
		t.Errorf("a seal made under \"K1 K0\" opened under K0 alone, want it sealed under K1")
	}
}

func TestRefreshTokenSealRefusesAValueSealedUnderNoKeyOfTheSet(t *testing.T) {
	t.Parallel()
	sealed := newRefreshTokenSeal(signingKeys(t, "K2")).seal("alice@d.example", "refresh")
	if token, err := newRefreshTokenSeal(signingKeys(t, "K1 K0")).open("alice@d.example", sealed); err == nil {
		t.Errorf("a seal made under K2 opened under \"K1 K0\" as %q", token)
	}
	ownSeal := newRefreshTokenSeal(signingKeys(t, "K1 K0")).seal("alice@d.example", "refresh")
	if token, err := newRefreshTokenSeal(signingKeys(t, "K1 K0")).open("bob@d.example", ownSeal); err == nil {
		t.Errorf("alice's seal opened for bob as %q", token)
	}
}
