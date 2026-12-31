package identity

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	// IdentityCacheTTL is the longest a Cache entry stands from its read: within it, repeated
	// requests on one credential run no identity statement, and a revocation another process
	// writes reaches this one when the entry ends.
	IdentityCacheTTL = 5 * time.Second
	// TokenUseInterval is the least time, on the cache's clock, between two takes of one personal
	// token's use (Cache.TakeTokenUse), so a process sends a token's use at most once in it. It is
	// the minute api's agentTokenUse and the lookup that says a use is due hold in their SQL.
	TokenUseInterval     = time.Minute
	identityCacheEntries = 65536
	identityReadTimeout  = 10 * time.Second
)

// KeptToken is what a personal token's lookup answered (api's personalTokenActor), as a Cache
// keeps it: the token's row, with Scopes already the ones its credential acts under (a read-only
// token's without read), Projects the projects it lists (none for a read-only token), and whether
// the row was revoked or past its expires_at when the database read it. A revoked or expired
// answer is kept too, since neither changes back.
//
// ExpiresBy is the moment, on the cache's clock, when the time the database said was left to
// ExpiresAt runs out, counted from when the lookup sent the statement that measured it, on a
// connection it already held (Cache.Now): the database measures that time from its statement's
// start, so a wait for a connection before it does not bring the expiry forward. An answer that
// reaches a caller after it, a joined one that waited on its lookup's last statement included, is
// expired whatever Expired says (Cache.Reached), and JoinToken hands it on as the refusal it is,
// however late it came. It is the zero time from a nil cache, whose every request reads the
// database's own judgement.
type KeptToken struct {
	ID, Name, Owner string
	Scopes          []string
	Projects        []string
	ReadOnly        bool
	ExpiresAt       time.Time
	ExpiresBy       time.Time
	Revoked         bool
	Expired         bool
}

// Cache is a server process's identity cache: the answer each credential resolved to, kept for at
// most IdentityCacheTTL from the read that produced it, so repeated requests and socket checks on
// one credential run no identity statement while it stands. It holds three kinds of entry:
//
//   - a sign-in cookie's, by login: the session generation the database holds and, for a server
//     that confirms membership, a confirmation that stands at least as long as the entry;
//   - a person's record, by login: that Identity-Aware Proxy or header identity recorded them
//     (auth.PeopleStore.Record), so Record runs once for each entry;
//   - a personal token's, by the SHA-256 of the token (KeptToken), with an index from the token's
//     id to that hash, so a writer that knows only the id drops it (ForgetToken).
//
// An entry never outlives what the database said of its time: a caller keeps one for the time its
// read says is left (the membership confirmation's remaining age, the time to a token's
// expires_at), cut to IdentityCacheTTL. That time is measured by the database and runs on the
// cache's clock from the moment the read began (Read), so a skew between the two clocks moves no
// expiry, and the read's own latency only shortens the entry.
//
// The process that ends a credential drops its own entry once the write commits (ForgetLogin,
// ForgetToken); another process finds the end when its entry runs out. A read that began before
// a drop is not kept, since the writer may have committed while it ran (Read).
//
// Concurrent misses on one credential share one read (join, JoinToken): the first runs it, and
// every caller that misses on the same credential while it runs takes its answer, so a burst of
// first requests runs each identity statement once. Only the callers that joined a read share its
// answer: a refusal, which no entry keeps, reaches no request that comes after the read, and a
// caller that comes after a drop joins no read that began before it. A joined answer stands no
// longer than a kept one: a read that ends IdentityCacheTTL or more after it began hands its
// answer to no caller, who reads once more (join).
//
// Beside its entries, the cache holds when the process last took each personal token's use
// (TakeTokenUse), which no drop clears, so the process sends a token's use at most once in
// TokenUseInterval: lookups of one token that a drop keeps from joining one read, each of which
// may read the use as due, send it once between them. A take stands for the whole interval
// however many tokens take one, since a take dropped sooner would let its token's use be sent
// again within it; api's lookup takes only the use of a token it found live, so the takes held
// are those of the live tokens that acted within the interval.
//
// At most identityCacheEntries entries are held, the least recently used dropped first. Every
// method takes the cache's lock, so one cache serves every goroutine of a process. A nil *Cache
// keeps nothing: every lookup misses, every keep and drop does nothing, every take of a token's
// use is true and every read runs on its own, which is a server built with
// api.DepsInput.IdentityCacheOff, and an identity built with no Cache.
type Cache struct {
	clock clock.Clock
	log   *slog.Logger

	mu          sync.Mutex
	order       list.List
	entries     map[cacheKey]*list.Element
	tokenHashes map[string][sha256.Size]byte
	drops       uint64
	flights     singleflight.Group
	waits       sync.Map
	uses        list.List
	usedAt      map[[sha256.Size]byte]*list.Element
}

type cacheKind uint8

const (
	sessionEntry cacheKind = iota + 1
	personEntry
	tokenEntry
)

type cacheKey struct {
	kind  cacheKind
	login string
	hash  [sha256.Size]byte
}

type cacheEntry struct {
	key        cacheKey
	until      time.Time
	generation int64
	token      KeptToken
}

// Read is the moment a read whose answer a caller may keep began, on the cache's clock, and how
// many drops the cache had made by then. A keep counts the entry's time from that moment, and
// keeps nothing when a drop came after it: a revocation that committed while the read ran would
// otherwise be outlived by the answer from before it.
type Read struct {
	at    time.Time
	drops uint64
}

// After is the moment d after the read began, on the cache's clock, and the zero time for a read
// of a nil cache, which no clock started.
func (r Read) After(d time.Duration) time.Time {
	if r.at.IsZero() {
		return time.Time{}
	}
	return r.at.Add(d)
}

// Reached reports whether the cache's clock has reached at: never for the zero time, nor on a nil
// cache.
func (c *Cache) Reached(at time.Time) bool {
	if c == nil || at.IsZero() {
		return false
	}
	return !c.clock.Now().Before(at)
}

// Now is the time on the cache's clock, and the zero time on a nil cache, which runs no clock.
func (c *Cache) Now() time.Time {
	if c == nil {
		return time.Time{}
	}
	return c.clock.Now()
}

// NewCache is an empty cache on c, clock.Real() when c is nil.
func NewCache(c clock.Clock) *Cache {
	if c == nil {
		c = clock.Real()
	}
	return &Cache{
		clock:       c,
		entries:     make(map[cacheKey]*list.Element),
		tokenHashes: make(map[string][sha256.Size]byte),
		usedAt:      make(map[[sha256.Size]byte]*list.Element),
	}
}

func (c *Cache) startRead() Read {
	if c == nil {
		return Read{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return Read{at: c.clock.Now(), drops: c.drops}
}

func (c *Cache) logger() *slog.Logger {
	if c.log == nil {
		return slog.Default()
	}
	return c.log
}

// Session is the session generation the entry of login's cookie holds, and false when no entry
// stands.
func (c *Cache) Session(login string) (int64, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.standing(c.entries[cacheKey{kind: sessionEntry, login: login}])
	if kept == nil {
		return 0, false
	}
	return kept.generation, true
}

// KeepSession keeps that login's cookies of generation resolve, for stands from read: the time the
// membership confirmation has left, or IdentityCacheTTL on a server that confirms none. It
// replaces the entry login's cookie held.
func (c *Cache) KeepSession(login string, generation int64, read Read, stands time.Duration) {
	c.keep(cacheEntry{key: cacheKey{kind: sessionEntry, login: login}, generation: generation}, read, stands)
}

// Recorded reports whether an entry stands that says login is recorded (auth.PeopleStore.Record).
func (c *Cache) Recorded(login string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.standing(c.entries[cacheKey{kind: personEntry, login: login}]) != nil
}

// KeepRecorded keeps that login is recorded, for IdentityCacheTTL from read.
func (c *Cache) KeepRecorded(login string, read Read) {
	c.keep(cacheEntry{key: cacheKey{kind: personEntry, login: login}}, read, IdentityCacheTTL)
}

// Token is the answer kept for the personal token whose SHA-256 is hash, and false when no entry
// stands. The answer's Scopes and Projects are shared with the entry: a caller must not write to
// them.
func (c *Cache) Token(hash [sha256.Size]byte) (KeptToken, bool) {
	if c == nil {
		return KeptToken{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.standing(c.entries[cacheKey{kind: tokenEntry, hash: hash}])
	if kept == nil {
		return KeptToken{}, false
	}
	return kept.token, true
}

// KeepToken keeps token as the answer for the personal token whose SHA-256 is hash, for stands from
// read: the time to its expires_at for a live token, and IdentityCacheTTL for a revoked or expired
// one. A caller keeps only a token a table holds, so tokens that resolve to nothing cannot fill the
// cache.
func (c *Cache) KeepToken(hash [sha256.Size]byte, token KeptToken, read Read, stands time.Duration) {
	c.keep(cacheEntry{key: cacheKey{kind: tokenEntry, hash: hash}, token: token}, read, stands)
}

// JoinToken answers a miss on the personal token whose SHA-256 is hash: what lookUp answers, run
// once for every caller that misses on the token while it runs (join), or the entry a read that
// ended just before it kept. lookUp keeps its own answer from the Read it is handed (KeepToken);
// its found is false for a token no table holds, of which it keeps nothing. The answer is every
// joined caller's, and its Scopes and Projects are the entry's: a caller must not write to them.
// An answer that refuses the token - not found, revoked, or past its expiry by the database's
// judgement or by its ExpiresBy on the cache's clock (tokenAdmits) - is handed on whatever its age.
func (c *Cache) JoinToken(ctx context.Context, hash [sha256.Size]byte,
	lookUp func(context.Context, [sha256.Size]byte, Read) (KeptToken, bool, error),
) (KeptToken, bool, error) {
	key := cacheKey{kind: tokenEntry, hash: hash}
	answer, err := c.join(ctx, key, 0, func(ctx context.Context, read Read) (any, error) {
		if kept, held := c.Token(hash); held {
			return kept, nil
		}
		token, found, err := lookUp(ctx, hash, read)
		if err != nil || !found {
			return nil, err
		}
		return token, nil
	}, c.tokenAdmits)
	token, found := answer.(KeptToken)
	return token, found, err
}

func (c *Cache) tokenAdmits(answer any) bool {
	token, found := answer.(KeptToken)
	return found && !token.Revoked && !token.Expired && !c.Reached(token.ExpiresBy)
}

// TakeTokenUse reports whether the process is to send the use of the personal token whose SHA-256
// is hash, and records the take where it is: true where the process has taken none of the token's
// use within TokenUseInterval on the cache's clock, and false otherwise. No drop (ForgetToken,
// ForgetAll) clears a take, so lookups of one token that a drop keeps apart take its use once
// between them. A nil cache answers true, and leaves the minute to the database.
func (c *Cache) TakeTokenUse(hash [sha256.Size]byte) bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	lapsed := now.Add(-TokenUseInterval)
	for oldest := c.uses.Front(); oldest != nil && !oldest.Value.(tokenUse).at.After(lapsed); oldest = c.uses.Front() {
		delete(c.usedAt, c.uses.Remove(oldest).(tokenUse).hash)
	}
	if _, taken := c.usedAt[hash]; taken {
		return false
	}
	c.usedAt[hash] = c.uses.PushBack(tokenUse{hash: hash, at: now})
	return true
}

type tokenUse struct {
	hash [sha256.Size]byte
	at   time.Time
}

// ForgetLogin drops login's entries, its cookie's and its record's, once a write that ends its
// sign-in has committed: a sign-out, a sign-in Membership ends, a sign-in under another account, a
// retirement of a refresh token stored in plain text.
func (c *Cache) ForgetLogin(login string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drops++
	if element, held := c.entries[cacheKey{kind: sessionEntry, login: login}]; held {
		c.remove(element)
	}
	if element, held := c.entries[cacheKey{kind: personEntry, login: login}]; held {
		c.remove(element)
	}
}

// ForgetToken drops the entry of the personal token id names, once a write that revokes it or
// changes its scopes has committed.
func (c *Cache) ForgetToken(id string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drops++
	if hash, held := c.tokenHashes[id]; held {
		c.remove(c.entries[cacheKey{kind: tokenEntry, hash: hash}])
	}
}

// ForgetAll drops every entry. A browser suite's reset calls it on every process once it has
// emptied the database (the document quiesce test hook): the reset deletes every person and session
// and puts a login's session generation back to 0, which nothing outside a test does, so an entry
// from before it would refuse each cookie the next row signs in with as older than its own
// generation, and name people the reset removed. A read that began before the drop keeps nothing.
func (c *Cache) ForgetAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drops++
	c.order.Init()
	clear(c.entries)
	clear(c.tokenHashes)
}

func (c *Cache) join(ctx context.Context, key cacheKey, generation int64, read func(context.Context, Read) (any, error), admits func(any) bool) (any, error) {
	if c == nil {
		return read(ctx, Read{})
	}
	answer, err := c.joinOnce(ctx, key, generation, read, admits)
	if errors.Is(err, ErrStaleAnswer) {
		answer, err = c.joinOnce(ctx, key, generation, read, admits)
	}
	return answer, err
}

// ErrStaleAnswer is joinOnce's error for one answer that admits its caller and came
// IdentityCacheTTL or more, on the cache's clock, after its read began. join reads once more on
// it and hands the caller what the retry answers, this error where the retry's answer came as
// late too. A socket's check closes for a reopen on it.
var ErrStaleAnswer = fmt.Errorf("identity: an answer admitting the caller came %s or more after its read began", IdentityCacheTTL)

func (c *Cache) joinOnce(ctx context.Context, key cacheKey, generation int64, read func(context.Context, Read) (any, error), admits func(any) bool) (any, error) {
	start := c.startRead()
	began, shared := time.Now(), flightKey(key, generation, start.drops)
	answers := c.flights.DoChan(shared, func() (joined any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				stack := debug.Stack()
				c.logger().Error("identity: a joined identity read panicked",
					"panic", fmt.Sprint(recovered), "stack", string(stack))
				err = fmt.Errorf("identity read panicked: %v\n%s", recovered, stack)
			}
		}()
		waitCtx, wait := accesslog.ShareWait(context.WithoutCancel(ctx))
		c.waits.Store(shared, wait)
		defer c.waits.Delete(shared)
		readCtx, cancel := context.WithTimeout(waitCtx, identityReadTimeout)
		defer cancel()
		answer, err := read(readCtx, start)
		if err != nil && errors.Is(readCtx.Err(), context.DeadlineExceeded) {
			c.logger().Error("identity: a joined identity read ran past its bound",
				"bound", identityReadTimeout, "error", err)
			err = fmt.Errorf("identity read past its %s bound: %w", identityReadTimeout, err)
		}
		return flight{answer: answer, read: start, wait: wait}, err
	})
	select {
	case joined := <-answers:
		answered, _ := joined.Val.(flight)
		accesslog.JoinWait(ctx, began, time.Now(), answered.wait)
		if joined.Err == nil && (admits == nil || admits(answered.answer)) && c.Reached(answered.read.After(IdentityCacheTTL)) {
			return nil, ErrStaleAnswer
		}
		return answered.answer, joined.Err
	case <-ctx.Done():
		if wait, running := c.waits.Load(shared); running {
			accesslog.JoinWait(ctx, began, time.Now(), wait.(*accesslog.SharedWait))
		}
		return nil, ctx.Err()
	}
}

type flight struct {
	answer any
	read   Read
	wait   *accesslog.SharedWait
}

func flightKey(key cacheKey, generation int64, drops uint64) string {
	var fixed [1 + 8 + 8 + sha256.Size]byte
	fixed[0] = byte(key.kind)
	binary.BigEndian.PutUint64(fixed[1:], uint64(generation))
	binary.BigEndian.PutUint64(fixed[9:], drops)
	copy(fixed[17:], key.hash[:])
	return string(fixed[:]) + key.login
}

func (c *Cache) standing(element *list.Element) *cacheEntry {
	if element == nil {
		return nil
	}
	kept := element.Value.(*cacheEntry)
	if !c.clock.Now().Before(kept.until) {
		c.remove(element)
		return nil
	}
	c.order.MoveToFront(element)
	return kept
}

func (c *Cache) keep(kept cacheEntry, read Read, stands time.Duration) {
	if c == nil {
		return
	}
	kept.until = read.at.Add(min(stands, IdentityCacheTTL))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drops != read.drops || !c.clock.Now().Before(kept.until) {
		return
	}
	if element := c.entries[kept.key]; element != nil {
		*element.Value.(*cacheEntry) = kept
		c.order.MoveToFront(element)
	} else {
		element = c.order.PushFront(&kept)
		c.entries[kept.key] = element
		if kept.key.kind == tokenEntry {
			c.tokenHashes[kept.token.ID] = kept.key.hash
		}
	}
	for c.order.Len() > identityCacheEntries {
		c.remove(c.order.Back())
	}
}

func (c *Cache) remove(element *list.Element) {
	kept := c.order.Remove(element).(*cacheEntry)
	delete(c.entries, kept.key)
	if kept.key.kind == tokenEntry && c.tokenHashes[kept.token.ID] == kept.key.hash {
		delete(c.tokenHashes, kept.token.ID)
	}
}
