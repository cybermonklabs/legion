package brokertokens

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// grantsOf releases grant for every profile, or refuses each with err.
type grantsOf struct {
	grant    Grant
	err      error
	profiles []string
}

func (g *grantsOf) Grant(_ context.Context, profile string) (Grant, error) {
	g.profiles = append(g.profiles, profile)
	return g.grant, g.err
}

// registrations records each token registered as an installation's, and each installation the
// rate counter is told of.
type registrations struct {
	tokens        []string
	installations []int64
	expires       []time.Time
	seen          []string
}

func (r *registrations) RegisterInstallationToken(token string, installation int64, expires time.Time) {
	r.tokens, r.installations, r.expires = append(r.tokens, token), append(r.installations, installation), append(r.expires, expires)
}

func (r *registrations) SeeInstallation(app, installation int64, account string) {
	r.seen = append(r.seen, fmt.Sprintf("%d/%d/%s", app, installation, account))
}

// Call takes the profile's grant, registers its placeholder as a token of the writer App's
// installation until the grant ends, tells the rate counter of that installation on the write's
// owner, and answers a context that carries the grant; a refused grant registers nothing and
// tells nothing.
func TestCallRegistersThePlaceholderAndCarriesTheGrant(t *testing.T) {
	t.Parallel()
	ends := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
	grants := &grantsOf{grant: Grant{Placeholder: "placeholder-1", ExpiresAt: ends}}
	registered := &registrations{}
	ctx, grant, err := Call(t.Context(), grants, registered, "acme", GITHUB_MERGE_WINDOW_LABEL)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if carried, _ := ctx.Value(grantKey{}).(Grant); carried.Placeholder != "placeholder-1" || grant.Placeholder != "placeholder-1" {
		t.Fatalf("Call answered the grant %q and a context carrying %q; want placeholder-1 for both", grant.Placeholder, carried.Placeholder)
	}
	if len(grants.profiles) != 1 || grants.profiles[0] != GITHUB_MERGE_WINDOW_LABEL {
		t.Fatalf("Call asked for %v; want %s once", grants.profiles, GITHUB_MERGE_WINDOW_LABEL)
	}
	if len(registered.tokens) != 1 || registered.tokens[0] != "placeholder-1" || registered.installations[0] != WriterInstallationID || !registered.expires[0].Equal(ends) {
		t.Fatalf("Call registered %v of %v until %v; want placeholder-1 of %d until %s", registered.tokens, registered.installations, registered.expires, WriterInstallationID, ends)
	}
	if want := fmt.Sprintf("%d/%d/acme", WriterAppID, WriterInstallationID); len(registered.seen) != 1 || registered.seen[0] != want {
		t.Fatalf("Call told the rate counter of %v; want %s once", registered.seen, want)
	}
	refused := &grantsOf{err: errors.New("the broker refused the grant")}
	none := &registrations{}
	if _, _, err := Call(t.Context(), refused, none, "acme", GITHUB_MERGE_WINDOW_LABEL); err == nil || len(none.tokens) != 0 || len(none.seen) != 0 {
		t.Fatalf("Call with a refused grant = %v after %d registrations and %d installations told; want the refusal and none", err, len(none.tokens), len(none.seen))
	}
}

// Redact takes each credential of a grant out of a message: the placeholder, the proxy password
// and the Basic credential a call sends the proxy. It also takes out the start of one that a cut of
// GitHub's text left right before the cut's `…`, which a plain replace would leave.
func TestGrantRedactTakesOutEachCredentialAndTheStartACutLeft(t *testing.T) {
	t.Parallel()
	const password = "proxy-password-0123456789"
	proxy, err := url.Parse("http://agent-secrets:" + password + "@proxy.example:8080")
	if err != nil {
		t.Fatal(err)
	}
	g := Grant{Placeholder: "agent-secrets-placeholder-0123456789abcdef", proxy: proxy}
	basic := base64.StdEncoding.EncodeToString([]byte("agent-secrets:" + password))
	whole := g.Redact("denied " + g.Placeholder + " " + password + " " + basic)
	for _, credential := range []string{g.Placeholder, password, basic} {
		if strings.Contains(whole, credential) {
			t.Errorf("Redact of a message repeating each credential answered %q, which holds %q", whole, credential)
		}
	}
	if strings.Count(whole, "[redacted]") != 3 {
		t.Errorf("Redact of a message repeating each credential answered %q; want three [redacted]", whole)
	}
	cut := g.Redact(`{"message":"` + strings.Repeat("x", 20) + g.Placeholder[:12] + "…")
	if strings.Contains(cut, g.Placeholder[:4]) || !strings.HasSuffix(cut, "[redacted]…") {
		t.Errorf("Redact of a text cut 12 bytes into the placeholder answered %q; want it to end [redacted]… with no part of the placeholder", cut)
	}
}
