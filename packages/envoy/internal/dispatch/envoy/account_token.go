package envoy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/fileerr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
)

var ErrAccountToken = errors.New("the listener account token cannot be presented")

type accountTokenError struct{ error }

func (accountTokenError) Is(target error) bool {
	return target == ErrAccountToken || target == ErrUnavailable
}

func (e accountTokenError) Unwrap() error { return e.error }

var ErrNoListenerIdentity = errors.New("envoy: this Dispatch presents no identity to the Envoy listener, which takes every send's source dispatch, a send's role mark, and the post a role publish delivers, from Dispatch's own identity alone; set ENVOY_ACCOUNT_TOKEN_FILE to Dispatch's service-account token for the listener's audience, or on Google Cloud ENVOY_ACCOUNT_GOOGLE_AUDIENCE to the listener's ENVOY_OIDC_GOOGLE_AUDIENCE (packages/envoy/deploy/README.md, \"Dispatch's identity at the Envoy listener\")")

func CheckGoogleIdentity(ctx context.Context) error {
	if _, err := googleidentity.Probe(ctx); errors.Is(err, googleidentity.ErrNoMetadataServer) {
		return fmt.Errorf("ENVOY_ACCOUNT_GOOGLE_AUDIENCE gives Dispatch its Google Cloud machine's identity at the Envoy listener, and this machine has no Google metadata server to mint it; set ENVOY_ACCOUNT_TOKEN_FILE off Google Cloud (packages/envoy/deploy/README.md, \"Dispatch's identity at the Envoy listener\"): %w", err)
	}
	return nil
}

type listenerIdentity interface {
	token(ctx context.Context, now time.Time) (string, error)
	forget()
}

type tokenFile string

func (f tokenFile) token(_ context.Context, now time.Time) (string, error) {
	return accountTokenFromFile(string(f), now)
}

func (tokenFile) forget() {}

type googleIdentity struct {
	audience string
	mu       sync.Mutex
	held     string
	expires  time.Time
	mint     *googleMint
}

type googleMint struct {
	done  chan struct{}
	token string
	err   error
}

func (g *googleIdentity) token(ctx context.Context, now time.Time) (string, error) {
	g.mu.Lock()
	if g.held != "" && now.Add(accountTokenExpiryMargin).Before(g.expires) {
		held := g.held
		g.mu.Unlock()
		return held, nil
	}
	mint := g.mint
	if mint == nil {
		mint = &googleMint{done: make(chan struct{})}
		g.mint = mint
		go g.run(mint)
	}
	g.mu.Unlock()
	select {
	case <-mint.done:
		return mint.token, mint.err
	case <-ctx.Done():
		return "", accountTokenError{fmt.Errorf("%w: wait for a Google identity token for %s: %v", ErrAccountToken, g.audience, ctx.Err())}
	}
}

const googleMintTimeout = 10 * time.Second

func (g *googleIdentity) run(mint *googleMint) {
	ctx, cancel := context.WithTimeout(context.Background(), googleMintTimeout)
	defer cancel()
	token, err := googleidentity.Token(ctx, g.audience)
	var expires time.Time
	if err != nil {
		err = accountTokenError{fmt.Errorf("%w: mint a Google identity token for %s: %v", ErrAccountToken, g.audience, err)}
	} else if exp, ok := tokenExpiry(token); !ok || !time.Now().Add(accountTokenExpiryMargin).Before(exp) {
		token, err = "", accountTokenError{fmt.Errorf("%w: the metadata server minted a Google identity token for %s that names no exp far enough ahead", ErrAccountToken, g.audience)}
	} else {
		expires = exp
	}
	g.mu.Lock()
	if err == nil {
		g.held, g.expires = token, expires
	}
	g.mint = nil
	g.mu.Unlock()
	mint.token, mint.err = token, err
	close(mint.done)
}

func (g *googleIdentity) forget() {
	g.mu.Lock()
	g.held, g.expires = "", time.Time{}
	g.mu.Unlock()
}

const accountTokenExpiryMargin = 10 * time.Second

const accountTokenFileSetting = "ENVOY_ACCOUNT_TOKEN_FILE"

func accountTokenFromFile(path string, now time.Time) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", accountTokenError{fmt.Errorf("%w: %s names a file that cannot be read: %s", ErrAccountToken, accountTokenFileSetting, fileerr.Class(err))}
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", accountTokenError{fmt.Errorf("%w: the file %s names holds no token", ErrAccountToken, accountTokenFileSetting)}
	}
	if expiry, ok := tokenExpiry(token); ok && !now.Add(accountTokenExpiryMargin).Before(expiry) {
		return "", accountTokenError{fmt.Errorf("%w: the token in the file %s names expires at %s and the file holds no newer one",
			ErrAccountToken, accountTokenFileSetting, expiry.UTC().Format(time.RFC3339))}
	}
	return token, nil
}

func tokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Expiry *float64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Expiry == nil {
		return time.Time{}, false
	}
	return time.Unix(int64(*claims.Expiry), 0), true
}

func (c *Client) presentsIdentity() bool {
	return c.identity != nil
}

func (c *Client) authorize(request *http.Request, shared bool) error {
	if c.identity != nil && !shared {
		token, err := c.identity.token(request.Context(), time.Now())
		if err != nil {
			return err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		return nil
	}
	if c.apiToken != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiToken)
	}
	return nil
}
