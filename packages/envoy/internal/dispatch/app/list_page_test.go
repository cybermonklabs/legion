//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type listedInput struct {
	routing.Chain
	Limit     int                      `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset    int                      `query:"offset" minimum:"0"`
	PageToken routing.Optional[string] `query:"page_token"`
	Shade     string                   `query:"shade"`
	Sort      string                   `query:"sort" enum:"name,-name" default:"name"`
}

type listed struct {
	Items []string `json:"items"`
	Next  *string  `json:"next"`
}

type listedOutput struct{ Body listed }

// TestAnOperationReadsThePageThatItsQueryNames follows the next of each page of a list in both
// directions, and sends a token that the list did not make and one that it made for other filters. The
// server opens the page before the handler, and alike whether its decoder or Huma read the query.
func TestAnOperationReadsThePageThatItsQueryNames(t *testing.T) {
	t.Parallel()
	set := routing.NewSet("scratch", routing.Policy{})
	policy := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindCollection, Key: "{name}",
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	}
	policy.Orders = append(policy.Orders, scratchhandlers.ByName(false))
	var bindings []routing.Binding
	for path, versions := range map[string]routing.Versions{"/scratch/listed-by-decoder": 0, "/scratch/listed-by-huma": routing.OnlyV2} {
		policy.Versions = versions
		operation := routing.Declare(set, routing.Operation[listedInput, listedOutput]{
			Huma: huma.Operation{Method: http.MethodGet, Path: path, Description: "List the made-up colours."}, Policy: policy,
		})
		bindings = append(bindings, routing.Bind(operation, func(_ context.Context, in *listedInput) (*listedOutput, error) {
			output := &listedOutput{}
			output.Body.Items, output.Body.Next = scratchhandlers.PageOfNames(*in.Page(), []string{"ecru", "amber", "dun", "blue", "cyan"})
			return output, nil
		}, scratchHooks))
	}
	server := apptest.New(t, apptest.WithModule(apptest.Serving("scratch", bindings...)))
	ask := func(address string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
		request.Header.Set(identity.UserHeader, "alice")
		response := httptest.NewRecorder()
		server.Mux.ServeHTTP(response, request)
		return response
	}
	for _, path := range []string{"/api/v2/scratch/listed-by-decoder", "/api/v2/scratch/listed-by-huma"} {
		names := []string{"amber", "blue", "cyan", "dun", "ecru"}
		var second string
		for _, sort := range []string{"name", "-name"} {
			var got []string
			address, pages := path+"?limit=2&shade=dark&sort="+sort, 0
			for address != "" && pages < 4 {
				var page listed
				if answer := ask(address); answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &page) != nil {
					t.Fatalf("GET %s answered %d %s, want 200 and a page", address, answer.Code, answer.Body)
				}
				got, address, pages = append(got, page.Items...), "", pages+1
				if page.Next != nil {
					address = *page.Next
				}
				if second == "" {
					second = address
				}
			}
			if !slices.Equal(got, names) || pages != 3 {
				t.Errorf("%s in the order %s gave %q on %d pages, want %q on 3", path, sort, got, pages, names)
			}
			slices.Reverse(names)
		}
		for _, refused := range []struct{ why, address, code string }{
			{"a token of no list", path + "?page_token=AA", "PAGE_TOKEN_INVALID"},
			{"a token beside an offset", second + "&offset=1", "PAGE_TOKEN_OFFSET"},
			{"a token of other filters", strings.Replace(second, "shade=dark", "shade=pale", 1), "PAGE_TOKEN_FILTERS"},
		} {
			if answer := ask(refused.address); answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), `"code":"`+refused.code+`"`) {
				t.Errorf("%s at %s answered %d %s, want 400 %s", refused.why, refused.address, answer.Code, answer.Body, refused.code)
			}
		}
	}
}

type offsetListInput struct {
	routing.Chain
	resource.OffsetPage
}

// TestAListsOperationNamesTheRefusalsOfItsReader sends a limit and an offset that are no integers to a list
// that the server's decoder reads and to one that Huma reads. The document that the same server serves lists
// each answered code for the operation, and lists the decoder's two codes for the decoder's list alone.
func TestAListsOperationNamesTheRefusalsOfItsReader(t *testing.T) {
	t.Parallel()
	lists := []struct {
		path, limit, offset string
		versions            routing.Versions
	}{
		{path: "/scratch/paged-by-decoder", limit: "INVALID_LIMIT", offset: "INVALID_OFFSET"},
		{path: "/scratch/paged-by-huma", limit: "INVALID_INPUT", offset: "INVALID_INPUT", versions: routing.OnlyV2},
	}
	set := routing.NewSet("scratch", routing.Policy{})
	var bindings []routing.Binding
	for _, list := range lists {
		operation := routing.Declare(set, routing.Operation[offsetListInput, listedOutput]{
			Huma: huma.Operation{Method: http.MethodGet, Path: list.path, Description: "List the made-up colours."},
			Policy: routing.Policy{
				Versions: list.versions, List: resource.Bounds, Caller: routing.Caller{Kind: routing.CallerSignedIn},
				Sight: routing.SightDeployment, Kind: routing.KindCollection, Key: "{name}",
				Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
			},
		})
		bindings = append(bindings, routing.Bind(operation, func(context.Context, *offsetListInput) (*listedOutput, error) {
			return &listedOutput{}, nil
		}, scratchHooks))
	}
	server := apptest.New(t, apptest.WithModule(apptest.Serving("scratch", bindings...)), apptest.WithSet(set))
	ask := func(address string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
		request.Header.Set(identity.UserHeader, "alice")
		response := httptest.NewRecorder()
		server.Mux.ServeHTTP(response, request)
		return response
	}
	document := readDocument(t, ask("/api/v2/openapi").Body.Bytes())
	for _, list := range lists {
		path := "/api/v2" + list.path
		var stated statedOperation
		if err := json.Unmarshal(document.Paths[path]["get"], &stated); err != nil {
			t.Fatalf("the document states GET %s as %s: %v", path, document.Paths[path]["get"], err)
		}
		for query, code := range map[string]string{"?limit=some": list.limit, "?offset=some": list.offset} {
			if answer := ask(path + query); answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), `"code":"`+code+`"`) {
				t.Errorf("GET %s%s answered %d %s, want 400 %s", path, query, answer.Code, answer.Body, code)
			}
			if stated.RefusalCodes[code] == nil {
				t.Errorf("GET %s answers %s, which its operation does not list", path, code)
			}
		}
		for _, code := range []string{"INVALID_LIMIT", "INVALID_OFFSET"} {
			if listed, answers := stated.RefusalCodes[code] != nil, code == list.limit || code == list.offset; listed != answers {
				t.Errorf("the operation of GET %s lists %s: %t, want %t", path, code, listed, answers)
			}
		}
	}
}

type kitListInput struct {
	routing.Chain
	resource.TokenPage
	Shade   string   `query:"shade"`
	Include []string `query:"include" enum:"text"`
}

// TestAListOfTheKitRefusesAsItsPolicySays serves a list of package resource: the server opens its page before
// the handler, which bounds it where each row renders a member. Each refusal that the kit names for the
// policy is the answer to a request.
func TestAListOfTheKitRefusesAsItsPolicySays(t *testing.T) {
	t.Parallel()
	paging := resource.PagedBy(scratchhandlers.ByName(true))
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[kitListInput, listedOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/kit-list", Description: "List the made-up numbers."},
		Policy: routing.Policy{
			Versions: routing.OnlyV2, List: resource.Bounds, Orders: paging.Orders(), Refusals: paging.Refusals(),
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindCollection, Key: "{name}",
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		},
	})
	var names []string
	for number := range 25 {
		names = append(names, fmt.Sprintf("n%02d", number))
	}
	server := apptest.New(t, apptest.WithModule(apptest.Serving("scratch", routing.Bind(operation, func(_ context.Context, in *kitListInput) (*listedOutput, error) {
		page, err := paging.Open(in.Page(), in.Include...)
		if err != nil {
			return nil, err
		}
		output := &listedOutput{}
		output.Body.Items, output.Body.Next = scratchhandlers.PageOfNames(page.Page, slices.Clone(names))
		return output, nil
	}, scratchHooks))))
	ask := func(address string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
		request.Header.Set(identity.UserHeader, "alice")
		response := httptest.NewRecorder()
		server.Mux.ServeHTTP(response, request)
		return response
	}
	const list = "/api/v2/scratch/kit-list"
	var first listed
	if answer := ask(list + "?include=text"); answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &first) != nil || len(first.Items) != routing.IncludedPageMax || first.Next == nil {
		t.Fatalf("a page whose rows render a member answered %d %s, want %d rows and a next page", answer.Code, answer.Body, routing.IncludedPageMax)
	}
	addresses := map[apicode.Condition]string{
		apicode.LimitOutOfBounds:           list + "?include=text&limit=21",
		apicode.PageTokenUnreadable:        list + "?page_token=AA",
		apicode.ContinuationOfOtherFilters: *first.Next + "&shade=pale",
	}
	refusals := paging.Refusals()
	if len(refusals) != len(addresses) {
		t.Errorf("the kit names %d refusals, want the %d of a page", len(refusals), len(addresses))
	}
	for _, refusal := range refusals {
		address := addresses[refusal.Condition]
		if answer := ask(address); answer.Code != refusal.Code.Status() || !strings.Contains(answer.Body.String(), `"code":"`+refusal.Code.Name()+`"`) {
			t.Errorf("GET %s answered %d %s, and the policy names %d %s", address, answer.Code, answer.Body, refusal.Code.Status(), refusal.Code.Name())
		}
	}
}
