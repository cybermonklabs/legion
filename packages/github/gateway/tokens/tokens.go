// Package tokens holds the gateway's GitHub tokens: one installation token per installation,
// shared by every replica, and tokens narrowed to a caller's scope.
//
// A JSON validator answers 304 only to the Authorization text that received it, so every replica
// must send the same installation token. The token lives in gateway.installation_tokens, sealed so
// that a copy of the database alone holds none, and each rotation raises its generation, which
// keys the validators that token received.
package tokens

import (
	"cmp"
	"context"
	"crypto/cipher"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/legion/github/gateway/budget"
)

// ErrUnknownInstallation is the answer for an account the App's installations listing lacks.
var ErrUnknownInstallation = errors.New("tokens: the App has no installation on the account")

// Installation is one installation of the App: its id, its account's lowercase login and the
// permissions the account granted the App.
type Installation struct {
	ID          int64
	Account     string
	Permissions map[string]string
}

// Token is a GitHub token and its expiry. Generation is the installation token's rotation count,
// 0 for a scoped token, and negative for a token a replica minted for itself while it could not use
// the database: a validator keyed by it never mixes with the shared token's.
type Token struct {
	Value      string
	Generation int64
	Expires    time.Time
}

// Scope is what a scoped token may reach: repositories of Account as lowercase "owner/name" (nil
// for every repository) and the permissions asked for, before they are cut to the installation's.
type Scope struct {
	Account      string
	Repositories []string
	Permissions  map[string]string
}

// Config is what Tokens needs. Pool nil keeps every token in this replica alone (degraded); Seal is
// the AES-256-GCM key the stored tokens are sealed with; Budget nil counts nothing.
type Config struct {
	AppID  string
	Key    *rsa.PrivateKey
	APIURL string // default https://api.github.com
	HTTP   *http.Client
	Pool   *pgxpool.Pool
	Seal   cipher.AEAD
	Now    func() time.Time
	Budget *budget.Budget
}

// Installations is what authorization reads of the App's installations, by account login in any
// case.
type Installations interface {
	Has(account string) bool
	Permissions(account string) map[string]string
}

const (
	// rotateBefore is how long before its expiry an installation token is replaced.
	rotateBefore = 10 * time.Minute
	// minUsable is how much of a token must be left for a replica to keep answering it when the
	// mint of its successor fails.
	minUsable = time.Minute
	// reuseBefore is how long before its expiry a scoped token stops being reused.
	reuseBefore = 5 * time.Minute
	// degradedRetry is how long a replica that could not use the database waits before it tries
	// again: an unreachable database can take a connect timeout to say so.
	degradedRetry = 30 * time.Second
	// workBound bounds a merged piece of work, which no single caller's context may end.
	workBound = 30 * time.Second
)

// Tokens holds the App's installations and tokens.
type Tokens struct {
	appID  string
	signer jose.Signer
	api    *url.URL
	http   *http.Client
	pool   *pgxpool.Pool
	seal   cipher.AEAD
	now    func() time.Time
	budget *budget.Budget

	flights singleflight.Group
	stop    context.CancelFunc
	stopped chan struct{}

	mu            sync.Mutex
	installations map[string]Installation // by lowercase login
	current       map[int64]*held
	scoped        map[scopeKey]Token
	ownGeneration int64
}

// New reads the App's installations and, with a pool, starts listening for the rotations other
// replicas make.
func New(ctx context.Context, cfg Config) (*Tokens, error) {
	switch {
	case cfg.AppID == "":
		return nil, errors.New("tokens: no App id")
	case cfg.Key == nil:
		return nil, errors.New("tokens: no App key")
	case cfg.Seal == nil:
		return nil, errors.New("tokens: no seal key")
	}
	api, err := url.Parse(strings.TrimSuffix(cmp.Or(cfg.APIURL, "https://api.github.com"), "/"))
	if err != nil || api.Scheme == "" || api.Host == "" {
		return nil, fmt.Errorf("tokens: the API URL %q is no absolute URL", cfg.APIURL)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: cfg.Key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, fmt.Errorf("tokens: the App key: %w", err)
	}
	t := &Tokens{
		appID: cfg.AppID, signer: signer, api: api, http: cmp.Or(cfg.HTTP, &http.Client{Timeout: workBound}),
		pool: cfg.Pool, seal: cfg.Seal, now: cfg.Now, budget: cfg.Budget,
		stopped: make(chan struct{}), current: map[int64]*held{}, scoped: map[scopeKey]Token{},
	}
	if t.now == nil {
		t.now = time.Now
	}
	if err := t.readListing(ctx); err != nil {
		return nil, err
	}
	t.degrade(t.pool == nil)
	listening, stop := context.WithCancel(context.WithoutCancel(ctx))
	t.stop = stop
	if t.pool == nil {
		close(t.stopped)
		return t, nil
	}
	go t.listen(listening)
	return t, nil
}

// Close stops listening for rotations.
func (t *Tokens) Close() {
	t.stop()
	<-t.stopped
}

// do runs work once for every caller of key at once, under a context no one caller's end cancels.
func (t *Tokens) do(ctx context.Context, key string, work func(context.Context) (any, error)) (any, error) {
	result := t.flights.DoChan(key, func() (any, error) {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), workBound)
		defer cancel()
		return work(bounded)
	})
	select {
	case r := <-result:
		return r.Val, r.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *Tokens) degrade(on bool) {
	if t.budget != nil {
		t.budget.Degraded("database", on)
	}
}

func (t *Tokens) minted(kind string) {
	if t.budget != nil {
		t.budget.Minted(kind)
	}
}
