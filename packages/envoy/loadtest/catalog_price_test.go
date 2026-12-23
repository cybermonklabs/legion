package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// catalogFixturePages is the stored Catalog answer: the two pages of the list of Cloud SQL's SKUs,
// each SKU of us-west1 (Oregon) and us-central1 (Iowa) a shape is billed for, the multi-region
// "Americas" SKUs of Enterprise's general-purpose series on the second page, and SKUs of the same
// service that price no shape here (MySQL, extended support, C4, another region, a commitment, a
// tiered developer SKU and a trial).
var catalogFixturePages = []string{"testdata/catalog/cloudsql-skus-page-1.json", "testdata/catalog/cloudsql-skus-page-2.json"}

// catalogPages is the stored answer decoded, so a test can take a SKU out or change one.
type catalogPages []map[string]any

func readCatalogFixture(t *testing.T) catalogPages {
	t.Helper()
	pages := make(catalogPages, len(catalogFixturePages))
	for i, path := range catalogFixturePages {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &pages[i]); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	return pages
}

func (p catalogPages) sku(skuID string) (map[string]any, bool) {
	for _, page := range p {
		for _, s := range page["skus"].([]any) {
			if m := s.(map[string]any); m["skuId"] == skuID {
				return m, true
			}
		}
	}
	return nil, false
}

func (p catalogPages) edit(t *testing.T, skuID string, change func(map[string]any)) catalogPages {
	t.Helper()
	m, ok := p.sku(skuID)
	if !ok {
		t.Fatalf("the fixture holds no SKU %s", skuID)
	}
	change(m)
	return p
}

func (p catalogPages) without(t *testing.T, skuID string) catalogPages {
	t.Helper()
	for _, page := range p {
		skus := page["skus"].([]any)
		if i := slices.IndexFunc(skus, func(s any) bool { return s.(map[string]any)["skuId"] == skuID }); i >= 0 {
			page["skus"] = slices.Delete(skus, i, i+1)
			return p
		}
	}
	t.Fatalf("the fixture holds no SKU %s", skuID)
	return p
}

func (p catalogPages) with(t *testing.T, skuID, newID string, change func(map[string]any)) catalogPages {
	t.Helper()
	m, ok := p.sku(skuID)
	if !ok {
		t.Fatalf("the fixture holds no SKU %s", skuID)
	}
	var c map[string]any
	b, _ := json.Marshal(m)
	_ = json.Unmarshal(b, &c)
	c["skuId"], c["name"] = newID, "services/"+catalogCloudSQLService+"/skus/"+newID
	if change != nil {
		change(c)
	}
	last := p[len(p)-1]
	last["skus"] = append(last["skus"].([]any), c)
	return p
}

// catalogRequests is what a fake Catalog was asked: each page token, in order.
type catalogRequests struct {
	mu     sync.Mutex
	tokens []string
	pages  []string
}

func (r *catalogRequests) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tokens)
}

// serveCatalog is a fake Cloud Billing Catalog API answering the list of Cloud SQL's SKUs from
// pages, page i+1 behind the page token page i names, to the test's access token alone, as Google
// answers a request with no valid credential; a token that names no page it holds is refused.
func serveCatalog(t *testing.T, pages catalogPages) (string, *catalogRequests) {
	t.Helper()
	bodies := make([][]byte, len(pages))
	tokens := map[string]int{"": 0}
	for i, page := range pages {
		b, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		bodies[i] = b
		if next, _ := page["nextPageToken"].(string); next != "" && i+1 < len(pages) {
			tokens[next] = i + 1
		}
	}
	seen := &catalogRequests{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/services/"+catalogCloudSQLService+"/skus" {
			http.Error(w, `{"error": {"code": 404, "status": "NOT_FOUND"}}`, http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+cloudsqlTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error": {"code": 401, "message": "Request had invalid authentication credentials.", "status": "UNAUTHENTICATED"}}`))
			return
		}
		q := r.URL.Query()
		token := q.Get("pageToken")
		seen.mu.Lock()
		seen.tokens = append(seen.tokens, token)
		seen.pages = append(seen.pages, q.Get("pageSize")+" "+q.Get("currencyCode"))
		seen.mu.Unlock()
		i, ok := tokens[token]
		if !ok {
			http.Error(w, `{"error": {"code": 400, "status": "INVALID_ARGUMENT"}}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bodies[i])
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1", seen
}

// catalogTestFetchedAt is when the stored answer's catalog file says it was read.
var catalogTestFetchedAt = time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)

// writeCatalogFile writes pages' SKUs as catalog-fetch writes its file for us-west1 and
// us-central1, fetched at catalogTestFetchedAt, and returns its path.
func writeCatalogFile(t *testing.T, pages catalogPages) string {
	t.Helper()
	return writeCatalogFileFor(t, pages, shapePriceRegion, shapePriceBesideRegion)
}

// writeCatalogFileFor is writeCatalogFile with regions as the file's regions.
func writeCatalogFileFor(t *testing.T, pages catalogPages, regions ...string) string {
	t.Helper()
	f := catalogFile{Service: catalogCloudSQLService, API: catalogSKUsURL(catalogBase), FetchedAt: catalogTestFetchedAt, Regions: regions}
	for _, page := range pages {
		for _, s := range page["skus"].([]any) {
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			f.SKUs = append(f.SKUs, b)
		}
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// readTestCatalog indexes pages' SKUs as shape-price indexes a catalog file's.
func readTestCatalog(t *testing.T, pages catalogPages) catalogIndex {
	t.Helper()
	_, skus, err := readCatalogFile(writeCatalogFile(t, pages))
	if err != nil {
		t.Fatalf("readCatalogFile: %v", err)
	}
	return indexCatalog(skus)
}

// catalogFetchRun runs catalog-fetch with args against the fake at api with tokens and decodes the
// file it wrote; the path is that of a file the command was told to write, whether or not it did.
func catalogFetchRun(t *testing.T, api string, tokens oauth2.TokenSource, args ...string) (catalogFile, string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.json")
	err := catalogFetchCommand(append([]string{"-out", path, "-api", api}, args...), func(context.Context) (oauth2.TokenSource, error) { return tokens, nil })
	if err != nil {
		return catalogFile{}, path, err
	}
	var f catalogFile
	b, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatalf("catalog-fetch wrote no -out: %v", rerr)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("catalog-fetch's file does not decode: %v", err)
	}
	return f, path, nil
}

// catalog-fetch reads the list page after page, as this process's Google identity, in US dollars,
// until a page names no next one, and writes every SKU of us-west1 and us-central1 as the Catalog
// wrote it, with the service, the list it read, when, and the regions it kept. The stored answer's
// one SKU of another region is taken out here; the next test keeps the regions.
func TestCatalogFetchWritesEverySKUOfEveryPage(t *testing.T) {
	pages := readCatalogFixture(t).without(t, "A5FB-FA77-C281")
	api, seen := serveCatalog(t, pages)
	tokens, _ := cloudsqlTestTokens(context.Background())
	before := time.Now().UTC()
	f, _, err := catalogFetchRun(t, api, tokens)
	after := time.Now().UTC()
	if err != nil {
		t.Fatalf("catalog-fetch: %v", err)
	}
	var want []any
	for _, page := range pages {
		want = append(want, page["skus"].([]any)...)
	}
	if len(f.SKUs) != len(want) {
		t.Fatalf("wrote %d SKUs, want the %d of both pages", len(f.SKUs), len(want))
	}
	for i, raw := range f.SKUs {
		var got any
		if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want[i]) {
			t.Errorf("SKU %d written as %s, want it as the Catalog wrote it", i+1, raw)
		}
	}
	if f.Service != catalogCloudSQLService || f.API != api+"/services/"+catalogCloudSQLService+"/skus" ||
		f.FetchedAt.Before(before.Add(-time.Second)) || f.FetchedAt.After(after.Add(time.Second)) ||
		!slices.Equal(f.Regions, []string{"us-west1", "us-central1"}) {
		t.Errorf("service %q, api %q, fetched at %v, regions %q; want %s, the fake's list, between %v and %v, us-west1 and us-central1",
			f.Service, f.API, f.FetchedAt, f.Regions, catalogCloudSQLService, before, after)
	}
	if got := seen.seen(); !slices.Equal(got, []string{"", "page-2"}) {
		t.Errorf("page tokens asked %q, want the first page and then page-2", got)
	}
	if seen.pages[0] != "5000 USD" {
		t.Errorf("asked page size and currency %q, want 5000 USD", seen.pages[0])
	}
}

// catalog-fetch keeps a SKU that serves one of -regions, or that names no region or the global
// one, and drops the rest: of the stored answer's 62 SKUs and three more (global, no region,
// europe-west1), the default regions drop us-east7's and europe-west1's, and us-west1 alone drops
// also the 25 that serve us-central1 alone.
func TestCatalogFetchKeepsTheSKUsOfItsRegions(t *testing.T) {
	const global, none, europe = "AAAA-0000-0001", "AAAA-0000-0002", "AAAA-0000-0003"
	pages := readCatalogFixture(t).
		with(t, "63BA-5526-3619", global, func(m map[string]any) { m["serviceRegions"] = []any{"global"} }).
		with(t, "63BA-5526-3619", none, func(m map[string]any) { delete(m, "serviceRegions") }).
		with(t, "63BA-5526-3619", europe, func(m map[string]any) { m["serviceRegions"] = []any{"europe-west1"} })
	api, _ := serveCatalog(t, pages)
	tokens, _ := cloudsqlTestTokens(context.Background())
	for _, c := range []struct {
		name          string
		args, regions []string
		kept          int
		dropped       []string
	}{
		{"the default regions", nil, []string{"us-west1", "us-central1"}, 63, []string{"A5FB-FA77-C281", europe}},
		{"us-west1 alone", []string{"-regions", " us-west1 "}, []string{"us-west1"}, 38, []string{"A5FB-FA77-C281", europe, "7546-1C79-A87B", "21EA-441C-A33F"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _, err := catalogFetchRun(t, api, tokens, c.args...)
			if err != nil {
				t.Fatalf("catalog-fetch: %v", err)
			}
			ids := map[string]bool{}
			for _, raw := range f.SKUs {
				var s catalogSKU
				_ = json.Unmarshal(raw, &s)
				ids[s.SKUID] = true
			}
			if len(f.SKUs) != c.kept || !slices.Equal(f.Regions, c.regions) {
				t.Errorf("kept %d SKUs for regions %q, want %d for %q", len(f.SKUs), f.Regions, c.kept, c.regions)
			}
			for _, id := range c.dropped {
				if ids[id] {
					t.Errorf("kept SKU %s, which serves none of %q", id, c.regions)
				}
			}
			for _, id := range []string{global, none, "1912-86A6-9950", "7D78-5211-83A3"} {
				if !ids[id] {
					t.Errorf("dropped SKU %s, which serves %q", id, c.regions)
				}
			}
		})
	}
	if _, _, err := catalogFetchRun(t, api, tokens, "-regions", " , "); err == nil || !strings.Contains(err.Error(), "-regions") {
		t.Errorf("no region answered %v, want a refusal naming -regions", err)
	}
}

// A refused read names the call it made and the Catalog's answer, which is what a missing grant is
// reported with, and writes no file; a process with no access token is refused before any call,
// and so is a list of no SKU and a command with nowhere to write.
func TestCatalogFetchRefusalNamesTheCallAndTheAnswer(t *testing.T) {
	api, _ := serveCatalog(t, readCatalogFixture(t))
	otherIdentity := "another-identity"
	wrong := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: otherIdentity, TokenType: "Bearer"})
	_, path, err := catalogFetchRun(t, api, wrong)
	if err == nil {
		t.Fatal("a refused read answered no error")
	}
	for _, want := range []string{"GET " + api + "/services/" + catalogCloudSQLService + "/skus", "401", "UNAUTHENTICATED"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %q", err, want)
		}
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a refused read left %s (%v)", path, statErr)
	}
	for name, tokens := range map[string]oauth2.TokenSource{
		"a source that fails": failingTokenSource{errors.New("no service account")},
		"an empty token":      oauth2.StaticTokenSource(&oauth2.Token{}),
	} {
		if _, _, err := catalogFetchRun(t, api, tokens); err == nil || !strings.Contains(err.Error(), "no access token") {
			t.Errorf("%s: want a refusal naming the missing access token, got %v", name, err)
		}
	}
	tokens, _ := cloudsqlTestTokens(context.Background())
	pages := readCatalogFixture(t)[:1]
	pages[0]["nextPageToken"] = "a-page-the-catalog-never-gave"
	api, _ = serveCatalog(t, pages)
	if _, _, err := catalogFetchRun(t, api, tokens); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("a page the Catalog refuses answered %v, want its 400 named", err)
	}
	api, _ = serveCatalog(t, catalogPages{{"skus": []any{}, "nextPageToken": ""}})
	if _, _, err := catalogFetchRun(t, api, tokens); err == nil || !strings.Contains(err.Error(), "no SKU") {
		t.Errorf("an empty list answered %v, want a refusal naming no SKU", err)
	}
	if err := catalogFetchCommand([]string{"-api", api}, cloudsqlTestTokens); err == nil || !strings.Contains(err.Error(), "-out") {
		t.Errorf("no -out answered %v, want a refusal naming -out", err)
	}
}

// A component is the one OnDemand SKU of the region whose description names it, of either form of
// the engine's name and with or without a space before the hyphen. The general-purpose vCPU of
// either region is one SKU although MySQL's, a trial's and extended support's descriptions end the
// same way, and Enterprise Plus's N vCPU in us-west1 is one although another region has its own.
func TestACatalogComponentIsTheOneSKUItsDescriptionNames(t *testing.T) {
	ix := readTestCatalog(t, readCatalogFixture(t))
	for _, c := range []struct {
		region, availability, body, unit string
		id, description                  string
		usd                              float64
	}{
		{"us-west1", catalogRegional, "vCPU", "h", "1912-86A6-9950", "Cloud SQL for PostgreSQL: Regional - vCPU in Americas", 0.0826},
		{"us-central1", catalogRegional, "vCPU", "h", "1912-86A6-9950", "Cloud SQL for PostgreSQL: Regional - vCPU in Americas", 0.0826},
		{"us-west1", catalogZonal, "RAM", "GiBy.h", "93DA-3F55-CB04", "Cloud SQL for PostgreSQL: Zonal - RAM in Americas", 0.007},
		{"us-west1", catalogRegional, "Enterprise N4 RAM", "GiBy.h", "F992-CFAD-D065", "Cloud SQL for Postgres: Regional- Enterprise N4 RAM in Oregon", 0.014},
		{"us-central1", catalogZonal, "Enterprise N4 vCPU", "h", "2816-0E89-A1E1", "Cloud SQL for Postgres: Zonal - Enterprise N4 vCPU in Iowa", 0.0413},
		{"us-west1", catalogRegional, "Enterprise Plus N vCPU", "h", "0E15-C2AF-5D1E", "Cloud SQL for PostgreSQL: Regional - Enterprise Plus N vCPU in Oregon", 0.1074},
		{"us-west1", catalogRegional, "Enterprise Storage Hyperdisk Balanced IOPS", "mo", "9E37-33E5-1EDE", "Cloud SQL for Postgres: Regional - Enterprise Storage Hyperdisk Balanced IOPS in Oregon", 0.04},
	} {
		got, err := ix.rate(c.region, c.availability, c.body, c.unit, "the test's "+c.body)
		if err != nil {
			t.Errorf("%s %s %s: %v", c.region, c.availability, c.body, err)
			continue
		}
		if got.SKUID != c.id || got.Description != c.description || !closeTo(got.UnitPriceUSD, c.usd) || got.Unit != c.unit || got.UnitDescription == "" ||
			got.EffectiveTime.Format("2006-01-02") != "2026-12-22" {
			t.Errorf("%s %s %s: got %+v, want SKU %s %q at %g per %s, effective 2026-12-22", c.region, c.availability, c.body, got, c.id, c.description, c.usd, c.unit)
		}
	}
	if got, err := ix.rate("us-east7", catalogRegional, "Enterprise N4 vCPU", "h", "the vcpu"); err == nil {
		t.Errorf("us-east7 holds no N4 SKU, yet %s priced it", got.SKUID)
	}
}

// A component no SKU prices, a SKU in another unit than the component's arithmetic, one with more
// than one price tier, one priced in another currency, and two SKUs for one component are each
// refused by name.
func TestACatalogComponentItCannotPriceIsRefused(t *testing.T) {
	for _, c := range []struct {
		name  string
		pages func(t *testing.T) catalogPages
		names []string
	}{
		{"no SKU", func(t *testing.T) catalogPages { return readCatalogFixture(t).without(t, "7D78-5211-83A3") },
			[]string{"the test's component", "regional", "us-west1", "Enterprise N4 vCPU"}},
		{"another unit", func(t *testing.T) catalogPages {
			return readCatalogFixture(t).edit(t, "7D78-5211-83A3", func(m map[string]any) {
				m["pricingInfo"].([]any)[0].(map[string]any)["pricingExpression"].(map[string]any)["usageUnit"] = "mo"
			})
		}, []string{"7D78-5211-83A3", `"mo"`, `"h"`}},
		{"tiers", func(t *testing.T) catalogPages {
			return readCatalogFixture(t).edit(t, "7D78-5211-83A3", func(m map[string]any) {
				pe := m["pricingInfo"].([]any)[0].(map[string]any)["pricingExpression"].(map[string]any)
				rates := pe["tieredRates"].([]any)
				pe["tieredRates"] = append(rates, map[string]any{"startUsageAmount": 1000, "unitPrice": map[string]any{"currencyCode": "USD", "units": "0", "nanos": 1}})
			})
		}, []string{"7D78-5211-83A3", "tier"}},
		{"another currency", func(t *testing.T) catalogPages {
			return readCatalogFixture(t).edit(t, "7D78-5211-83A3", func(m map[string]any) {
				pe := m["pricingInfo"].([]any)[0].(map[string]any)["pricingExpression"].(map[string]any)
				pe["tieredRates"].([]any)[0].(map[string]any)["unitPrice"].(map[string]any)["currencyCode"] = "EUR"
			})
		}, []string{"7D78-5211-83A3", "EUR"}},
		{"two SKUs", func(t *testing.T) catalogPages {
			return readCatalogFixture(t).with(t, "7D78-5211-83A3", "AAAA-BBBB-CCCC", nil)
		}, []string{"7D78-5211-83A3", "AAAA-BBBB-CCCC"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ix := readTestCatalog(t, c.pages(t))
			_, err := ix.rate("us-west1", catalogRegional, "Enterprise N4 vCPU", "h", "the test's component")
			if err == nil {
				t.Fatal("priced, want a refusal")
			}
			for _, want := range c.names {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not name %q", err, want)
				}
			}
		})
	}
}
