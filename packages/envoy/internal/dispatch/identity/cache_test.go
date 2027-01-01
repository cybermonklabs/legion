package identity

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

var cacheStart = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func keptToken(name string) ([sha256.Size]byte, KeptToken) {
	return sha256.Sum256([]byte(name)), KeptToken{ID: "id-" + name, Name: name, Owner: "alice@d.example", Scopes: []string{"person"}}
}

func TestAnEntryLivesFiveSecondsFromItsRead(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	hash, token := keptToken("dsp_lives")

	read := cache.startRead()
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

func TestAnEntryNeverOutlivesTheConfirmationOrTheTokensExpiry(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	hash, token := keptToken("dsp_expires")

	read := cache.startRead()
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

	read = cache.startRead()
	cache.KeepToken(hash, token, read, 0)
	if held := cache.order.Len(); held != 0 {
		t.Errorf("a token the read found at its expires_at left %d entries in the cache, want none", held)
	}
	cache.KeepSession("alice@d.example", 0, read, -time.Minute)
	if held := cache.order.Len(); held != 0 {
		t.Errorf("a cookie whose confirmation the read found lapsed left %d entries in the cache, want none", held)
	}
	read = cache.startRead()
	fake.Advance(time.Second)
	cache.KeepToken(hash, token, read, time.Second)
	if held := cache.order.Len(); held != 0 {
		t.Errorf("a keep that came once the token's time had run out left %d entries in the cache, want none", held)
	}
}

func TestTheCacheDropsTheLeastRecentlyUsedEntryPastItsBound(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	read := cache.startRead()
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

func TestForgetDropsTheLoginsAndTheTokensEntries(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	revoked, revokedToken := keptToken("dsp_revoked")
	kept, keptAnswer := keptToken("dsp_kept")
	owned, ownedAnswer := keptToken("dsp_alice")
	revokedToken.Owner, keptAnswer.Owner = "bob@d.example", "bob@d.example"
	read := cache.startRead()
	cache.KeepSession("alice@d.example", 0, read, IdentityCacheTTL)
	cache.KeepRecorded("alice@d.example", read)
	cache.KeepSession("bob@d.example", 0, read, IdentityCacheTTL)
	cache.KeepToken(revoked, revokedToken, read, IdentityCacheTTL)
	cache.KeepToken(kept, keptAnswer, read, IdentityCacheTTL)
	cache.KeepToken(owned, ownedAnswer, read, IdentityCacheTTL)
	readHold := func(held bool) (Standing, error) {
		return cache.JoinHold(t.Context(), "alice@d.example", func(context.Context) (Standing, error) {
			return Standing{Held: held}, nil
		})
	}
	if hold, err := readHold(true); err != nil || !hold.Held {
		t.Fatalf("warm the recorded hold: %+v, %v", hold, err)
	}

	cache.ForgetLogin("alice@d.example")
	if _, held := cache.Session("alice@d.example"); held {
		t.Error("ForgetLogin left the login's cookie entry")
	}
	if cache.Recorded("alice@d.example") {
		t.Error("ForgetLogin left the login's record")
	}
	if hold, err := readHold(false); err != nil || hold.Held {
		t.Errorf("ForgetLogin left the recorded hold: %+v, %v", hold, err)
	}
	if _, held := cache.Token(owned); held {
		t.Error("ForgetLogin left the owner's token")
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

	before := cache.startRead()
	cache.ForgetToken(revokedToken.ID)
	cache.KeepToken(revoked, revokedToken, before, IdentityCacheTTL)
	cache.KeepSession("alice@d.example", 0, before, IdentityCacheTTL)
	if _, held := cache.Token(revoked); held {
		t.Error("a read that began before the token's drop was kept")
	}
	if _, held := cache.Session("alice@d.example"); held {
		t.Error("a read that began before a drop was kept")
	}
	after := cache.startRead()
	cache.KeepToken(revoked, revokedToken, after, IdentityCacheTTL)
	if _, held := cache.Token(revoked); !held {
		t.Error("a read that began after the drop was not kept")
	}
}

func TestForgettingALoginDropsCredentialsOfItsOwner(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	const owner = "alice@d.example"
	first, token := keptToken("dsp_first")
	second, spelled := keptToken("dsp_second")
	spelled.Owner = " Alice@D.Example "
	other, outsider := keptToken("dsp_other")
	outsider.Owner = "bob@d.example"
	before := cache.startRead()
	cache.KeepSession(owner, 1, before, IdentityCacheTTL)
	cache.KeepRecorded(owner, before)
	cache.KeepToken(first, token, before, IdentityCacheTTL)
	cache.KeepToken(second, spelled, before, IdentityCacheTTL)
	cache.KeepToken(other, outsider, before, IdentityCacheTTL)

	cache.ForgetLogin(owner)
	if _, kept := cache.Session(owner); kept || cache.Recorded(owner) {
		t.Fatal("the forgotten owner kept a cookie or person record")
	}
	if _, kept := cache.Token(first); kept {
		t.Error("the forgotten owner kept the first personal token")
	}
	if _, kept := cache.Token(second); kept {
		t.Error("the forgotten owner kept the token with a noncanonical owner")
	}
	if _, kept := cache.Token(other); !kept {
		t.Error("forgetting a login dropped another person's token")
	}
	cache.KeepToken(first, token, before, IdentityCacheTTL)
	cache.KeepSession(owner, 1, before, IdentityCacheTTL)
	if _, kept := cache.Token(first); kept {
		t.Error("the cache kept a personal-token read that began before the drop")
	}
	if _, kept := cache.Session(owner); kept {
		t.Error("the cache kept a cookie read that began before the drop")
	}
}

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

type heldSessionStore struct {
	*testSessionStore
	entered chan struct{}
	release chan struct{}
	ended   []error
}

func newHeldSessionStore(generations map[string]int64) *heldSessionStore {
	return &heldSessionStore{
		testSessionStore: &testSessionStore{generations: generations},
		entered:          make(chan struct{}, 4),
		release:          make(chan struct{}),
	}
}

func (s *heldSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	s.entered <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	s.mu.Lock()
	s.ended = append(s.ended, ctx.Err())
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	return s.testSessionStore.CurrentSessionGeneration(ctx, login)
}

func (s *heldSessionStore) readsEnded() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ended)
}

type loginAnswer struct {
	login string
	err   error
}

func loginOn(person Identity, request *http.Request) <-chan loginAnswer {
	answer := make(chan loginAnswer, 1)
	go func() {
		login, err := person.Login(request)
		answer <- loginAnswer{login, err}
	}()
	return answer
}

func heldCookies(sessions *heldSessionStore) CookieIdentity {
	return CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: NewCache(clocktest.New(cacheStart))}
}

func TestAJoinedReadOutlivesTheRequestThatStartedIt(t *testing.T) {
	const email = "a.b+c@d.example"
	first, second := cookieRequest(t, email, 1), cookieRequest(t, email, 1)
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newHeldSessionStore(map[string]int64{email: 1})
		cookies := heldCookies(sessions)
		ctx, end := context.WithCancel(context.Background())
		firstAnswer := loginOn(cookies, first.WithContext(ctx))
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		end()
		if got := testwait.Receive(t, "the first request's answer once it ended", firstAnswer); !errors.Is(got.err, context.Canceled) {
			t.Fatalf("the first request, ended while its read was held, answered %q, %v, want its context's error", got.login, got.err)
		}
		secondAnswer := loginOn(cookies, second)
		synctest.Wait()
		close(sessions.release)
		if got := testwait.Receive(t, "the second request's answer", secondAnswer); got.err != nil || got.login != email {
			t.Fatalf("the second request, which came while the first one's read was held, answered %q, %v, want %s", got.login, got.err, email)
		}
		if ended := sessions.readsEnded(); len(ended) != 1 || ended[0] != nil {
			t.Fatalf("the generation's reads returned with their contexts ended at %v, want one read, its context live", ended)
		}
	})
}

func TestAJoinedRefusalIsNotKeptForALaterRequest(t *testing.T) {
	const email = "a.b+c@d.example"
	requests := []*http.Request{cookieRequest(t, email, 0), cookieRequest(t, email, 0), cookieRequest(t, email, 0)}
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newHeldSessionStore(map[string]int64{})
		cookies := heldCookies(sessions)
		answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		answers = append(answers, loginOn(cookies, requests[1]))
		synctest.Wait()
		close(sessions.release)
		for n, answer := range answers {
			if got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer); !errors.Is(got.err, ErrNoIdentity) {
				t.Fatalf("request %d on a cookie of no session answered %q, %v, want ErrNoIdentity", n+1, got.login, got.err)
			}
		}
		if reads := len(sessions.readsEnded()); reads != 1 {
			t.Fatalf("the two requests read the generation %d times, want once between them", reads)
		}
		if _, err := sessions.EnsureSession(context.Background(), email); err != nil {
			t.Fatalf("establish the session: %v", err)
		}
		if login, err := cookies.Login(requests[2]); err != nil || login != email {
			t.Fatalf("the request once the database holds the session answered %q, %v, want %s", login, err, email)
		}
		if reads := len(sessions.readsEnded()); reads != 2 {
			t.Fatalf("the generation was read %d times across the three requests, want twice: the refusal kept for none", reads)
		}
	})
}

func TestADropDuringAJoinedReadKeepsNothingOfIt(t *testing.T) {
	const email = "a.b+c@d.example"
	requests := []*http.Request{cookieRequest(t, email, 1), cookieRequest(t, email, 1), cookieRequest(t, email, 1)}
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newHeldSessionStore(map[string]int64{email: 1})
		cookies := heldCookies(sessions)
		answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		answers = append(answers, loginOn(cookies, requests[1]))
		synctest.Wait()
		cookies.Cache.ForgetLogin(email)
		close(sessions.release)
		for n, answer := range answers {
			if got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer); got.err != nil || got.login != email {
				t.Fatalf("request %d answered %q, %v, want %s", n+1, got.login, got.err, email)
			}
		}
		if reads := len(sessions.readsEnded()); reads != 1 {
			t.Fatalf("the two requests read the generation %d times, want once between them", reads)
		}
		if login, err := cookies.Login(requests[2]); err != nil || login != email {
			t.Fatalf("the request after the joined read answered %q, %v, want %s", login, err, email)
		}
		if reads := len(sessions.readsEnded()); reads != 2 {
			t.Fatalf("the generation was read %d times across the three requests, want twice: the read the drop came during kept nothing", reads)
		}
	})
}

func TestARequestAfterADropJoinsNoReadThatBeganBeforeIt(t *testing.T) {
	const email = "a.b+c@d.example"
	requests := []*http.Request{cookieRequest(t, email, 1), cookieRequest(t, email, 1), cookieRequest(t, email, 1)}
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newHeldSessionStore(map[string]int64{email: 1})
		cookies := heldCookies(sessions)
		answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		cookies.Cache.ForgetLogin(email)
		answers = append(answers, loginOn(cookies, requests[1]))
		testwait.Receive(t, "the second request's own read of the generation, after the drop", sessions.entered)
		close(sessions.release)
		for n, answer := range answers {
			if got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer); got.err != nil || got.login != email {
				t.Fatalf("request %d answered %q, %v, want %s", n+1, got.login, got.err, email)
			}
		}
		if login, err := cookies.Login(requests[2]); err != nil || login != email {
			t.Fatalf("the request after the two reads answered %q, %v, want %s", login, err, email)
		}
		if reads := len(sessions.readsEnded()); reads != 2 {
			t.Fatalf("the generation was read %d times across the three requests, want twice: the second read kept", reads)
		}
	})
}

type snapshotSessionStore struct {
	*testSessionStore
	entered  chan struct{}
	releases []chan struct{}
	reads    atomic.Int64
}

func newSnapshotSessionStore(generations map[string]int64, held int) *snapshotSessionStore {
	s := &snapshotSessionStore{testSessionStore: &testSessionStore{generations: generations}, entered: make(chan struct{}, held)}
	for range held {
		s.releases = append(s.releases, make(chan struct{}))
	}
	return s
}

func (s *snapshotSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	generation, found, err := s.testSessionStore.CurrentSessionGeneration(ctx, login)
	if n := s.reads.Add(1); n <= int64(len(s.releases)) {
		s.entered <- struct{}{}
		select {
		case <-s.releases[n-1]:
		case <-ctx.Done():
			return 0, false, ctx.Err()
		}
	}
	return generation, found, err
}

func TestAJoinedAnswerOlderThanAnEntryStandsIsReadAgain(t *testing.T) {
	const email = "a.b+c@d.example"
	requests := []*http.Request{cookieRequest(t, email, 1), cookieRequest(t, email, 1)}
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newSnapshotSessionStore(map[string]int64{email: 1}, 1)
		fake := clocktest.New(cacheStart)
		cookies := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: NewCache(fake)}
		answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		if err := sessions.RevokeSessions(context.Background(), email); err != nil {
			t.Fatalf("end the sign-in: %v", err)
		}
		fake.Advance(IdentityCacheTTL)
		answers = append(answers, loginOn(cookies, requests[1]))
		synctest.Wait()
		close(sessions.releases[0])
		for n, answer := range answers {
			if got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer); got.err == nil {
				t.Fatalf("request %d, answered by a read that began %s before it reached the request and before the sign-in ended, resolved %q, want refused",
					n+1, IdentityCacheTTL, got.login)
			}
		}
		if reads := sessions.reads.Load(); reads < 2 || reads > 3 {
			t.Fatalf("the generation was read %d times, want the held read and one more for each request at most", reads)
		}
	})
}

func TestTwoJoinedAnswersInARowOlderThanAnEntryStandsAreRefused(t *testing.T) {
	const email = "a.b+c@d.example"
	requests := []*http.Request{cookieRequest(t, email, 1), cookieRequest(t, email, 1)}
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newSnapshotSessionStore(map[string]int64{email: 1}, 2)
		fake := clocktest.New(cacheStart)
		cookies := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: NewCache(fake)}
		answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		fake.Advance(IdentityCacheTTL)
		answers = append(answers, loginOn(cookies, requests[1]))
		synctest.Wait()
		close(sessions.releases[0])
		testwait.Receive(t, "the read again of the generation", sessions.entered)
		synctest.Wait()
		if err := sessions.RevokeSessions(context.Background(), email); err != nil {
			t.Fatalf("end the sign-in: %v", err)
		}
		fake.Advance(IdentityCacheTTL)
		close(sessions.releases[1])
		for n, answer := range answers {
			if got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer); !errors.Is(got.err, ErrStaleAnswer) {
				t.Fatalf("request %d, whose two reads each answered %s after they began, the second from before the sign-in ended, answered %q, %v, want ErrStaleAnswer",
					n+1, IdentityCacheTTL, got.login, got.err)
			}
		}
		if reads := sessions.reads.Load(); reads != 2 {
			t.Fatalf("the generation was read %d times, want twice: the held read and the read again, and no third", reads)
		}
	})
}

type tokenAnswer struct {
	token KeptToken
	found bool
	err   error
}

func joinToken(cache *Cache, hash [sha256.Size]byte, lookUp func(context.Context, [sha256.Size]byte, Read) (KeptToken, bool, error)) <-chan tokenAnswer {
	answer := make(chan tokenAnswer, 1)
	go func() {
		token, found, err := cache.JoinToken(context.Background(), hash, lookUp)
		answer <- tokenAnswer{token: token, found: found, err: err}
	}()
	return answer
}

func TestALateRefusalOfAJoinedTokenLookupIsHandedOn(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(cacheStart)
		cache := NewCache(fake)
		entered, release := make(chan struct{}), make(chan struct{})
		var lookups atomic.Int64
		lookUp := func(context.Context, [sha256.Size]byte, Read) (KeptToken, bool, error) {
			if lookups.Add(1) == 1 {
				close(entered)
				<-release
			}
			return KeptToken{ID: "a-revoked-token", Revoked: true}, true, nil
		}
		answer := joinToken(cache, sha256.Sum256([]byte("a revoked token")), lookUp)
		testwait.Receive(t, "the token's lookup to start", entered)
		fake.Advance(IdentityCacheTTL)
		close(release)
		got := testwait.Receive(t, "the caller's answer", answer)
		if got.err != nil || !got.found || !got.token.Revoked {
			t.Fatalf("a lookup that answered the token revoked %s after it began answered %+v, %t, %v, want the revoked token", IdentityCacheTTL, got.token, got.found, got.err)
		}
		if n := lookups.Load(); n != 1 {
			t.Fatalf("the token was looked up %d times, want once: a late refusal is handed on, not read again", n)
		}
	})
}

// A token whose expiry comes while its lookups run late is handed on expired: a personal token's
// lookup is held, and once the cache's clock is IdentityCacheTTL past its start it answers the
// token live, with 7 seconds left from that start (ExpiresBy), so the caller looks it up again.
// That lookup is held too, and once the clock is IdentityCacheTTL past its own start it answers
// the token live with 2 seconds left, an ExpiresBy the clock has passed. The caller gets that
// token from the two lookups, not ErrStaleAnswer: a token past its ExpiresBy admits nobody, so its
// age keeps no one out, and the caller refuses it as expired (api's personalTokenActor).
//
// Control: JoinToken's admits leaving ExpiresBy out answers ErrStaleAnswer, and the row fails.
func TestATokenWhoseExpiryComesDuringTwoLateLookupsIsHandedOnExpired(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(cacheStart)
		cache := NewCache(fake)
		entered := make(chan struct{})
		releases := []chan struct{}{make(chan struct{}), make(chan struct{})}
		left := []time.Duration{7 * time.Second, 2 * time.Second}
		var lookups atomic.Int64
		lookUp := func(_ context.Context, _ [sha256.Size]byte, read Read) (KeptToken, bool, error) {
			n := int(lookups.Add(1))
			if n <= len(releases) {
				entered <- struct{}{}
				<-releases[n-1]
			}
			return KeptToken{ID: "a-token-expiring", ExpiresBy: read.After(left[min(n, len(left))-1])}, true, nil
		}
		answer := joinToken(cache, sha256.Sum256([]byte("a token expiring")), lookUp)
		for n, release := range releases {
			testwait.Receive(t, fmt.Sprintf("lookup %d to start", n+1), entered)
			fake.Advance(IdentityCacheTTL)
			close(release)
		}
		got := testwait.Receive(t, "the caller's answer", answer)
		if got.err != nil || !got.found || !cache.Reached(got.token.ExpiresBy) {
			t.Fatalf("a token whose second lookup answered %s after it began, with %s left, answered %+v, %t, %v, want the token, past its ExpiresBy",
				IdentityCacheTTL, left[1], got.token, got.found, got.err)
		}
		if n := lookups.Load(); n != 2 {
			t.Fatalf("the token was looked up %d times, want twice: the late lookup and the one again", n)
		}
	})
}

// A cache's Now is the time on its clock, and a nil cache's is the zero time.
func TestACachesNowIsItsClocksTimeAndZeroOnANilCache(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	fake.Advance(time.Second)
	if now := cache.Now(); !now.Equal(cacheStart.Add(time.Second)) {
		t.Fatalf("the cache's Now is %s, want its clock's %s", now, cacheStart.Add(time.Second))
	}
	var none *Cache
	if now := none.Now(); !now.IsZero() {
		t.Fatalf("a nil cache's Now is %s, want the zero time", now)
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

// A take of a token's use stands for its whole minute however many other tokens take one
// (TakeTokenUse): once a token's use is taken, more tokens than the cache holds entries
// (identityCacheEntries) take theirs, and the token's take a nanosecond short of TokenUseInterval
// later is still false. At that interval every take has lapsed: the token's take is true, and the
// cache holds that take alone.
//
// Control: TakeTokenUse dropping the oldest take past identityCacheEntries takes answers the
// token's take true inside the minute, and the row fails.
func TestATokensUseIsHeldItsMinuteHoweverManyTokensTakeOne(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	hash, _ := keptToken("dsp_held")
	if !cache.TakeTokenUse(hash) {
		t.Fatal("the first take of a token's use answered false, want true")
	}
	const others = identityCacheEntries + 1
	for n := range others {
		var next [sha256.Size]byte
		binary.BigEndian.PutUint64(next[:], uint64(n))
		if !cache.TakeTokenUse(next) {
			t.Fatalf("the first take of token %d's use answered false, want true", n)
		}
	}
	fake.Set(cacheStart.Add(TokenUseInterval - time.Nanosecond))
	if cache.TakeTokenUse(hash) {
		t.Fatalf("a token's use was taken again %s after the last, once %d other tokens had taken theirs, want once a minute",
			TokenUseInterval-time.Nanosecond, others)
	}
	fake.Set(cacheStart.Add(TokenUseInterval))
	if !cache.TakeTokenUse(hash) {
		t.Fatalf("a token's use %s after the last take answered false, want true", TokenUseInterval)
	}
	if held, indexed := cache.uses.Len(), len(cache.usedAt); held != 1 || indexed != 1 {
		t.Fatalf("%s after %d tokens' takes the cache holds %d takes and indexes %d, want the one taken since",
			TokenUseInterval, others+1, held, indexed)
	}
}

// A kept answer's use write that fails keeps its claim and its take (TokenUse.Record): within
// TokenUseInterval of it no request writes the token's use again, on the same kept answer or on a
// new lookup's, since the take bounds the attempts, not the record. At the interval the next use
// is written.
//
// Control: a Record that gives its claim back on a failed write writes again on the same kept
// answer within the interval, and the row fails.
func TestAFailedTokenUseWriteKeepsItsTake(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	hash, _ := keptToken("dsp_failed_use")
	take := func() bool { return cache.TakeTokenUse(hash) }
	var writes int
	refused := errors.New("the database refused the use write")
	failing := func(context.Context) error { writes++; return refused }
	writing := func(context.Context) error { writes++; return nil }
	use := new(TokenUse)
	if err := use.Record(t.Context(), take, failing); !errors.Is(err, refused) {
		t.Fatalf("the failing use write answered %v, want its own error", err)
	}
	if err := use.Record(t.Context(), take, writing); err != nil {
		t.Fatalf("the next request on the same kept answer: %v", err)
	}
	if err := new(TokenUse).Record(t.Context(), take, writing); err != nil {
		t.Fatalf("the next request on a new lookup's answer: %v", err)
	}
	fake.Set(cacheStart.Add(TokenUseInterval - time.Nanosecond))
	if err := new(TokenUse).Record(t.Context(), take, writing); err != nil {
		t.Fatalf("a request a nanosecond short of %s after the failed write: %v", TokenUseInterval, err)
	}
	if writes != 1 {
		t.Fatalf("%d use writes within %s of a failed one, want that one alone: a failed write keeps its take", writes, TokenUseInterval)
	}
	fake.Set(cacheStart.Add(TokenUseInterval))
	if err := new(TokenUse).Record(t.Context(), take, writing); err != nil || writes != 2 {
		t.Fatalf("the request %s after the failed write: %v and %d writes, want the second write", TokenUseInterval, err, writes)
	}
}

const (
	readPanicLogged     = "identity: a joined identity read panicked"
	readPastBoundLogged = "identity: a joined identity read ran past its bound"
)

const sessionPanic = "the session store stand-in panicked"

type panickingSessionStore struct {
	*heldSessionStore
}

func (s panickingSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	_, _, _ = s.heldSessionStore.CurrentSessionGeneration(ctx, login)
	panic(sessionPanic)
}

var errLateIssuer = fmt.Errorf("oidc: refresh: %w: %w", oidc.ErrIssuerUnavailable,
	errors.New(`failed to parse Location header "https://id.example/%zz?token=told-by-the-issuer-not-a-secret"`))

type lateIssuerSessionStore struct {
	*heldSessionStore
}

func (s lateIssuerSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	_, _, _ = s.heldSessionStore.CurrentSessionGeneration(ctx, login)
	return 0, false, errLateIssuer
}

func loggedCookies(sessions auth.SessionStore, logs *logtest.Buffer) CookieIdentity {
	cache := NewCache(clocktest.New(cacheStart))
	cache.log = slog.New(slog.NewJSONHandler(logs, nil))
	return CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache}
}

func joinRecord(t testing.TB, logs *logtest.Buffer, event, login string) map[string]any {
	t.Helper()
	logged := logs.String()
	lines := logtest.JSONLines(t, logged)
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["msg"] != event {
		t.Fatalf("the cache logged:\n%s\nwant one ERROR record %q", logged, event)
	}
	if strings.Contains(logged, login) {
		t.Fatalf("the cache's record %s names the login %s, want no part of the credential", logged, login)
	}
	return lines[0]
}

func TestAJoinedReadThatPanicsIsLoggedOnce(t *testing.T) {
	const email = "a.b+c@d.example"
	requests := []*http.Request{cookieRequest(t, email, 1), cookieRequest(t, email, 1)}
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newHeldSessionStore(map[string]int64{email: 1})
		logs := &logtest.Buffer{}
		cookies := loggedCookies(panickingSessionStore{sessions}, logs)
		answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		answers = append(answers, loginOn(cookies, requests[1]))
		synctest.Wait()
		close(sessions.release)
		for n, answer := range answers {
			got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer)
			if got.err == nil || !strings.Contains(got.err.Error(), "identity read panicked: "+sessionPanic) {
				t.Fatalf("request %d, whose read panicked, answered %q, %v, want the panic's error", n+1, got.login, got.err)
			}
		}
		if reads := len(sessions.readsEnded()); reads != 1 {
			t.Fatalf("the two requests read the generation %d times, want once between them", reads)
		}
		record := joinRecord(t, logs, readPanicLogged, email)
		if record["panic"] != sessionPanic {
			t.Fatalf("the panic's record carries the panic %v, want %q", record["panic"], sessionPanic)
		}
		if stack, _ := record["stack"].(string); !strings.Contains(stack, "panickingSessionStore.CurrentSessionGeneration") {
			t.Fatalf("the panic's record carries the stack %q, want one naming panickingSessionStore.CurrentSessionGeneration", stack)
		}
	})
}

func TestAJoinedReadPastItsBoundIsLoggedOnce(t *testing.T) {
	const email = "a.b+c@d.example"
	for _, late := range []struct {
		name      string
		store     func(*heldSessionStore) auth.SessionStore
		err       error
		sentinels any
	}{
		{"the store's own deadline", func(held *heldSessionStore) auth.SessionStore { return held }, context.DeadlineExceeded, []any{"context.DeadlineExceeded"}},
		{"an issuer that fails late", func(held *heldSessionStore) auth.SessionStore { return lateIssuerSessionStore{held} }, errLateIssuer, nil},
	} {
		requests := []*http.Request{cookieRequest(t, email, 1), cookieRequest(t, email, 1)}
		testwait.Bubble(t, func(t testing.TB) {
			sessions := newHeldSessionStore(map[string]int64{email: 1})
			logs := &logtest.Buffer{}
			cookies := loggedCookies(late.store(sessions), logs)
			answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
			testwait.Receive(t, "the first request's read of the generation", sessions.entered)
			answers = append(answers, loginOn(cookies, requests[1]))
			synctest.Wait()
			pastBound := fmt.Sprintf("identity read past its %s bound", identityReadTimeout)
			for n, answer := range answers {
				got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer)
				if !errors.Is(got.err, late.err) || !strings.Contains(got.err.Error(), pastBound) {
					t.Fatalf("%s: request %d answered %q, %v, want %q", late.name, n+1, got.login, got.err, pastBound)
				}
			}
			if ended := sessions.readsEnded(); len(ended) != 1 || !errors.Is(ended[0], context.DeadlineExceeded) {
				t.Fatalf("%s: the generation's reads returned with their contexts ended at %v, want one read, past its deadline", late.name, ended)
			}
			record := joinRecord(t, logs, readPastBoundLogged, email)
			if types, _ := record["error_types"].([]any); record["bound"] != float64(identityReadTimeout) || !reflect.DeepEqual(record["sentinels"], late.sentinels) || len(types) == 0 {
				t.Fatalf("%s: the bound's record is %v, want the bound %d, the sentinels %v and the error's types", late.name, record, identityReadTimeout, late.sentinels)
			}
			if strings.Contains(logs.String(), "told-by-the-issuer") {
				t.Fatalf("%s: the log holds the issuer's words:\n%s", late.name, logs)
			}
		})
	}
}
