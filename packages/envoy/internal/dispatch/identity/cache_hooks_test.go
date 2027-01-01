//go:build testhooks

package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestForgetAllDropsEveryEntry(t *testing.T) {
	const email = "a.b+c@d.example"
	sessions := &testSessionStore{generations: map[string]int64{email: 3}}
	cookies := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: NewCache(clocktest.New(cacheStart))}
	if _, err := cookies.Login(cookieRequest(t, email, 3)); err != nil {
		t.Fatalf("the cookie of generation 3 before the reset: %v", err)
	}
	cache := cookies.Cache
	token, answer := keptToken("dsp_kept")
	read := cache.startRead()
	cache.KeepRecorded("bob@d.example", read)
	cache.KeepToken(token, answer, read, IdentityCacheTTL)

	sessions.generations[email] = 1
	if _, err := cookies.Login(cookieRequest(t, email, 1)); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the cookie of generation 1 with the entry of generation 3 kept: %v, want ErrNoIdentity", err)
	}
	before := cache.startRead()
	cache.ForgetAll()
	if cache.Recorded("bob@d.example") {
		t.Error("ForgetAll left a person's record")
	}
	if _, held := cache.Token(token); held {
		t.Error("ForgetAll left a token's entry")
	}
	reads := sessions.currentGenerationCalls
	if got, err := cookies.Login(cookieRequest(t, email, 1)); err != nil || got != email {
		t.Fatalf("the cookie of generation 1 after ForgetAll: %q, %v, want %s", got, err, email)
	}
	if sessions.currentGenerationCalls != reads+1 {
		t.Fatalf("the cookie after ForgetAll read the generation %d times, want once", sessions.currentGenerationCalls-reads)
	}
	cache.KeepToken(token, answer, before, IdentityCacheTTL)
	if _, held := cache.Token(token); held {
		t.Error("a read that began before ForgetAll was kept")
	}
}

// A process takes a token's use once a minute whatever the cache drops (TakeTokenUse): the first
// take of a token is true, and a take after ForgetToken and after ForgetAll is false, as is one
// a nanosecond short of TokenUseInterval after the first; one at that interval is true. Another
// token's take is its own, and a nil cache takes every use. Through JoinToken, a drop between two
// misses on a token keeps the second from joining the first's held lookup, so each lookup runs,
// and each may read the token's use as due.
//
// Control: ForgetToken clearing the takes answers a take again after the drop, and the row fails.
func TestATokensUseIsTakenOnceAMinuteWhateverTheDrops(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	hash, token := keptToken("dsp_used")
	cache.KeepToken(hash, token, cache.startRead(), time.Hour)
	if !cache.TakeTokenUse(hash) {
		t.Fatal("the first take of a token's use answered false, want true")
	}
	for _, drop := range []func(){func() { cache.ForgetToken(token.ID) }, cache.ForgetAll} {
		drop()
		if cache.TakeTokenUse(hash) {
			t.Fatalf("a token's use was taken again %s after the last, across a drop, want once a minute", fake.Now().Sub(cacheStart))
		}
	}
	fake.Set(cacheStart.Add(TokenUseInterval - time.Nanosecond))
	if cache.TakeTokenUse(hash) {
		t.Fatalf("a token's use was taken again %s after the last, want once a minute", TokenUseInterval-time.Nanosecond)
	}
	other, _ := keptToken("dsp_other")
	if !cache.TakeTokenUse(other) {
		t.Fatal("the first take of another token's use answered false, want true: each token's take is its own")
	}
	fake.Set(cacheStart.Add(TokenUseInterval))
	if !cache.TakeTokenUse(hash) {
		t.Fatalf("a token's use %s after the last take answered false, want true", TokenUseInterval)
	}
	if cache.TakeTokenUse(other) {
		t.Fatal("another token's use, taken a nanosecond short of a minute before, was taken again")
	}

	var none *Cache
	if !none.TakeTokenUse(hash) || !none.TakeTokenUse(hash) {
		t.Fatal("a nil cache answered a take false, want every take true")
	}

	testwait.Bubble(t, func(t testing.TB) {
		cache := NewCache(clocktest.New(cacheStart))
		hash, token := keptToken("dsp_joined")
		entered, release := make(chan struct{}), make(chan struct{})
		var lookups atomic.Int64
		lookUp := func(_ context.Context, hash [sha256.Size]byte, read Read) (KeptToken, bool, error) {
			if lookups.Add(1) == 1 {
				close(entered)
				<-release
			}
			cache.KeepToken(hash, token, read, time.Hour)
			return token, true, nil
		}
		first := joinToken(cache, hash, lookUp)
		testwait.Receive(t, "the first lookup to start", entered)
		cache.ForgetToken(token.ID)
		second := testwait.Receive(t, "the second caller's answer, from a lookup of its own", joinToken(cache, hash, lookUp))
		close(release)
		for n, got := range []tokenAnswer{testwait.Receive(t, "the first caller's answer", first), second} {
			if got.err != nil || !got.found || got.token.ID != token.ID {
				t.Fatalf("caller %d answered %+v, %t, %v, want the token", n+1, got.token, got.found, got.err)
			}
		}
		if n := lookups.Load(); n != 2 {
			t.Fatalf("the token was looked up %d times, want twice: the drop kept the second miss from joining the first", n)
		}
	})
}
