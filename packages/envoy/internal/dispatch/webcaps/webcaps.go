package webcaps

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

func RequestIsEarlierPage(r *http.Request) bool {
	return r.Header.Get(contracts.DispatchWebBuildHeader) != "" &&
		!holdsDocumentDelete(r.Header.Values(contracts.DispatchWebCapabilitiesHeader))
}

func DocumentSocketIsEarlierPage(query url.Values) bool {
	return !holdsDocumentDelete(query[contracts.WebCapabilitiesParam])
}

func holdsDocumentDelete(values []string) bool {
	for _, value := range values {
		for value != "" {
			var token string
			token, value, _ = strings.Cut(value, ",")
			if strings.Trim(token, " \t") == contracts.WebCapabilityDocumentDelete {
				return true
			}
		}
	}
	return false
}

type earlierPageKey struct{}

func WithRequest(ctx context.Context, r *http.Request) context.Context {
	earlier := RequestIsEarlierPage(r)
	if earlier == EarlierPage(ctx) {
		return ctx
	}
	return context.WithValue(ctx, earlierPageKey{}, earlier)
}

func EarlierPage(ctx context.Context) bool {
	earlier, _ := ctx.Value(earlierPageKey{}).(bool)
	return earlier
}
