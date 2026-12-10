package oidc

import (
	"context"
	"crypto"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// twoIssuers starts two issuers, each publishing one key, and the set naming them first and
// second, with no key-set spacing. The set is armed at the test's give-up (testwait.BoundArm), so
// a slow runner is not taken for an issuer that never answered.
func twoIssuers(t *testing.T) (set *IssuerSet, first, second *oidctest.Issuer, firstKey, secondKey *oidctest.Key) {
	t.Helper()
	first, second = oidctest.New(t), oidctest.New(t)
	firstKey, secondKey = first.PublishKey(t, "signing-key"), second.PublishKey(t, "signing-key")
	set = NewIssuerSet([]NamedIssuer{{Name: "first", URL: first.URL()}, {Name: "second", URL: second.URL()}}, 0, WithWaitArm(testwait.BoundArm(t)))
	return set, first, second, firstKey, secondKey
}

// reads is how often issuer's discovery document and key set have been read.
func reads(issuer *oidctest.Issuer) [2]int {
	return [2]int{issuer.DiscoveryRequests(), issuer.JWKSFetches()}
}

// Key answers the key the issuer named by URL publishes, and reads nothing of the other issuer
// for it. An issuer the set does not name is ErrIssuer and reads nothing. A key the issuer does
// not publish is ErrNoKey and not ErrIssuerUnavailable; an issuer whose discovery document or key
// set cannot be read is ErrIssuerUnavailable, the key set's failure carrying ErrKeySet, while the
// other issuer's keys still answer.
func TestAnIssuerSetAnswersEachIssuersKey(t *testing.T) {
	set, first, second, _, _ := twoIssuers(t)
	ctx := context.Background()
	firstKey, err := set.Key(ctx, first.URL(), "signing-key", testAlgorithm)
	if err != nil {
		t.Fatalf("Key(the first issuer's key) = %v", err)
	}
	if got := reads(second); got != [2]int{} {
		t.Fatalf("the first issuer's key read the second issuer's discovery document and key set %v times, want none", got)
	}
	secondKey, err := set.Key(ctx, second.URL(), "signing-key", testAlgorithm)
	if err != nil {
		t.Fatalf("Key(the second issuer's key) = %v", err)
	}
	if firstKey.(interface{ Equal(crypto.PublicKey) bool }).Equal(secondKey) {
		t.Fatal("the two issuers answered one key under one key id, want each its own")
	}

	third := oidctest.New(t)
	third.PublishKey(t, "signing-key")
	if _, err := set.Key(ctx, third.URL(), "signing-key", testAlgorithm); !errors.Is(err, ErrIssuer) {
		t.Fatalf("Key(an issuer the set does not name) = %v, want ErrIssuer", err)
	}
	if got := reads(third); got != [2]int{} {
		t.Fatalf("an issuer the set does not name was read %v times, want none", got)
	}
	if _, err := set.Key(ctx, first.URL(), "never-published", testAlgorithm); !errors.Is(err, ErrNoKey) || errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Key(a key the first issuer does not publish) = %v, want ErrNoKey and not ErrIssuerUnavailable", err)
	}

	unread, down, up, _, _ := twoIssuers(t)
	down.FailDiscovery(http.StatusServiceUnavailable)
	if _, err := unread.Key(ctx, down.URL(), "signing-key", testAlgorithm); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Key(an issuer whose discovery document cannot be read) = %v, want ErrIssuerUnavailable", err)
	}
	if _, err := unread.Key(ctx, up.URL(), "signing-key", testAlgorithm); err != nil {
		t.Fatalf("Key(the other issuer's key while the first cannot be read) = %v", err)
	}
	keyless, _, failing, _, _ := twoIssuers(t)
	failing.FailKeys(http.StatusServiceUnavailable)
	if _, err := keyless.Key(ctx, failing.URL(), "signing-key", testAlgorithm); !errors.Is(err, ErrIssuerUnavailable) || !errors.Is(err, ErrKeySet) {
		t.Fatalf("Key(an issuer whose key set cannot be read) = %v, want ErrIssuerUnavailable carrying ErrKeySet", err)
	}
}

// setKeys is the issuer of set whose URL is url as a KeySource, read through the set
// (IssuerSet.Key).
type setKeys struct {
	set *IssuerSet
	url string
}

func (k setKeys) Key(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	return k.set.Key(ctx, k.url, kid, alg)
}

// A Verifier over an issuer of a set (NewWithKeys) verifies that issuer's tokens for its audience
// and reads the issuer's discovery document only through the set, so two verifiers of different
// audiences over one issuer of the set read it once between them. While the set cannot read the
// issuer, the verifier answers its tokens ErrIssuerUnavailable and not ErrSignature, both before
// the discovery document is read and while the key set cannot be.
func TestAVerifierOverAnIssuerOfASetReadsItThroughTheSet(t *testing.T) {
	const audience = "another-audience"
	set, first, _, firstKey, _ := twoIssuers(t)
	ctx := context.Background()
	keys := setKeys{set: set, url: first.URL()}
	verifier := NewWithKeys(first.URL(), audience, keys)
	other := NewWithKeys(first.URL(), testAudience, keys)
	if claims, err := verifier.Verify(ctx, first.Mint(t, firstKey, first.Claims(testSubject, audience))); err != nil || claims.Subject != testSubject {
		t.Fatalf("Verify(the issuer's token for the verifier's audience) = %+v, %v; want %s", claims, err, testSubject)
	}
	if _, err := verifier.Verify(ctx, first.Mint(t, firstKey, first.Claims(testSubject, testAudience))); !errors.Is(err, ErrAudience) {
		t.Fatalf("Verify(the issuer's token for another audience) = %v, want ErrAudience", err)
	}
	if _, err := other.Verify(ctx, first.Mint(t, firstKey, first.Claims(testSubject, testAudience))); err != nil {
		t.Fatalf("other.Verify(the issuer's token for the other audience) = %v", err)
	}
	if got := first.DiscoveryRequests(); got != 1 {
		t.Fatalf("the issuer's discovery document was read %d times, want once: the verifiers read it through the set", got)
	}

	for name, fail := range map[string]func(*oidctest.Issuer){
		"whose discovery document cannot be read": func(issuer *oidctest.Issuer) { issuer.FailDiscovery(http.StatusServiceUnavailable) },
		"whose key set cannot be read":            func(issuer *oidctest.Issuer) { issuer.FailKeys(http.StatusServiceUnavailable) },
	} {
		t.Run(name, func(t *testing.T) {
			set, down, _, downKey, _ := twoIssuers(t)
			fail(down)
			verifier := NewWithKeys(down.URL(), audience, setKeys{set: set, url: down.URL()})
			if _, err := verifier.Verify(ctx, down.Mint(t, downKey, down.Claims(testSubject, audience))); !errors.Is(err, ErrIssuerUnavailable) || errors.Is(err, ErrSignature) {
				t.Fatalf("Verify(a token of an issuer the set cannot read) = %v, want ErrIssuerUnavailable and not ErrSignature", err)
			}
		})
	}
}

// Boot tries every issuer once and answers which it read, in the set's order; Run then reads the
// one that failed once it answers and reports it once, and never reports one Boot read.
func TestAnIssuerSetBootsAndReadsTheRestInTheBackground(t *testing.T) {
	set, first, second, _, _ := twoIssuers(t)
	first.FailDiscovery(http.StatusServiceUnavailable)
	// A failed read holds the next one back for discoveryRetrySpacing; on a clock of its own, the
	// first issuer can be moved past it so Run reads at once rather than after its wait.
	clock := newTestClock()
	set.entries[0].keys.now = clock.Now
	ctx := context.Background()

	want := []IssuerRead{{Issuer: NamedIssuer{Name: "first", URL: first.URL()}}, {Issuer: NamedIssuer{Name: "second", URL: second.URL()}, Read: true}}
	if got := set.Boot(ctx); !slices.Equal(got, want) {
		t.Fatalf("Boot = %+v, want %+v", got, want)
	}

	first.FailDiscovery(0)
	clock.advance(discoveryRetrySpacing)

	var mu sync.Mutex
	var reported []NamedIssuer
	runCtx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	set.Run(runCtx, func(issuer NamedIssuer) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, issuer)
	})
	if runCtx.Err() != nil {
		t.Fatal("Run did not return once the first issuer was read")
	}
	if want := []NamedIssuer{{Name: "first", URL: first.URL()}}; !slices.Equal(reported, want) {
		t.Fatalf("Run reported %+v, want the first issuer alone, once", reported)
	}
}

// An issuer set gives each issuer's key set the failure spacing its caller names (NewIssuerSet):
// once a key set it holds is stale and the issuer's key set fails, the Key calls that arrive go on
// answering from the set it holds, and cost the issuer one read of it with the broker's spacing,
// or one read each with none.
func TestAnIssuerSetSpacesTheRefreshOfAKeySetItHolds(t *testing.T) {
	for _, c := range []struct {
		name    string
		spacing time.Duration
		reads   int
	}{
		{name: "spaced as the broker spaces it", spacing: DefaultKeysFailureSpacing, reads: 1},
		{name: "with no spacing", reads: spacedCalls},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer := oidctest.New(t)
			issuer.PublishKey(t, "signing-key")
			set := NewIssuerSet([]NamedIssuer{{URL: issuer.URL()}}, c.spacing, WithWaitArm(testwait.BoundArm(t)))
			ctx := context.Background()
			if _, err := set.Key(ctx, issuer.URL(), "signing-key", testAlgorithm); err != nil {
				t.Fatalf("Key(the first call): %v", err)
			}
			keys, err := set.entries[0].keys.discover(ctx)
			if err != nil {
				t.Fatalf("the discovered key set: %v", err)
			}
			// Every Key call finds the set past Lifetime + MinRefresh, so it reads the key set
			// first and the set held is only ever the fallback.
			keys.Lifetime, keys.MinRefresh = 0, 0
			issuer.FailKeys(http.StatusServiceUnavailable)
			before := issuer.JWKSFetches()
			for i := range spacedCalls {
				if _, err := set.Key(ctx, issuer.URL(), "signing-key", testAlgorithm); err != nil {
					t.Fatalf("Key, call %d, with the stale key set failing: %v, want it answered from the set held", i+1, err)
				}
			}
			if reads := issuer.JWKSFetches() - before; reads != c.reads {
				t.Fatalf("%d Key calls read the failing key set %d times, want %d", spacedCalls, reads, c.reads)
			}
		})
	}
}

// A provider that discovers its own issuers uses the fixture's existing boot reader, including
// its key cache's clock. A failed key read recovers only after that clock passes the spacing. The
// boot reader's key cache reads the issuer under the test's give-up (testwait.BoundArm), as
// twoIssuers' set does; the set itself reads no issuer and takes no arm, so the reader sees the
// discovery attempt's own deadline.
func TestAnIssuerSetKeepsItsBootReadersKeyCacheAndClock(t *testing.T) {
	issuer := oidctest.New(t)
	issuer.PublishKey(t, "signing-key")
	keys, err := NewKeys(testwait.Context(t), issuer.URL(), WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	clock := newTestClock()
	keys.Now = clock.Now
	read := func(ctx context.Context, url string) (*Keys, error) {
		if url != issuer.URL() {
			return nil, errors.New("read an issuer the set does not name")
		}
		if _, bounded := ctx.Deadline(); !bounded {
			return nil, errors.New("the key reader received no discovery-attempt deadline")
		}
		return keys, nil
	}
	set := NewIssuerSet([]NamedIssuer{{URL: issuer.URL()}}, DefaultKeysFailureSpacing, WithKeysReader(read))
	want := []IssuerRead{{Issuer: NamedIssuer{URL: issuer.URL()}, Read: true}}
	if got := set.Boot(context.Background()); !slices.Equal(got, want) {
		t.Fatalf("Boot = %+v, want %+v", got, want)
	}
	issuer.FailKeys(http.StatusServiceUnavailable)
	if _, err := set.Key(context.Background(), issuer.URL(), "signing-key", testAlgorithm); !errors.Is(err, ErrKeySet) {
		t.Fatalf("Key(the unreadable set) = %v, want ErrKeySet", err)
	}
	issuer.FailKeys(0)
	if _, err := set.Key(context.Background(), issuer.URL(), "signing-key", testAlgorithm); !errors.Is(err, ErrKeySet) {
		t.Fatalf("Key(before the owned clock passes the spacing) = %v, want the kept ErrKeySet", err)
	}
	clock.advance(DefaultKeysFailureSpacing)
	if _, err := set.Key(context.Background(), issuer.URL(), "signing-key", testAlgorithm); err != nil {
		t.Fatalf("Key(after the owned clock passes the spacing) = %v, want the issuer's key", err)
	}
	if issuer.DiscoveryRequests() != 1 {
		t.Fatalf("discovery was read %d times, want once: every key lookup must retain the supplied cache", issuer.DiscoveryRequests())
	}
}
