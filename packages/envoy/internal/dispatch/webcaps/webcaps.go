// Package webcaps reads whether a request or a websocket comes from an earlier page: a page of a
// build that names itself (contracts.DispatchWebBuildHeader, contracts.LiveSocketWebBuildParam)
// and not the document-delete capability (contracts.WebCapabilityDocumentDelete). Such a page's
// code cannot change, so Dispatch keeps a document's delete and restore from it: it refuses the
// page's writes of text that can predate a delete, and shows the page no delete and no restore it
// would tear its editor down over. A caller that names no build, an agent or the command line, is
// no earlier page. Nothing here grants or withholds authority.
package webcaps

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RequestIsEarlierPage reports whether r names a page build (contracts.DispatchWebBuildHeader) and
// no value of contracts.DispatchWebCapabilitiesHeader holds the document-delete capability.
func RequestIsEarlierPage(r *http.Request) bool {
	return r.Header.Get(contracts.DispatchWebBuildHeader) != "" &&
		!holdsDocumentDelete(r.Header.Values(contracts.DispatchWebCapabilitiesHeader))
}

// LiveSocketIsEarlierPage reports whether a live socket's query names a page build
// (contracts.LiveSocketWebBuildParam) and no value of contracts.WebCapabilitiesParam holds the
// document-delete capability.
func LiveSocketIsEarlierPage(query url.Values) bool {
	return query.Get(contracts.LiveSocketWebBuildParam) != "" &&
		!holdsDocumentDelete(query[contracts.WebCapabilitiesParam])
}

// DocumentSocketIsEarlierPage reports whether no value of a document socket's
// contracts.WebCapabilitiesParam holds the document-delete capability. A page opens its document
// socket with no build named, so the capability alone decides.
func DocumentSocketIsEarlierPage(query url.Values) bool {
	return !holdsDocumentDelete(query[contracts.WebCapabilitiesParam])
}

// holdsDocumentDelete reports whether a value of values, a list of tokens separated by commas, holds
// contracts.WebCapabilityDocumentDelete as one token, trimmed of spaces and tabs.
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

// WithRequest is ctx recording whether r is an earlier page's (RequestIsEarlierPage), which
// EarlierPage reads. Where ctx already records the same answer it is returned as it is, so a request
// that is no earlier page's, the common one, costs no context.
func WithRequest(ctx context.Context, r *http.Request) context.Context {
	earlier := RequestIsEarlierPage(r)
	if earlier == EarlierPage(ctx) {
		return ctx
	}
	return context.WithValue(ctx, earlierPageKey{}, earlier)
}

// EarlierPage reports what WithRequest recorded on ctx, and false where it recorded nothing.
func EarlierPage(ctx context.Context) bool {
	earlier, _ := ctx.Value(earlierPageKey{}).(bool)
	return earlier
}
