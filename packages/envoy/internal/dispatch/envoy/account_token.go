package envoy

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/googleidentity"
)

var ErrAccountToken = errors.New("the listener account token cannot be presented")

type accountTokenError struct{ error }

func (accountTokenError) Is(target error) bool {
	return target == ErrAccountToken || target == ErrUnavailable
}

func (e accountTokenError) Unwrap() error { return e.error }

var ErrNoListenerIdentity = errors.New("envoy: this Dispatch presents no identity to the Envoy listener, which takes every send's source dispatch, a send's role mark, and the post a role publish delivers, from Dispatch's own identity alone; set " + config.DispatchAccountTokenFileEnvVar + " to Dispatch's service-account token for the listener's audience, on Google Cloud " + config.DispatchGoogleAudienceEnvVar + " to the listener's ENVOY_OIDC_GOOGLE_AUDIENCE, or " + config.DispatchIDTokenAccountEnvVar + " and " + config.DispatchIDTokenAudienceEnvVar + " to the Google service account Dispatch mints an identity token of and that audience (packages/envoy/deploy/README.md, \"Dispatch's identity at the Envoy listener\")")

// CheckGoogleIdentity refuses a machine no Google metadata server answers for, where setting
// names a Google identity that the metadata server mints or whose mint it pays for.
func CheckGoogleIdentity(ctx context.Context, setting string) error {
	if _, err := googleidentity.Probe(ctx); errors.Is(err, googleidentity.ErrNoMetadataServer) {
		return fmt.Errorf("%s gives Dispatch a Google identity at the Envoy listener that this Google Cloud machine's metadata server mints, or whose mint its access token pays for, and this machine has no Google metadata server; set %s off Google Cloud (packages/envoy/deploy/README.md, \"Dispatch's identity at the Envoy listener\"): %w", setting, config.DispatchAccountTokenFileEnvVar, err)
	}
	return nil
}

type listenerIdentity interface {
	ReadContext(ctx context.Context) (string, error)
	Forget()
}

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
