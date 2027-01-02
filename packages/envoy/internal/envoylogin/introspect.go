package envoylogin

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// introspect asks the broker about a token, and counts that as the broker counts its own read of one.
func introspect(reader *ciphertoken.LoginReader, metrics *natscallout.Metrics) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		reading := metrics.Reading(ctx, natscallout.ReadToken)
		answer, _, err := reader.Read(ctx, token)
		reading(natscallout.ReadOK, err)
		return answer, err
	}
}
