package webcaps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// An earlier page names its build and not the capability; a page of this build or later names the
// capability, in any place of a comma-separated list and in any value of a repeated header; a
// caller that names no build, an agent or the command line, is no earlier page. The document socket
// names no build, so there the capability alone decides.
func TestTheEarlierPagePredicates(t *testing.T) {
	t.Parallel()
	const build = "/assets/index-a.js"
	for _, row := range []struct {
		name         string
		build        string
		capabilities []string
		earlier      bool
	}{
		{name: "a build and no capability", build: build, earlier: true},
		{name: "a build and the capability among others", build: build, capabilities: []string{"other, document-delete"}},
		{name: "no build", earlier: false},
		{name: "a repeated header whose second value holds the token", build: build, capabilities: []string{"other", "document-delete"}},
		{name: "a token that only begins with the capability", build: build, capabilities: []string{"document-deleted"}, earlier: true},
		{name: "the capability in other letters", build: build, capabilities: []string{"Document-Delete"}, earlier: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/a", nil)
			if row.build != "" {
				request.Header.Set(contracts.DispatchWebBuildHeader, row.build)
			}
			for _, value := range row.capabilities {
				request.Header.Add(contracts.DispatchWebCapabilitiesHeader, value)
			}
			if got := RequestIsEarlierPage(request); got != row.earlier {
				t.Errorf("RequestIsEarlierPage = %t, want %t", got, row.earlier)
			}
			if got := EarlierPage(WithRequest(context.Background(), request)); got != row.earlier {
				t.Errorf("EarlierPage of the request's context = %t, want %t", got, row.earlier)
			}
		})
	}

	t.Run("an unsubscribe goes by a capability of its own", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			build, capabilities string
			predates            bool
		}{
			{build: build, predates: true},
			{build: build, capabilities: contracts.WebCapabilityDocumentDelete, predates: true},
			{build: build, capabilities: contracts.WebCapabilityDocumentDelete + ", " + contracts.WebCapabilityUnsubscribeRequest},
			{},
		} {
			request := httptest.NewRequest(http.MethodDelete, "/api/v2/issues/T-1/subscribers/a", nil)
			request.Header.Set(contracts.DispatchWebBuildHeader, row.build)
			request.Header.Set(contracts.DispatchWebCapabilitiesHeader, row.capabilities)
			if got := RequestPredatesUnsubscribeRequests(request); got != row.predates {
				t.Errorf("RequestPredatesUnsubscribeRequests of build %q with %q = %t, want %t", row.build, row.capabilities, got, row.predates)
			}
		}
	})

	t.Run("a document socket is an earlier page's unless it names the capability", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			query   url.Values
			earlier bool
		}{
			{query: url.Values{contracts.WebCapabilitiesParam: {contracts.WebCapabilityDocumentDelete}}},
			{query: url.Values{contracts.WebCapabilitiesParam: {"other,document-delete"}}},
			{query: url.Values{"schema_version": {"7"}}, earlier: true},
			{query: url.Values{contracts.WebCapabilitiesParam: {"other"}}, earlier: true},
		} {
			if got := DocumentSocketIsEarlierPage(row.query); got != row.earlier {
				t.Errorf("DocumentSocketIsEarlierPage(%q) = %t, want %t", row.query.Encode(), got, row.earlier)
			}
		}
	})

	t.Run("a context records its own request, not an outer one's", func(t *testing.T) {
		t.Parallel()
		earlier := httptest.NewRequest(http.MethodGet, "/", nil)
		earlier.Header.Set(contracts.DispatchWebBuildHeader, build)
		current := httptest.NewRequest(http.MethodGet, "/", nil)
		current.Header.Set(contracts.DispatchWebBuildHeader, build)
		current.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
		if EarlierPage(context.Background()) {
			t.Error("a context no request marked reads as an earlier page's")
		}
		outer := WithRequest(context.Background(), earlier)
		if EarlierPage(WithRequest(outer, current)) {
			t.Error("a current page's request on a context an earlier page's marked reads as an earlier page's")
		}
		if !EarlierPage(WithRequest(WithRequest(context.Background(), current), earlier)) {
			t.Error("an earlier page's request on a context a current page's marked reads as a current page's")
		}
	})
}
