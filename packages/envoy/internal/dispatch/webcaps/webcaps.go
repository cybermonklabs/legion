// Package webcaps reads the capabilities a page declares. A request is an earlier page's when
// it names a page build (contracts.DispatchWebBuildHeader) and not
// the document-delete capability (contracts.WebCapabilityDocumentDelete); a document socket is an
// earlier page's when it does not name the capability, whether or not it names a build. Such a
// page's code cannot change, so Dispatch answers it in the forms that keep its saved rows: 409
// EARLIER_PAGE_REFUSED at its document socket's upgrade where a capable page's socket is closed with
// 4410, a 4412 close where a delete closes its socket, and EARLIER_PAGE_REFUSED where a capable
// page's out-of-date write is refused with DOCUMENT_DELETED_SINCE_READ. The capability changes no
// answer's content and exempts no write from the check of its count of deletes. A caller that names
// no build, an agent or the command line, is no earlier page. An unsubscribe has a condition of its
// own (RequestPredatesUnsubscribeRequests), refused with the same code. Nothing here grants or
// withholds authority.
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
	return pageLacks(r, contracts.WebCapabilityDocumentDelete)
}

// RequestPredatesUnsubscribeRequests reports whether r names a page build
// (contracts.DispatchWebBuildHeader) and no value of contracts.DispatchWebCapabilitiesHeader holds
// the unsubscribe-request capability. Such a page says "unsubscribed" of an agent whose own program
// has not ended the subscription yet.
func RequestPredatesUnsubscribeRequests(r *http.Request) bool {
	return pageLacks(r, UnsubscribeRequest)
}

// RequestNamesPageBuild reports whether r names a page build (contracts.DispatchWebBuildHeader).
func RequestNamesPageBuild(r *http.Request) bool {
	return r.Header.Get(contracts.DispatchWebBuildHeader) != ""
}

func pageLacks(r *http.Request, capability string) bool {
	return RequestNamesPageBuild(r) && !RequestHasCapability(r, capability)
}

// DocumentSocketIsEarlierPage reports whether no value of a document socket's
// contracts.WebCapabilitiesParam holds the document-delete capability. The capability alone decides:
// a page can open its document socket with no build named.
func DocumentSocketIsEarlierPage(query url.Values) bool {
	return !DocumentSocketHasCapability(query, contracts.WebCapabilityDocumentDelete)
}

// DocumentSocketHasCapability uses query parameters because a browser cannot set headers on
// a document socket; both transports negotiate with the same token rules.
func DocumentSocketHasCapability(query url.Values, capability string) bool {
	return holdsCapability(query[contracts.WebCapabilitiesParam], capability)
}

// RequestHasCapability reports whether any value of Dispatch-Web-Capabilities names capability.
func RequestHasCapability(r *http.Request, capability string) bool {
	return holdsCapability(r.Header.Values(contracts.DispatchWebCapabilitiesHeader), capability)
}

func holdsCapability(values []string, capability string) bool {
	for _, value := range values {
		for value != "" {
			var token string
			token, value, _ = strings.Cut(value, ",")
			if strings.Trim(token, " \t") == capability {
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
