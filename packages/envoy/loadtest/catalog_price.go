package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	catalogBase            = "https://cloudbilling.googleapis.com/v1"
	catalogCloudSQLService = "9662-B51E-5089"
	catalogPageSize        = 5000
	catalogPageMax         = 50
)

const (
	catalogRegional = "regional"
	catalogZonal    = "zonal"
)

var catalogClient = &http.Client{Timeout: 2 * time.Minute}

type catalogSKU struct {
	SKUID       string `json:"skuId"`
	Description string `json:"description"`
	Category    struct {
		UsageType string `json:"usageType"`
	} `json:"category"`
	ServiceRegions []string         `json:"serviceRegions"`
	PricingInfo    []catalogPricing `json:"pricingInfo"`
}

type catalogPricing struct {
	EffectiveTime     time.Time `json:"effectiveTime"`
	PricingExpression struct {
		UsageUnit            string `json:"usageUnit"`
		UsageUnitDescription string `json:"usageUnitDescription"`
		TieredRates          []struct {
			StartUsageAmount float64      `json:"startUsageAmount"`
			UnitPrice        catalogMoney `json:"unitPrice"`
		} `json:"tieredRates"`
	} `json:"pricingExpression"`
}

type catalogMoney struct {
	CurrencyCode string `json:"currencyCode"`
	Units        string `json:"units"`
	Nanos        int64  `json:"nanos"`
}

func (m catalogMoney) amount() (float64, error) {
	units := int64(0)
	if m.Units != "" {
		var err error
		if units, err = strconv.ParseInt(m.Units, 10, 64); err != nil {
			return 0, fmt.Errorf("units %q is no whole number", m.Units)
		}
	}
	return float64(units) + float64(m.Nanos)/1e9, nil
}

func catalogSKUsURL(base string) string {
	return strings.TrimSuffix(base, "/") + "/services/" + catalogCloudSQLService + "/skus"
}

type catalogFile struct {
	Service   string            `json:"service"`
	API       string            `json:"api"`
	FetchedAt time.Time         `json:"fetched_at"`
	Regions   []string          `json:"regions"`
	SKUs      []json.RawMessage `json:"skus"`
}

const catalogDefaultRegions = shapePriceRegion + "," + shapePriceBesideRegion

func catalogSKUsIn(skus []json.RawMessage, regions []string) ([]json.RawMessage, error) {
	var kept []json.RawMessage
	for i, raw := range skus {
		var s struct {
			ServiceRegions []string `json:"serviceRegions"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("SKU %d of the list is no Catalog SKU: %w", i+1, err)
		}
		if len(s.ServiceRegions) == 0 || slices.ContainsFunc(s.ServiceRegions, func(r string) bool {
			return r == "global" || slices.Contains(regions, r)
		}) {
			kept = append(kept, raw)
		}
	}
	return kept, nil
}

func readCatalogSKUs(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource) ([]json.RawMessage, error) {
	endpoint := catalogSKUsURL(base)
	call := "GET " + endpoint
	var skus []json.RawMessage
	pageToken := ""
	for page := 1; ; page++ {
		if page > catalogPageMax {
			return nil, fmt.Errorf("%s ran past %d pages", call, catalogPageMax)
		}
		q := url.Values{}
		q.Set("pageSize", strconv.Itoa(catalogPageSize))
		q.Set("currencyCode", "USD")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		bearer, err := cloudsqlBearer(tokens)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", call, err)
		}
		req.Header.Set("Authorization", bearer)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s failed: %w", call, err)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<26))
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s failed: %w", call, err)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s (page %d) answered %d: %s", call, page, resp.StatusCode, trunc(b))
		}
		var answer struct {
			SKUs          []json.RawMessage `json:"skus"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := json.Unmarshal(b, &answer); err != nil {
			return nil, fmt.Errorf("%s (page %d) answered no page of SKUs: %w", call, page, err)
		}
		skus = append(skus, answer.SKUs...)
		if answer.NextPageToken == "" {
			if len(skus) == 0 {
				return nil, fmt.Errorf("%s answered no SKU", call)
			}
			return skus, nil
		}
		pageToken = answer.NextPageToken
	}
}

func runCatalogFetch(args []string) error { return catalogFetchCommand(args, googleTokenSource) }

func catalogFetchCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("catalog-fetch", "-out <file> [-regions <region,...>] [-api <url>]",
		`Reads every page of the Cloud Billing Catalog API's list of Cloud SQL's SKUs (service `+catalogCloudSQLService+`,
GET `+catalogSKUsURL(catalogBase)+`, in USD) as this process's Google identity
(Application Default Credentials) and writes those that serve one of -regions as one JSON file,
which shape-price -catalog prices from; a SKU that names no region, or the global one, is kept. It
runs as a Job whose identity is a Google service account: the Catalog answers 401 to a federated
workload identity token, such as the issue pod's. Any answer but 200, and a list of no SKU, is
refused, naming the call and the answer, and writes no file.

JSON fields: service, api (the list read), fetched_at (when the read began, UTC), regions
(-regions) and skus (each SKU kept, as the Catalog wrote it).`)
	out := fs.String("out", "", "where the file is written (required)")
	regionList := fs.String("regions", catalogDefaultRegions, "the regions whose SKUs the file keeps, comma-separated")
	api := fs.String("api", catalogBase, "the Cloud Billing Catalog API's versioned base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	var regions []string
	for r := range strings.SplitSeq(*regionList, ",") {
		if r = strings.TrimSpace(r); r != "" {
			regions = append(regions, r)
		}
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: where the catalog file is written")
	case len(regions) == 0:
		return errors.New("-regions is required: the regions whose SKUs the file keeps")
	case *api == "":
		return errors.New("-api is required: the Cloud Billing Catalog API's versioned base URL")
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	f := catalogFile{Service: catalogCloudSQLService, API: catalogSKUsURL(*api), FetchedAt: time.Now().UTC(), Regions: regions}
	listed, err := readCatalogSKUs(ctx, catalogClient, *api, tokens)
	if err != nil {
		return err
	}
	if f.SKUs, err = catalogSKUsIn(listed, regions); err != nil {
		return err
	}
	if len(f.SKUs) == 0 {
		return fmt.Errorf("none of the %d SKUs of GET %s serves %s", len(listed), f.API, strings.Join(regions, ", "))
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		return err
	}
	newLogger("catalog-fetch").Printf("wrote %s: %d of the %d SKUs of service %s, those of %s, %d bytes, fetched at %s",
		*out, len(f.SKUs), len(listed), f.Service, strings.Join(regions, ", "), len(b)+1, f.FetchedAt.Format(time.RFC3339))
	return nil
}

func readCatalogFile(path string, need ...string) (catalogFile, []catalogSKU, error) {
	var f catalogFile
	b, err := os.ReadFile(path)
	if err != nil {
		return f, nil, fmt.Errorf("-catalog: %w", err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, nil, fmt.Errorf("-catalog %s is not a file catalog-fetch wrote: %w", path, err)
	}
	switch {
	case f.Service != catalogCloudSQLService:
		return f, nil, fmt.Errorf("-catalog %s holds service %q's SKUs, not Cloud SQL's (%s)", path, f.Service, catalogCloudSQLService)
	case f.FetchedAt.IsZero():
		return f, nil, fmt.Errorf("-catalog %s names no fetched_at, the day its prices were read", path)
	case len(f.SKUs) == 0:
		return f, nil, fmt.Errorf("-catalog %s holds no SKU", path)
	}
	for _, r := range need {
		if !slices.Contains(f.Regions, r) {
			return f, nil, fmt.Errorf("-catalog %s keeps the SKUs of %s, not of %s, which the price is made in", path, strings.Join(f.Regions, ", "), r)
		}
	}
	skus := make([]catalogSKU, len(f.SKUs))
	for i, raw := range f.SKUs {
		if err := json.Unmarshal(raw, &skus[i]); err != nil {
			return f, nil, fmt.Errorf("-catalog %s: SKU %d is no Catalog SKU: %w", path, i+1, err)
		}
	}
	return f, skus, nil
}

var catalogPostgresSKU = regexp.MustCompile(`^Cloud SQL for Postgre(?:s|SQL): (Regional|Zonal)\s*-\s*(.+?) in \S.*$`)

type catalogKey struct{ region, availability, part string }

type catalogIndex map[catalogKey][]*catalogSKU

func indexCatalog(skus []catalogSKU) catalogIndex {
	ix := catalogIndex{}
	for i := range skus {
		s := &skus[i]
		if s.Category.UsageType != "OnDemand" {
			continue
		}
		m := catalogPostgresSKU.FindStringSubmatch(strings.TrimSpace(s.Description))
		if m == nil {
			continue
		}
		for _, region := range s.ServiceRegions {
			k := catalogKey{region, strings.ToLower(m[1]), strings.ToLower(m[2])}
			ix[k] = append(ix[k], s)
		}
	}
	return ix
}

type catalogRate struct {
	SKUID           string    `json:"sku_id"`
	Description     string    `json:"description"`
	UnitPriceUSD    float64   `json:"unit_price_usd"`
	Unit            string    `json:"unit"`
	UnitDescription string    `json:"unit_description"`
	EffectiveTime   time.Time `json:"effective_time"`
}

func (ix catalogIndex) rate(region, availability, part, unit, what string) (catalogRate, error) {
	wanted := fmt.Sprintf("Cloud SQL for PostgreSQL: %s - %s in <place>", strings.ToUpper(availability[:1])+availability[1:], part)
	found := ix[catalogKey{region, availability, strings.ToLower(part)}]
	switch len(found) {
	case 0:
		return catalogRate{}, fmt.Errorf("no OnDemand SKU of Cloud SQL in %s prices %s %s: none is described %q", region, availability, what, wanted)
	case 1:
	default:
		ids := make([]string, len(found))
		for i, s := range found {
			ids[i] = s.SKUID + " (" + strings.TrimSpace(s.Description) + ")"
		}
		return catalogRate{}, fmt.Errorf("%d SKUs of Cloud SQL in %s price %s %s: %s", len(found), region, availability, what, strings.Join(ids, ", "))
	}
	s := found[0]
	name := fmt.Sprintf("SKU %s (%q)", s.SKUID, strings.TrimSpace(s.Description))
	if len(s.PricingInfo) == 0 {
		return catalogRate{}, fmt.Errorf("%s, which prices %s %s, holds no price", name, availability, what)
	}
	p := slices.MaxFunc(s.PricingInfo, func(a, b catalogPricing) int { return a.EffectiveTime.Compare(b.EffectiveTime) })
	e := p.PricingExpression
	switch {
	case e.UsageUnit != unit:
		return catalogRate{}, fmt.Errorf("%s prices %s %s per %q, and the price takes it per %q", name, availability, what, e.UsageUnit, unit)
	case len(e.TieredRates) != 1 || e.TieredRates[0].StartUsageAmount != 0:
		return catalogRate{}, fmt.Errorf("%s prices %s %s in %d tiers, and the price takes one, from no usage on", name, availability, what, len(e.TieredRates))
	case e.TieredRates[0].UnitPrice.CurrencyCode != "USD":
		return catalogRate{}, fmt.Errorf("%s prices %s %s in %q, not USD", name, availability, what, e.TieredRates[0].UnitPrice.CurrencyCode)
	}
	usd, err := e.TieredRates[0].UnitPrice.amount()
	if err != nil {
		return catalogRate{}, fmt.Errorf("%s: %w", name, err)
	}
	return catalogRate{
		SKUID: s.SKUID, Description: strings.TrimSpace(s.Description), UnitPriceUSD: usd,
		Unit: e.UsageUnit, UnitDescription: e.UsageUnitDescription, EffectiveTime: p.EffectiveTime,
	}, nil
}
