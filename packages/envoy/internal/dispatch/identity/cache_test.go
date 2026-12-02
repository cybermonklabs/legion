package identity

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// cacheStart is the moment each cache test's fake clock starts at.
var cacheStart = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// keptToken is a personal token's answer as a test keeps it, under the hash of name.
func keptToken(name string) ([sha256.Size]byte, KeptToken) {
	return sha256.Sum256([]byte(name)), KeptToken{ID: "id-" + name, Name: name, Owner: "alice@d.example", Scopes: []string{"person"}}
}

// R3, "an entry lives 5 seconds from its read": each kind of entry, a cookie's, a person's record
// and a personal token's, kept by a read that began 2 seconds before the keep, stands a nanosecond
// short of 5 seconds from the read's start and is gone at 5 seconds, 3 seconds after the keep. The
// time counts from the read, so the read's own latency shortens the entry and never lengthens it.
func TestAnEntryLivesFiveSecondsFromItsRead(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	hash, token := keptToken("dsp_lives")

	read := cache.Read()
	fake.Advance(2 * time.Second)
	cache.KeepSession("alice@d.example", 3, read, MembershipMaxAge)
	cache.KeepRecorded("bob@d.example", read)
	cache.KeepToken(hash, token, read, 90*24*time.Hour)

	standing := func() (session, recorded, tokenHeld bool) {
		generation, session := cache.Session("alice@d.example")
		if session && generation != 3 {
			t.Fatalf("the cookie's entry holds generation %d, want 3", generation)
		}
		kept, tokenHeld := cache.Token(hash)
		if tokenHeld && kept.ID != token.ID {
			t.Fatalf("the token's entry answers %+v, want %+v", kept, token)
		}
		return session, cache.Recorded("bob@d.example"), tokenHeld
	}
	fake.Set(cacheStart.Add(IdentityCacheTTL - time.Nanosecond))
	if session, recorded, held := standing(); !session || !recorded || !held {
		t.Fatalf("a nanosecond short of %s from the read: cookie %t, record %t, token %t, want each standing", IdentityCacheTTL, session, recorded, held)
	}
	fake.Set(cacheStart.Add(IdentityCacheTTL))
	if session, recorded, held := standing(); session || recorded || held {
		t.Fatalf("%s from the read: cookie %t, record %t, token %t, want none standing", IdentityCacheTTL, session, recorded, held)
	}
	if held := cache.order.Len(); held != 0 {
		t.Fatalf("the cache holds %d entries once each has ended and been looked up, want none", held)
	}
}

// R3, "a kept answer never outlives the membership confirmation's age limit or the token's
// expiry": a cookie whose confirmation stands 2 more seconds, and a token 3 seconds short of its
// expires_at, each by the database's measure at the read, end at that moment, not at 5 seconds.
// A time the read says has run out already keeps nothing, and neither does a keep the clock has
// passed the end of by the time it comes.
func TestAnEntryNeverOutlivesTheConfirmationOrTheTokensExpiry(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	hash, token := keptToken("dsp_expires")

	read := cache.Read()
	cache.KeepSession("alice@d.example", 0, read, 2*time.Second)
	cache.KeepToken(hash, token, read, 3*time.Second)
	fake.Set(cacheStart.Add(2*time.Second - time.Nanosecond))
	if _, held := cache.Session("alice@d.example"); !held {
		t.Fatal("the cookie's entry ended before its confirmation's 2 seconds")
	}
	fake.Set(cacheStart.Add(2 * time.Second))
	if _, held := cache.Session("alice@d.example"); held {
		t.Fatal("the cookie's entry outlived its confirmation, which ended 2 seconds after the read")
	}
	fake.Set(cacheStart.Add(3*time.Second - time.Nanosecond))
	if _, held := cache.Token(hash); !held {
		t.Fatal("the token's entry ended before its expires_at, 3 seconds after the read")
	}
	fake.Set(cacheStart.Add(3 * time.Second))
	if _, held := cache.Token(hash); held {
		t.Fatal("the token's entry outlived its expires_at, 3 seconds after the read")
	}

	read = cache.Read()
	cache.KeepToken(hash, token, read, 0)
	if held := cache.order.Len(); held != 0 {
		t.Errorf("a token the read found at its expires_at left %d entries in the cache, want none", held)
	}
	cache.KeepSession("alice@d.example", 0, read, -time.Minute)
	if held := cache.order.Len(); held != 0 {
		t.Errorf("a cookie whose confirmation the read found lapsed left %d entries in the cache, want none", held)
	}
	read = cache.Read()
	fake.Advance(time.Second)
	cache.KeepToken(hash, token, read, time.Second)
	if held := cache.order.Len(); held != 0 {
		t.Errorf("a keep that came once the token's time had run out left %d entries in the cache, want none", held)
	}
}

// The cache holds at most identityCacheEntries entries and drops the least recently used past
// that: filled to the bound, with the first entry looked up again so it is the most recently used,
// one more entry drops the second, the least recently used, and keeps the first and the newest.
// The bound counts every kind together.
func TestTheCacheDropsTheLeastRecentlyUsedEntryPastItsBound(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	read := cache.Read()
	login := func(n int) string { return fmt.Sprintf("person-%d@d.example", n) }
	for n := range identityCacheEntries {
		cache.KeepSession(login(n), 0, read, IdentityCacheTTL)
	}
	if held := cache.order.Len(); held != identityCacheEntries {
		t.Fatalf("filled to its bound, the cache holds %d entries, want %d", held, identityCacheEntries)
	}
	if _, held := cache.Session(login(0)); !held {
		t.Fatal("the first entry was dropped before the cache passed its bound")
	}
	hash, token := keptToken("dsp_past_the_bound")
	cache.KeepToken(hash, token, read, IdentityCacheTTL)
	if held := cache.order.Len(); held != identityCacheEntries {
		t.Errorf("one past its bound, the cache holds %d entries, want %d", held, identityCacheEntries)
	}
	if _, held := cache.Session(login(1)); held {
		t.Error("the least recently used entry was kept past the bound")
	}
	if _, held := cache.Session(login(0)); !held {
		t.Error("the entry looked up last was dropped in its place")
	}
	if _, held := cache.Token(hash); !held {
		t.Error("the newest entry was dropped")
	}
}

// R3, "the process that writes a revocation drops its own kept answer for that credential at
// once": ForgetLogin drops the login's cookie entry and its record, and no other login's;
// ForgetToken drops a token's entry by its id, which is all a revoke and a scope change know of
// it, and no other token's. A read that began before a drop keeps nothing, since the revocation
// may have committed while it ran; one that began after it keeps its answer.
func TestForgetDropsTheLoginsAndTheTokensEntries(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	revoked, revokedToken := keptToken("dsp_revoked")
	kept, keptAnswer := keptToken("dsp_kept")
	read := cache.Read()
	cache.KeepSession("alice@d.example", 0, read, IdentityCacheTTL)
	cache.KeepRecorded("alice@d.example", read)
	cache.KeepSession("bob@d.example", 0, read, IdentityCacheTTL)
	cache.KeepToken(revoked, revokedToken, read, IdentityCacheTTL)
	cache.KeepToken(kept, keptAnswer, read, IdentityCacheTTL)

	cache.ForgetLogin("alice@d.example")
	if _, held := cache.Session("alice@d.example"); held {
		t.Error("ForgetLogin left the login's cookie entry")
	}
	if cache.Recorded("alice@d.example") {
		t.Error("ForgetLogin left the login's record")
	}
	if _, held := cache.Session("bob@d.example"); !held {
		t.Error("ForgetLogin dropped another login's cookie entry")
	}
	cache.ForgetToken(revokedToken.ID)
	if _, held := cache.Token(revoked); held {
		t.Error("ForgetToken left the token's entry")
	}
	if _, held := cache.Token(kept); !held {
		t.Error("ForgetToken dropped another token's entry")
	}

	before := cache.Read()
	cache.ForgetToken(revokedToken.ID)
	cache.KeepToken(revoked, revokedToken, before, IdentityCacheTTL)
	cache.KeepSession("alice@d.example", 0, before, IdentityCacheTTL)
	if _, held := cache.Token(revoked); held {
		t.Error("a read that began before the token's drop was kept")
	}
	if _, held := cache.Session("alice@d.example"); held {
		t.Error("a read that began before a drop was kept")
	}
	after := cache.Read()
	cache.KeepToken(revoked, revokedToken, after, IdentityCacheTTL)
	if _, held := cache.Token(revoked); !held {
		t.Error("a read that began after the drop was not kept")
	}
}

// The cookie rules of CookieIdentity on a cache: a cookie of the entry's generation resolves from
// the entry with no statement; a cookie of a newer generation, which a sign-in after a sign-out on
// another process carries, reads through and replaces the entry, and the cookie of the entry's old
// generation is then refused with no statement; a cookie of an older generation than the entry's is
// refused with no statement. A cookie whose read does not resolve is kept for nothing.
func TestANewerCookieGenerationReadsThroughAndAnOlderOneIsRefused(t *testing.T) {
	const email = "a.b+c@d.example"
	sessions := &testSessionStore{generations: map[string]int64{email: 1}}
	fake := clocktest.New(cacheStart)
	cookies := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: NewCache(fake)}
	login := func(generation int64) (int, error) {
		t.Helper()
		before := sessions.currentGenerationCalls
		got, err := cookies.Login(cookieRequest(t, email, generation))
		if err == nil && got != email {
			t.Fatalf("a cookie of generation %d resolved to %q, want %q", generation, got, email)
		}
		return sessions.currentGenerationCalls - before, err
	}

	if reads, err := login(1); err != nil || reads != 1 {
		t.Fatalf("the first cookie of generation 1: %d reads, %v, want one read and the person", reads, err)
	}
	for range 3 {
		if reads, err := login(1); err != nil || reads != 0 {
			t.Fatalf("the cookie of the entry's generation: %d reads, %v, want none and the person", reads, err)
		}
	}
	if reads, err := login(0); !errors.Is(err, ErrNoIdentity) || reads != 0 {
		t.Fatalf("a cookie of an older generation than the entry's: %d reads, %v, want none and ErrNoIdentity", reads, err)
	}

	// Another process signed the person out and in again: the database holds generation 2, and
	// this process's entry still says 1.
	sessions.generations[email] = 2
	if reads, err := login(2); err != nil || reads != 1 {
		t.Fatalf("a cookie of a newer generation than the entry's: %d reads, %v, want one read and the person", reads, err)
	}
	if reads, err := login(2); err != nil || reads != 0 {
		t.Fatalf("the newer cookie once its read replaced the entry: %d reads, %v, want none and the person", reads, err)
	}
	if reads, err := login(1); !errors.Is(err, ErrNoIdentity) || reads != 0 {
		t.Fatalf("the cookie of the replaced entry's generation: %d reads, %v, want none and ErrNoIdentity", reads, err)
	}

	// A cookie newer than the database's generation reads through, is refused, and leaves the
	// entry as it was.
	if reads, err := login(3); !errors.Is(err, ErrNoIdentity) || reads != 1 {
		t.Fatalf("a cookie newer than the database's generation: %d reads, %v, want one read and ErrNoIdentity", reads, err)
	}
	if reads, err := login(2); err != nil || reads != 0 {
		t.Fatalf("the entry's cookie after a refused read: %d reads, %v, want none and the person", reads, err)
	}
	fake.Advance(IdentityCacheTTL)
	if reads, err := login(2); err != nil || reads != 1 {
		t.Fatalf("the entry's cookie once its entry ended: %d reads, %v, want one read and the person", reads, err)
	}
}
