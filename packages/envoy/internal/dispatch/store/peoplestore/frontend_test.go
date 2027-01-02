package peoplestore

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const secondaryIssuer = "https://keycloak.example/realms/test-persons"

type frontendStores struct {
	database  *store.Store
	primary   *PgPeopleStore
	secondary *PgPeopleStore
	sessions  *PgSessionStore
}

// twoFrontends is one database of two sign-in frontends: the primary, whose store is the one every
// deployment had before, and a secondary one that signs people in through secondaryIssuer.
func twoFrontends(t *testing.T) frontendStores {
	t.Helper()
	database := storetest.Open(t)
	primary := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	return frontendStores{database: database, primary: primary, secondary: primary.ForFrontend(auth.SecondaryFrontend(secondaryIssuer)), sessions: NewPgSessionStore(database.Pool)}
}

func TestEachFrontendReadsOnlyTheRefreshTokenItsOwnSignInStored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stores := twoFrontends(t)
	for _, row := range []struct {
		name          string
		writer, other *PgPeopleStore
		issuer        string
	}{
		{"the primary's sign-in", stores.primary, stores.secondary, ""},
		{"the secondary's sign-in", stores.secondary, stores.primary, secondaryIssuer},
	} {
		email := "bound-" + randomDatabaseSuffix(t) + "@d.example"
		token := "refresh-" + randomDatabaseSuffix(t)
		if err := row.writer.SignInSubject(ctx, email, "subject", token, ""); err != nil {
			t.Fatal(err)
		}
		if stored := storedRefreshToken(t, stores.database, email); stored == nil || !strings.HasPrefix(*stored, sealedRefreshTokenPrefix) || strings.Contains(*stored, token) {
			t.Errorf("%s: the row holds %v, want a value sealed in the %s format that every release's plain-token retirement skips", row.name, stored, sealedRefreshTokenPrefix)
		}
		own, found, err := row.writer.Membership(ctx, email)
		if err != nil || !found || own.RefreshToken != token || !own.Confirmed || own.Issuer != row.issuer || own.Subject != "subject" {
			t.Errorf("%s at its own frontend = %+v, found %t, %v; want the token, confirmed, bound to %q", row.name, own, found, err, row.issuer)
		}
		foreign, found, err := row.other.Membership(ctx, email)
		if err != nil || !found || foreign.RefreshToken != "" || foreign.Confirmed || foreign.Issuer != row.issuer {
			t.Errorf("%s at the other frontend = %+v, found %t, %v; want no token, not confirmed, and the issuer %q it is bound to", row.name, foreign, found, err, row.issuer)
		}
	}
}

// A frontend that reads another frontend's sign-in neither confirms nor ends it: the row keeps its
// token and the address keeps its session generation.
func TestAFrontendNeitherConfirmsNorEndsTheOtherFrontendsSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stores := twoFrontends(t)
	for _, row := range []struct {
		name          string
		writer, other *PgPeopleStore
	}{
		{"the primary's sign-in", stores.primary, stores.secondary},
		{"the secondary's sign-in", stores.secondary, stores.primary},
	} {
		email := "judged-" + randomDatabaseSuffix(t) + "@d.example"
		token := "refresh-" + randomDatabaseSuffix(t)
		if err := row.writer.SignIn(ctx, email, token, ""); err != nil {
			t.Fatal(err)
		}
		generation, err := stores.sessions.EnsureSession(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		judged, _, err := row.writer.Membership(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		before := storedRefreshToken(t, stores.database, email)
		if confirmed, err := row.other.ConfirmJudged(ctx, email, judged, "refresh-next"); err != nil || confirmed {
			t.Errorf("%s: ConfirmJudged at the other frontend = %t, %v; want false", row.name, confirmed, err)
		}
		if ended, err := row.other.EndJudged(ctx, email, judged); err != nil || ended {
			t.Errorf("%s: EndJudged at the other frontend = %t, %v; want false", row.name, ended, err)
		}
		if after := storedRefreshToken(t, stores.database, email); after == nil || *after != *before {
			t.Errorf("%s: the other frontend changed the stored token", row.name)
		}
		if current, _, err := stores.sessions.CurrentSessionGeneration(ctx, email); err != nil || current != generation {
			t.Errorf("%s: the session generation is %d, %v; want %d", row.name, current, err, generation)
		}
		if own, _, err := row.writer.Membership(ctx, email); err != nil || own.RefreshToken != token {
			t.Errorf("%s at its own frontend afterwards = %+v, %v; want its token", row.name, own, err)
		}
	}
}

// A refresh token stored in plain text predates the frontends' binding, so it is the primary
// frontend's, to revoke at the primary's pool only. A secondary frontend's boot and sign-ins never
// send it to the secondary's pool.
func TestASecondaryFrontendNeverRevokesAPlainRefreshToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool, flow := revokingPool(t)
	secondary := NewPgPeopleStore(database.Pool, testSigningKey(), flow).ForFrontend(auth.SecondaryFrontend(secondaryIssuer))
	storePlainRefreshToken(t, database, "plain-1@d.example", "plain-token-1")
	storePlainRefreshToken(t, database, "plain-2@d.example", "plain-token-2")
	if retired, failed, err := secondary.RetirePlainRefreshTokens(ctx, nil); err != nil || retired != 0 || failed != 0 {
		t.Errorf("RetirePlainRefreshTokens at a secondary frontend = %d retired, %d failed, %v; want nothing done", retired, failed, err)
	}
	if kept := storedRefreshToken(t, database, "plain-1@d.example"); kept == nil || *kept != "plain-token-1" {
		t.Errorf("the plain token after a secondary frontend's boot is %v, want it kept for the primary's boot to revoke", kept)
	}
	if err := secondary.SignIn(ctx, "plain-2@d.example", "bound-token", ""); err != nil {
		t.Fatal(err)
	}
	if got := pool.RevocationRequests(); len(got) != 0 {
		t.Errorf("the secondary frontend's pool was sent %d revocations, want none", len(got))
	}
	if own, _, err := secondary.Membership(ctx, "plain-2@d.example"); err != nil || own.RefreshToken != "bound-token" || own.Issuer != secondaryIssuer {
		t.Errorf("the secondary frontend's sign-in over a plain token = %+v, %v; want its own token bound to %s", own, err, secondaryIssuer)
	}
}

// The primary frontend's boot still retires plain tokens at its pool, and never sends a secondary
// frontend's sealed token anywhere.
func TestThePrimaryFrontendRetiresOnlyPlainTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool, flow := revokingPool(t)
	primary := NewPgPeopleStore(database.Pool, testSigningKey(), flow)
	storePlainRefreshToken(t, database, "plain@d.example", "plain-token")
	if err := primary.ForFrontend(auth.SecondaryFrontend(secondaryIssuer)).SignIn(ctx, "tester@d.example", "bound-token", ""); err != nil {
		t.Fatal(err)
	}
	if retired, failed, err := primary.RetirePlainRefreshTokens(ctx, nil); err != nil || retired != 1 || failed != 0 {
		t.Fatalf("RetirePlainRefreshTokens at the primary = %d retired, %d failed, %v; want 1, 0", retired, failed, err)
	}
	if got := pool.RevocationRequests(); len(got) != 1 || got[0] != "plain-token" {
		t.Errorf("the primary's pool was sent %q to revoke, want only the plain token", got)
	}
}
