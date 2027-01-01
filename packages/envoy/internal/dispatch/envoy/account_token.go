package envoy

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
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
	ReadContext(ctx context.Context) (string, error)
	Forget()
}

const accountTokenFileSetting = "ENVOY_ACCOUNT_TOKEN_FILE"

type fileIdentity struct{ *ciphertoken.AccountToken }

func (f fileIdentity) ReadContext(context.Context) (string, error) { return f.Read() }

func (c *Client) presentsIdentity() bool {
	return c.identity != nil
}

func (c *Client) authorize(request *http.Request, shared bool) error {
	if c.identity != nil && !shared {
		token, err := c.identity.ReadContext(request.Context())
		if err != nil {
			return accountTokenError{keepCanceled(fmt.Errorf("%w: %v", ErrAccountToken, err), err)}
		}
		request.Header.Set("Authorization", "Bearer "+token)
		return nil
	}
	if c.apiToken != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiToken)
	}
	return nil
}
