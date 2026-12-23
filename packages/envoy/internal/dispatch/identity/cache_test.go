package identity

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cacheStart is the moment each cache test's fake clock starts at.
var cacheStart = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// keptToken is a personal token's answer as a test keeps it, under the hash of name.
func keptToken(name string) ([sha256.Size]byte, KeptToken) {
	return sha256.Sum256([]byte(name)), KeptToken{ID: "id-" + name, Name: name, Owner: "alice@d.example", Scopes: []string{"person"}}
}

// "An entry lives 5 seconds from its read": each kind of entry, a cookie's, a person's record and
// a personal token's, kept by a read that began 2 seconds before the keep, stands a nanosecond
// short of 5 seconds from the read's start and is gone at 5 seconds, 3 seconds after the keep. The
// time counts from the read, so the read's own latency shortens the entry and never lengthens it.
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

// "A kept answer never outlives the membership confirmation's age limit or the token's expiry": a
// cookie whose confirmation stands 2 more seconds, and a token 3 seconds short of its
// expires_at, each by the database's measure at the read, end at that moment, not at 5 seconds.
// A time the read says has run out already keeps nothing, and neither does a keep the clock has
// passed the end of by the time it comes.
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

// The cache holds at most identityCacheEntries entries and drops the least recently used past
// that: filled to the bound, with the first entry looked up again so it is the most recently used,
// one more entry drops the second, the least recently used, and keeps the first and the newest.
// The bound counts every kind together.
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

// "The process that writes a revocation drops its own kept answer for that credential at once":
// ForgetLogin drops the login's cookie entry and its record, and no other login's;
// ForgetToken drops a token's entry by its id, which is all a revoke and a scope change know of
// it, and no other token's. A read that began before a drop keeps nothing, since the revocation
// may have committed while it ran; one that began after it keeps its answer.
func TestForgetDropsTheLoginsAndTheTokensEntries(t *testing.T) {
	fake := clocktest.New(cacheStart)
	cache := NewCache(fake)
	revoked, revokedToken := keptToken("dsp_revoked")
	kept, keptAnswer := keptToken("dsp_kept")
	read := cache.startRead()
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

// A browser suite's reset puts a login's session generation back to 0, which a cookie the next row
// signs in with then carries; an entry kept from before the reset holds a later generation, and
// refuses that cookie as older. ForgetAll drops every entry, a cookie's, a person's record and a
// personal token's, so the next cookie reads the generation again and resolves; a read that began
// before the drop keeps nothing, since it may have read the database from before the reset.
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

// heldSessionStore is testSessionStore with each read of a generation held in the store until the
// test lets it go: a read signals entered as it comes, and answers once release is closed, or with
// its context's error once that context ends first. ended is the error each read's context held as
// the read returned.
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

// readsEnded is the error each read's context held as the read returned, in the order they
// returned.
func (s *heldSessionStore) readsEnded() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ended)
}

// loginAnswer is what one Login answered.
type loginAnswer struct {
	login string
	err   error
}

// loginOn starts person's Login of request on a goroutine of its own, and answers the channel its
// answer comes on.
func loginOn(person Identity, request *http.Request) <-chan loginAnswer {
	answer := make(chan loginAnswer, 1)
	go func() {
		login, err := person.Login(request)
		answer <- loginAnswer{login, err}
	}()
	return answer
}

// heldCookies is a cookie identity over sessions, with a cache of its own on a clock that stands.
func heldCookies(sessions *heldSessionStore) CookieIdentity {
	return CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: NewCache(clocktest.New(cacheStart))}
}

// A joined read belongs to the credential, not to the request that started it: the first request
// on a cookie reads its generation, which the store holds, and then ends. It is answered its
// context's error at once, and the read runs on, on a context that end did not reach. A second
// request on the cookie, which comes while the read is held (synctest.Wait), takes that read's
// answer once the store lets it go, and the generation is read once for the two.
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

// A refusal is kept for no request after the read that answered it: two requests on a cookie whose
// session the database does not hold, the second coming while the first one's read is held, share
// that read and its ErrNoIdentity. Once the database holds the session, the next request on the
// cookie reads it again and resolves.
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

// A drop during a joined read keeps nothing of it: a cookie's read is held with a second request
// joined to it, and the login's entries are dropped (ForgetLogin). Once the store lets the read
// go, both requests resolve from it, and the next request reads the generation again.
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

// A request that comes after a drop joins no read that began before it: a cookie's read is held,
// and the login's entries are dropped (ForgetLogin). The next request on the cookie reads the
// generation itself rather than take the held read's answer, from before a revocation the drop
// may follow. Once the store lets both reads go, both requests resolve, and the read begun after
// the drop is kept: the request after them reads nothing.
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

// snapshotSessionStore is testSessionStore whose first len(releases) reads of a generation each
// take it as they come, as a statement reads its snapshot, signal entered and answer it once their
// release is closed, or their context's error once that context ends first; every later read
// answers at once.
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

// A joined answer stands no longer than a kept one: a cookie's read takes its generation and is
// held, and the sign-in then ends on another process (the generation moves on, and no drop reaches
// this cache). With the cache's clock IdentityCacheTTL past the read's start, a second request on
// the cookie joins the held read. Once the read answers, its generation from before the sign-out
// is no caller's: both requests read the generation again and are refused, as an entry of that
// read would have run out by then.
//
// Control: join handing each caller the flight's answer whatever its read's age answers both
// requests the person, and the row fails.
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

// The read again obeys the same stand time, and a caller whose two reads in a row both outlive it
// is refused with no third read: a cookie's read is held, a second request joins it once the
// cache's clock is IdentityCacheTTL past its start, and once it answers both requests read again.
// That read takes the generation while the sign-in still stands and is held too; the sign-in then
// ends on another process, and the clock moves IdentityCacheTTL past the second read's start
// before it answers. Both requests are answered ErrStaleAnswer, not the person, and the generation
// was read twice.
//
// Controls: join handing the second read's answer on whatever its age, or handing on the first
// read's, answers both requests the person, and the row fails.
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

// tokenAnswer is what one JoinToken call answers.
type tokenAnswer struct {
	token KeptToken
	found bool
	err   error
}

// joinToken calls cache.JoinToken for hash with lookUp on a goroutine of its own, and answers on
// the channel it returns.
func joinToken(cache *Cache, hash [sha256.Size]byte, lookUp func(context.Context, [sha256.Size]byte, Read) (KeptToken, bool, error)) <-chan tokenAnswer {
	answer := make(chan tokenAnswer, 1)
	go func() {
		token, found, err := cache.JoinToken(context.Background(), hash, lookUp)
		answer <- tokenAnswer{token: token, found: found, err: err}
	}()
	return answer
}

// A joined lookup that answers a refusal hands it on whatever its age: a personal token's lookup
// is held, the cache's clock moves IdentityCacheTTL past its start, and the lookup then answers
// the token revoked. The caller gets the revoked token, from that one lookup, not ErrStaleAnswer
// and not a lookup again: a refusal admits nobody, so its age keeps no one out.
//
// Control: JoinToken counting every answer as admitting (a nil admits) looks the token up again,
// and the row fails at its count of lookups.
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

// readPanicLogged is the message of the record join writes when it recovers a panic in a read,
// and readPastBoundLogged the one it writes for a read past identityReadTimeout.
const (
	readPanicLogged     = "identity: a joined identity read panicked"
	readPastBoundLogged = "identity: a joined identity read ran past its bound"
)

// sessionPanic is what panickingSessionStore panics with.
const sessionPanic = "the session store stand-in panicked"

// panickingSessionStore is heldSessionStore with each read of a generation panicking with
// sessionPanic once the test lets it go.
type panickingSessionStore struct {
	*heldSessionStore
}

func (s panickingSessionStore) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	_, _, _ = s.heldSessionStore.CurrentSessionGeneration(ctx, login)
	panic(sessionPanic)
}

// loggedCookies is a cookie identity over sessions, with a cache of its own on a clock that stands,
// which writes its log to logs as JSON lines.
func loggedCookies(sessions auth.SessionStore, logs *logtest.Buffer) CookieIdentity {
	cache := NewCache(clocktest.New(cacheStart))
	cache.log = slog.New(slog.NewJSONHandler(logs, nil))
	return CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache}
}

// joinRecord is the one record logs holds, which must be an ERROR record whose message is event
// and which does not name login; anything else fails t. A joined read writes its record before it
// answers, so a caller reads it once every request sharing the read has been answered.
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

// A panic in a joined read is logged once, where join makes it the read's error: a cookie's read,
// which the store holds, is shared by a second request that comes while it is held
// (synctest.Wait), and then panics. Both requests are answered the panic's error, and the cache's
// log holds one ERROR record of it, carrying the panic's value and its stack.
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

// A joined read past identityReadTimeout is logged once, where join makes its error: a cookie's
// read, which the store holds until its context ends, is shared by a second request that comes
// while it is held (synctest.Wait). The bound passes on the bubble's clock once every goroutine
// blocks, so both requests are answered the error of a read past its bound, and the cache's log
// holds one ERROR record of it, carrying the bound and the read's own error.
func TestAJoinedReadPastItsBoundIsLoggedOnce(t *testing.T) {
	const email = "a.b+c@d.example"
	requests := []*http.Request{cookieRequest(t, email, 1), cookieRequest(t, email, 1)}
	testwait.Bubble(t, func(t testing.TB) {
		sessions := newHeldSessionStore(map[string]int64{email: 1})
		logs := &logtest.Buffer{}
		cookies := loggedCookies(sessions, logs)
		answers := []<-chan loginAnswer{loginOn(cookies, requests[0])}
		testwait.Receive(t, "the first request's read of the generation", sessions.entered)
		answers = append(answers, loginOn(cookies, requests[1]))
		synctest.Wait()
		pastBound := fmt.Sprintf("identity read past its %s bound", identityReadTimeout)
		for n, answer := range answers {
			got := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer)
			if !errors.Is(got.err, context.DeadlineExceeded) || !strings.Contains(got.err.Error(), pastBound) {
				t.Fatalf("request %d, whose read the store held past its bound, answered %q, %v, want %q", n+1, got.login, got.err, pastBound)
			}
		}
		if ended := sessions.readsEnded(); len(ended) != 1 || !errors.Is(ended[0], context.DeadlineExceeded) {
			t.Fatalf("the generation's reads returned with their contexts ended at %v, want one read, past its deadline", ended)
		}
		record := joinRecord(t, logs, readPastBoundLogged, email)
		if record["bound"] != float64(identityReadTimeout) || record["error"] != context.DeadlineExceeded.Error() {
			t.Fatalf("the bound's record carries the bound %v and the error %v, want %d and %q",
				record["bound"], record["error"], identityReadTimeout, context.DeadlineExceeded.Error())
		}
	})
}
