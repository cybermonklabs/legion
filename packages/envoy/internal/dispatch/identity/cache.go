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

	"github.com/sjawhar/envoy/internal/clock"
)

const (
	// IdentityCacheTTL is the longest a Cache entry stands from its read: within it, repeated
	// requests on one credential run no identity statement, and a revocation another process
	// writes reaches this one when the entry ends.
	IdentityCacheTTL = 5 * time.Second
	// TokenUseInterval is the least time, on the cache's clock, between two takes of one personal
	// token's use (Cache.TakeTokenUse), so a process sends a token's use at most once in it. It is
	// the minute api's agentTokenUse and the lookup that says a use is due hold in their SQL.
	TokenUseInterval = time.Minute
	// identityCacheEntries bounds a Cache: one entry for each login's cookie, each login's record
	// and each personal token, the least recently used dropped first. A dropped entry costs its
	// credential one read again and refuses nothing. The entry struct is about 200 bytes, and an
	// entry with its list element, map slots and strings is about half a kilobyte, so a full cache
	// holds a few tens of MB.
	identityCacheEntries = 65536
	// identityReadTimeout bounds the statements of a joined read (Cache.join), which no request's
	// end cancels: each reads or writes one row by its key, so the bound is reached only where the
	// pool or a row lock holds a statement back. It runs on the real clock, not the cache's, which
	// a test moves to end entries. A lapsed confirmation's refresh runs on under a bound of its own
	// (refreshTimeout).
	identityReadTimeout = 10 * time.Second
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
	// log is where join writes a panic it recovers in a read and a read past its bound (logger);
	// nil is the default logger at the moment of the record, which Dispatch sets to its own.
	log *slog.Logger

	mu sync.Mutex
	// order holds every entry (*cacheEntry), the most recently used at the front.
	order   list.List
	entries map[cacheKey]*list.Element
	// tokenHashes is each kept token's hash by its id.
	tokenHashes map[string][sha256.Size]byte
	// drops counts every drop the cache has made (ForgetLogin, ForgetToken), so a keep knows
	// whether one came after the read it keeps (Read).
	drops uint64
	// flights joins the concurrent misses on one credential into one read (join).
	flights singleflight.Group
	// uses holds each take of a token's use (tokenUse), the oldest at the front, and usedAt each
	// take's element by the token's hash (TakeTokenUse).
	uses   list.List
	usedAt map[[sha256.Size]byte]*list.Element
}

// cacheKind is which kind of credential a cacheEntry answers for.
type cacheKind uint8

const (
	sessionEntry cacheKind = iota + 1
	personEntry
	tokenEntry
)

// cacheKey keys one entry in Cache.entries: a login for sessionEntry and personEntry, and a
// token's SHA-256 for tokenEntry.
type cacheKey struct {
	kind  cacheKind
	login string
	hash  [sha256.Size]byte
}

// cacheEntry is one kept answer: its key, so a drop from the list can drop it from entries, the
// moment on the cache's clock from which it no longer stands, and what it answers.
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

// startRead is the start of a read whose answer the caller may keep: join takes it before the
// read's first statement and hands it to the read, which passes it to the keep.
func (c *Cache) startRead() Read {
	if c == nil {
		return Read{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return Read{at: c.clock.Now(), drops: c.drops}
}

// logger is the logger join writes its records to: c.log, or the default logger as it is now
// when c.log is nil, so a cache built before the default was set writes where slog.Error would.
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

// tokenAdmits is JoinToken's admits: a token the lookup found, neither revoked nor expired, whose
// ExpiresBy the cache's clock has not reached. A token whose expiry came while its lookups ran is
// so handed on, and its caller refuses it as expired rather than read it once more.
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
	for c.uses.Len() > identityCacheEntries {
		delete(c.usedAt, c.uses.Remove(c.uses.Front()).(tokenUse).hash)
	}
	return true
}

// tokenUse is one take of a personal token's use: the token's SHA-256 and when it was taken, on
// the cache's clock.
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

// join answers a miss on the credential key and generation name (generation is the cookie's for
// a sessionEntry, and 0 for the other kinds) with what read answers, run once for every caller
// that misses on them while it runs; nothing is kept of the answer but what read keeps itself.
//
// read runs on a context of its own: the first caller's values, without its cancellation, bounded
// by identityReadTimeout. A caller whose request ends leaves at once with its context's error,
// and the read runs on for the callers still waiting, so none is refused for another request's
// end; pgx would also close the connection of a statement whose context ended. read is handed the
// Read the first caller took, to keep its answer from, and looks at the cache before its first
// statement: a caller that missed just as the read before it kept its answer starts a read of its
// own once that one has ended. The key holds the drops the cache had made when the caller came,
// so a caller that comes after a drop joins no read that began before it.
//
// An answer that admits its caller is no caller's once it is as old as an entry may stand: where
// read answers IdentityCacheTTL or more after its Read, on the cache's clock, each caller that
// waited on it reads once more, joining a read another such caller already runs, so a read that
// stalled across a revocation another process wrote passes its answer from before it to no caller
// past the time an entry of it would have stood (keep refuses that entry for the same reason).
// Where the read again answers as late too, the caller gets that answer's ErrStaleAnswer and no
// third read: a database slow enough to make two reads in a row outlive an entry admits nobody
// rather than an answer that may predate a revocation. An answer that admits nobody is the
// caller's whatever its age: an error, and an answer for which admits is false, such as a personal
// token the lookup found revoked, expired or not at all, or whose ExpiresBy the cache's clock has
// reached (JoinToken). A nil admits counts every answer without an error as admitting. The
// caller's own context bounds how long it waits for either read.
//
// A panic in read is its error: singleflight panics again a panic of a call that has waiters on a
// goroutine of its own, which no request's recovery reaches. Each error a read makes that way,
// the panic and a read past identityReadTimeout, is logged once there, at error through the
// cache's logger: the panic with its value and its stack, the bound with the read's own error.
// The read runs once however many callers share it, and a caller may answer the error with no
// record of its own, as a socket that closes on it does. Neither record names the credential.
// The cache logs no ErrStaleAnswer, which is each caller's own: a request's 500 on it is logged
// where the API logs a handler error, and a socket's check closes for a reopen on it with no line
// of its own. On a nil cache read runs on the caller's context, joined with nothing.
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

// joinOnce runs read for the caller, or joins the read of it another caller runs, as join says,
// and answers its answer and error, or ErrStaleAnswer for an answer that admits the caller and
// came IdentityCacheTTL or more, on the cache's clock, after its read began.
func (c *Cache) joinOnce(ctx context.Context, key cacheKey, generation int64, read func(context.Context, Read) (any, error), admits func(any) bool) (any, error) {
	start := c.startRead()
	answers := c.flights.DoChan(flightKey(key, generation, start.drops), func() (joined any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				stack := debug.Stack()
				c.logger().Error("identity: a joined identity read panicked",
					"panic", fmt.Sprint(recovered), "stack", string(stack))
				err = fmt.Errorf("identity read panicked: %v\n%s", recovered, stack)
			}
		}()
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), identityReadTimeout)
		defer cancel()
		answer, err := read(readCtx, start)
		if err != nil && errors.Is(readCtx.Err(), context.DeadlineExceeded) {
			c.logger().Error("identity: a joined identity read ran past its bound",
				"bound", identityReadTimeout, "error", err)
			err = fmt.Errorf("identity read past its %s bound: %w", identityReadTimeout, err)
		}
		return flight{answer: answer, read: start}, err
	})
	select {
	case joined := <-answers:
		answered, _ := joined.Val.(flight)
		if joined.Err == nil && (admits == nil || admits(answered.answer)) && c.Reached(answered.read.After(IdentityCacheTTL)) {
			return nil, ErrStaleAnswer
		}
		return answered.answer, joined.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// flight is what one joined read answers: read's answer and the Read it ran from.
type flight struct {
	answer any
	read   Read
}

// flightKey is the key of a read in Cache.flights: key's kind, generation, drops and key's hash at
// fixed widths, then key's login, so no two of them share one.
func flightKey(key cacheKey, generation int64, drops uint64) string {
	var fixed [1 + 8 + 8 + sha256.Size]byte
	fixed[0] = byte(key.kind)
	binary.BigEndian.PutUint64(fixed[1:], uint64(generation))
	binary.BigEndian.PutUint64(fixed[9:], drops)
	copy(fixed[17:], key.hash[:])
	return string(fixed[:]) + key.login
}

// standing is the entry at element, marked the most recently used, or nil when there is none or it
// no longer stands, which drops it. The caller holds the lock.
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

// keep holds kept, which says its kind, key and answer, until stands past read, cut to
// IdentityCacheTTL. It keeps nothing when a drop came after read, or when that time has passed
// already. It replaces the entry of the same key, and drops the least recently used entry past
// the bound.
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
		// The same key is the same credential, so a token's id is the one its index holds.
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

// remove drops the entry at element from the list and from entries. The caller holds the lock.
func (c *Cache) remove(element *list.Element) {
	kept := c.order.Remove(element).(*cacheEntry)
	delete(c.entries, kept.key)
	if kept.key.kind == tokenEntry && c.tokenHashes[kept.token.ID] == kept.key.hash {
		delete(c.tokenHashes, kept.token.ID)
	}
}
