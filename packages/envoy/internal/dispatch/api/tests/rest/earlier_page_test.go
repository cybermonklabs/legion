//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
)

// Every row of the route table runs on the context routeContext makes, since routeHandler, the one
// place a row's chain is built, wraps every row in it; that context says whether its request is an
// earlier page's (webcaps.EarlierPage): one that names its build and not the capability. A page
// that names the capability, and a caller that names no build, are no earlier page. One row, GET
// /api/v1/issues/{key}, is mounted through the chain register builds (routeHandler) with its
// handler replaced by a recorder, as the as_of walk mounts every row
// (TestEveryRowThatDoesNotAnswerAsOfRefusesIt), so a chain that dropped routeContext fails here.
func TestARowsContextSaysWhetherAnEarlierPageSentIt(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	apitest.RegisterTestDashboard(t, database)
	const name = "GET /api/v1/issues/{key}"
	table := apptest.ReadOnlyTable()
	index := slices.IndexFunc(table, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == name })
	if index < 0 {
		t.Fatalf("the route table holds no row %s", name)
	}
	route := table[index]
	var earlier []bool
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		earlier = append(earlier, webcaps.EarlierPage(r.Context()))
		w.WriteHeader(http.StatusNoContent)
	}
	chain := api.ServerRouteHandlerForTest(served, route)
	for _, sender := range []struct{ build, capabilities string }{
		{build: "/assets/index-a.js"},
		{build: "/assets/index-a.js", capabilities: contracts.WebCapabilityDocumentDelete},
		{},
	} {
		request := testserver.AsOfProbe(route, "", "")
		if sender.build != "" {
			request.Header.Set(contracts.DispatchWebBuildHeader, sender.build)
		}
		if sender.capabilities != "" {
			request.Header.Set(contracts.DispatchWebCapabilitiesHeader, sender.capabilities)
		}
		response := httptest.NewRecorder()
		chain.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Fatalf("%s answered %d %s for a request naming build %q and capabilities %q, want the recorder's 204",
				name, response.Code, strings.TrimSpace(response.Body.String()), sender.build, sender.capabilities)
		}
	}
	if want := []bool{true, false, false}; !slices.Equal(earlier, want) {
		t.Fatalf("an earlier page's, a current page's and an agent's request read as earlier pages' %v, want %v", earlier, want)
	}
}

// A write of document text made before a delete is refused by the document service, and every
// route answers that refusal 409, however the route wrapped it, with the words its caller shows:
// a refusal of the caller's write, not a fault of the server's. A page of an earlier build is
// answered EARLIER_PAGE_REFUSED (docs.ErrEarlierPageRefused), and any other caller whose write
// names a count of deletes below the document's DOCUMENT_DELETED_SINCE_READ
// (docs.ErrDocumentDeletedSinceRead).
func TestAWriteRefusedForADeleteSinceItsReadIsAnswered409(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		err   error
		code  string
		words string
	}{
		{err: docs.ErrEarlierPageRefused, code: "EARLIER_PAGE_REFUSED", words: docs.EarlierPageRefusedMessage},
		{err: docs.ErrDocumentDeletedSinceRead, code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/rebuild", nil)
		response := httptest.NewRecorder()
		api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, request, fmt.Errorf("rebuild the document: %w", refusal.err))
		code, text := testserver.RefusalOf(t, response)
		if response.Code != http.StatusConflict || code != refusal.code || text != refusal.words {
			t.Errorf("%v answered %d %s, want 409 %s with the words its caller shows", refusal.err, response.Code, response.Body.String(), refusal.code)
		}
	}
}

// A page of an earlier build whose write names a count of deletes above the document's is refused
// by the document service (docs.ErrEarlierPageCountNotRead), and every route answers it 409
// EARLIER_PAGE_REFUSED, however the route wrapped it, with words that say no read printed that
// count: the document need not have been deleted, so the words are not those of a delete since.
func TestAnEarlierPageNamingACountAboveTheDocumentsIsAnswered409(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/rebuild", nil)
	response := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, request, fmt.Errorf("rebuild the document: %w", docs.ErrEarlierPageCountNotRead))
	code, text := testserver.RefusalOf(t, response)
	if response.Code != http.StatusConflict || code != "EARLIER_PAGE_REFUSED" || text != docs.EarlierPageCountNotReadMessage {
		t.Errorf("%v answered %d %s, want 409 EARLIER_PAGE_REFUSED with the words %q", docs.ErrEarlierPageCountNotRead, response.Code, response.Body.String(), docs.EarlierPageCountNotReadMessage)
	}
	if strings.Contains(text, "deleted since") {
		t.Errorf("the refusal reads %q, want no claim that the document was deleted since", text)
	}
}

// A write that names a count of deletes above the document's is refused by the document service
// (docs.DeleteCountNotReadError), and every route answers it 400 DELETE_COUNT_NOT_READ, however
// the route wrapped it, with words that name both counts: no read printed that count, so the
// answer is not DOCUMENT_DELETED_SINCE_READ.
func TestAWriteNamingACountAboveTheDocumentsIsAnswered400(t *testing.T) {
	t.Parallel()
	for _, refusal := range []docs.DeleteCountNotReadError{{Sent: 1, Document: 0}, {Sent: 2, Document: 1}} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/rebuild", nil)
		response := httptest.NewRecorder()
		api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, request, fmt.Errorf("rebuild the document: %w", refusal))
		code, text := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "DELETE_COUNT_NOT_READ" || text != refusal.Error() {
			t.Errorf("%+v answered %d %s, want 400 DELETE_COUNT_NOT_READ with the words %q", refusal, response.Code, response.Body.String(), refusal.Error())
		}
		sent := regexp.MustCompile(fmt.Sprintf(`\bdelete_count %d\b`, refusal.Sent))
		document := regexp.MustCompile(fmt.Sprintf(`\bcount of deletes is %d\b`, refusal.Document))
		if !sent.MatchString(text) || !document.MatchString(text) {
			t.Errorf("the refusal reads %q, want it to name the count sent (%d) and the document's (%d)", text, refusal.Sent, refusal.Document)
		}
	}
}
