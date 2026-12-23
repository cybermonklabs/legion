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
	IdentityCacheTTL     = 5 * time.Second
	identityCacheEntries = 65536
	identityReadTimeout  = 10 * time.Second
)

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

type Cache struct {
	clock clock.Clock
	log   *slog.Logger

	mu          sync.Mutex
	order       list.List
	entries     map[cacheKey]*list.Element
	tokenHashes map[string][sha256.Size]byte
	drops       uint64
	flights     singleflight.Group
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

type Read struct {
	at    time.Time
	drops uint64
}

func (r Read) After(d time.Duration) time.Time {
	if r.at.IsZero() {
		return time.Time{}
	}
	return r.at.Add(d)
}

func (c *Cache) Reached(at time.Time) bool {
	if c == nil || at.IsZero() {
		return false
	}
	return !c.clock.Now().Before(at)
}

func NewCache(c clock.Clock) *Cache {
	if c == nil {
		c = clock.Real()
	}
	return &Cache{
		clock:       c,
		entries:     make(map[cacheKey]*list.Element),
		tokenHashes: make(map[string][sha256.Size]byte),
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

func (c *Cache) KeepSession(login string, generation int64, read Read, stands time.Duration) {
	c.keep(cacheEntry{key: cacheKey{kind: sessionEntry, login: login}, generation: generation}, read, stands)
}

func (c *Cache) Recorded(login string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.standing(c.entries[cacheKey{kind: personEntry, login: login}]) != nil
}

func (c *Cache) KeepRecorded(login string, read Read) {
	c.keep(cacheEntry{key: cacheKey{kind: personEntry, login: login}}, read, IdentityCacheTTL)
}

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

func (c *Cache) KeepToken(hash [sha256.Size]byte, token KeptToken, read Read, stands time.Duration) {
	c.keep(cacheEntry{key: cacheKey{kind: tokenEntry, hash: hash}, token: token}, read, stands)
}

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
	}, tokenAdmits)
	token, found := answer.(KeptToken)
	return token, found, err
}

func tokenAdmits(answer any) bool {
	token, found := answer.(KeptToken)
	return found && !token.Revoked && !token.Expired
}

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

var ErrStaleAnswer = fmt.Errorf("identity: two reads in a row answered %s or more after they began", IdentityCacheTTL)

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

type flight struct {
	answer any
	read   Read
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
