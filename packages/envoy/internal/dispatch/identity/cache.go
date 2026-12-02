package identity

import (
	"container/list"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

const (
	// IdentityCacheTTL is the longest a Cache entry stands from its read: within it, repeated
	// requests on one credential run no identity statement, and a revocation another process
	// writes reaches this one when the entry ends.
	IdentityCacheTTL = 5 * time.Second
	// identityCacheEntries bounds a Cache: one entry for each login's cookie, each login's record
	// and each personal token, the least recently used dropped first. A dropped entry costs its
	// credential one read again and refuses nothing. The entry struct is about 200 bytes, and an
	// entry with its list element, map slots and strings is about half a kilobyte, so a full cache
	// holds a few tens of MB.
	identityCacheEntries = 65536
)

// KeptToken is what a personal token's lookup answered (api's personalTokenActor), as a Cache
// keeps it: the token's row, with Scopes already the ones its credential acts under (a read-only
// token's without read), and whether the row was revoked or past its expires_at when the
// database read it. A revoked or expired answer is kept too, since neither changes back.
type KeptToken struct {
	ID, Name, Owner string
	Scopes          []string
	ReadOnly        bool
	ExpiresAt       time.Time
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
// At most identityCacheEntries entries are held, the least recently used dropped first. Every
// method takes the cache's lock, so one cache serves every goroutine of a process. A nil *Cache
// keeps nothing: every lookup misses and every keep and drop does nothing, which is a server built
// with api.DepsInput.IdentityCacheOff, and an identity built with no Cache.
type Cache struct {
	clock clock.Clock

	mu sync.Mutex
	// order holds every entry (*cacheEntry), the most recently used at the front.
	order    list.List
	sessions map[string]*list.Element
	people   map[string]*list.Element
	tokens   map[[sha256.Size]byte]*list.Element
	// tokenHashes is each kept token's hash by its id.
	tokenHashes map[string][sha256.Size]byte
	// drops counts every drop the cache has made (ForgetLogin, ForgetToken), so a keep knows
	// whether one came after the read it keeps (Read).
	drops uint64
}

// cacheKind is which of a Cache's maps an entry is in.
type cacheKind uint8

const (
	sessionEntry cacheKind = iota + 1
	personEntry
	tokenEntry
)

// cacheEntry is one kept answer: its kind and key, so a drop from the list can drop it from its
// map, the moment on the cache's clock from which it no longer stands, and what it answers.
type cacheEntry struct {
	kind       cacheKind
	login      string
	hash       [sha256.Size]byte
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

// NewCache is an empty cache on c, clock.Real() when c is nil.
func NewCache(c clock.Clock) *Cache {
	if c == nil {
		c = clock.Real()
	}
	return &Cache{
		clock:       c,
		sessions:    make(map[string]*list.Element),
		people:      make(map[string]*list.Element),
		tokens:      make(map[[sha256.Size]byte]*list.Element),
		tokenHashes: make(map[string][sha256.Size]byte),
	}
}

// Read is the start of a read whose answer the caller may keep: take it before the read's first
// statement, and pass it to the keep.
func (c *Cache) Read() Read {
	if c == nil {
		return Read{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return Read{at: c.clock.Now(), drops: c.drops}
}

// Session is the session generation the entry of login's cookie holds, and false when no entry
// stands.
func (c *Cache) Session(login string) (int64, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.standing(c.sessions[login])
	if kept == nil {
		return 0, false
	}
	return kept.generation, true
}

// KeepSession keeps that login's cookies of generation resolve, for stands from read: the time the
// membership confirmation has left, or IdentityCacheTTL on a server that confirms none. It
// replaces the entry login's cookie held.
func (c *Cache) KeepSession(login string, generation int64, read Read, stands time.Duration) {
	c.keep(cacheEntry{kind: sessionEntry, login: login, generation: generation}, read, stands)
}

// Recorded reports whether an entry stands that says login is recorded (auth.PeopleStore.Record).
func (c *Cache) Recorded(login string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.standing(c.people[login]) != nil
}

// KeepRecorded keeps that login is recorded, for IdentityCacheTTL from read.
func (c *Cache) KeepRecorded(login string, read Read) {
	c.keep(cacheEntry{kind: personEntry, login: login}, read, IdentityCacheTTL)
}

// Token is the answer kept for the personal token whose SHA-256 is hash, and false when no entry
// stands. The answer's Scopes are shared with the entry: a caller must not write to them.
func (c *Cache) Token(hash [sha256.Size]byte) (KeptToken, bool) {
	if c == nil {
		return KeptToken{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.standing(c.tokens[hash])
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
	c.keep(cacheEntry{kind: tokenEntry, hash: hash, token: token}, read, stands)
}

// ForgetLogin drops login's entries, its cookie's and its record's, once a write that ends its
// sign-in has committed: a sign-out, a sign-in Membership ends, a sign-in under another account.
func (c *Cache) ForgetLogin(login string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drops++
	if element, held := c.sessions[login]; held {
		c.remove(element)
	}
	if element, held := c.people[login]; held {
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
		c.remove(c.tokens[hash])
	}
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
	if element := c.element(kept); element != nil {
		// The same key is the same credential, so a token's id is the one its index holds.
		*element.Value.(*cacheEntry) = kept
		c.order.MoveToFront(element)
	} else {
		element = c.order.PushFront(&kept)
		switch kept.kind {
		case sessionEntry:
			c.sessions[kept.login] = element
		case personEntry:
			c.people[kept.login] = element
		case tokenEntry:
			c.tokens[kept.hash] = element
			c.tokenHashes[kept.token.ID] = kept.hash
		}
	}
	for c.order.Len() > identityCacheEntries {
		c.remove(c.order.Back())
	}
}

// element is the element holding the entry of kept's key, nil when none does. The caller holds the
// lock.
func (c *Cache) element(kept cacheEntry) *list.Element {
	switch kept.kind {
	case sessionEntry:
		return c.sessions[kept.login]
	case personEntry:
		return c.people[kept.login]
	default:
		return c.tokens[kept.hash]
	}
}

// remove drops the entry at element from the list and from its map. The caller holds the lock.
func (c *Cache) remove(element *list.Element) {
	kept := c.order.Remove(element).(*cacheEntry)
	switch kept.kind {
	case sessionEntry:
		delete(c.sessions, kept.login)
	case personEntry:
		delete(c.people, kept.login)
	case tokenEntry:
		delete(c.tokens, kept.hash)
		if c.tokenHashes[kept.token.ID] == kept.hash {
			delete(c.tokenHashes, kept.token.ID)
		}
	}
}
