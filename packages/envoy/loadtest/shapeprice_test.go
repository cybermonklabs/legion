package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func describeJSON(tier, edition, availability, diskType, diskGB string, extra string) string {
	return fmt.Sprintf(`{
  "kind": "sql#instance",
  "name": "example-scratch-a",
  "project": "example-project",
  "region": "us-west1",
  "gceZone": "us-west1-a",
  "databaseVersion": "POSTGRES_18",
  "backendType": "SECOND_GEN",
  "state": "RUNNABLE",
  "settings": {
    "kind": "sql#settings",
    "tier": %q,
    "edition": %q,
    "availabilityType": %q,
    "pricingPlan": "PER_USE",
    "dataDiskType": %q,
    "dataDiskSizeGb": %q,
    "storageAutoResize": false,
    "activationPolicy": "ALWAYS",
    "settingsVersion": "3"%s
  }
}`, tier, edition, availability, diskType, diskGB, extra)
}

func instanceLine(zone, tier, edition, diskType string, diskGB, iops, throughput int, cache, quoted bool) string {
	n := func(v int) string {
		if quoted {
			return fmt.Sprintf("%q", fmt.Sprint(v))
		}
		return fmt.Sprint(v)
	}
	return fmt.Sprintf(`{"name": "example-scratch-a", "secret": "example-scratch-a-login", "address": "10.20.0.5",
  "databaseVersion": "POSTGRES_18", "zone": %q, "tier": %q, "edition": %q, "availabilityType": "ZONAL",
  "dataDiskType": %q, "dataDiskSizeGb": %s, "dataDiskProvisionedIops": %s, "dataDiskProvisionedThroughput": %s,
  "dataCacheEnabled": %t, "databaseFlags": [{"name": "max_connections", "value": "1000"}]}`,
		zone, tier, edition, diskType, n(diskGB), n(iops), n(throughput), cache)
}

func priceTestFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func shapePriceWith(t *testing.T, catalog string, args ...string) (shapePriceOut, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "price.json")
	var stderr bytes.Buffer
	if err := shapePriceCommand(append(args, "-catalog", catalog, "-out", out), &bytes.Buffer{}, &stderr); err != nil {
		return shapePriceOut{}, err
	}
	var got shapePriceOut
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("shape-price wrote no -out: %v", err)
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("shape-price's output does not decode: %v\n%s", err, b)
	}
	return got, nil
}

func shapePriceRun(t *testing.T, args ...string) (shapePriceOut, error) {
	t.Helper()
	return shapePriceWith(t, writeCatalogFile(t, readCatalogFixture(t)), args...)
}

func closeTo(a, b float64) bool { return math.Abs(a-b) < 0.006 }

func sameBreakdown(g, w shapePriceBreakdown) bool {
	return closeTo(g.Compute, w.Compute) && closeTo(g.Memory, w.Memory) && closeTo(g.Storage, w.Storage) &&
		closeTo(g.IOPSThroughput, w.IOPSThroughput) && closeTo(g.DataCache, w.DataCache) && closeTo(g.Total, w.Total)
}

func checkMonthly(t *testing.T, what string, got, want shapeMonthlyUSD) {
	t.Helper()
	for _, side := range []struct {
		name      string
		got, want shapePriceBreakdown
	}{
		{"regional", got.Regional, want.Regional}, {"zonal", got.Zonal, want.Zonal},
		{"committed_1y", got.Committed1Y, want.Committed1Y}, {"committed_3y", got.Committed3Y, want.Committed3Y},
	} {
		if !sameBreakdown(side.got, side.want) {
			t.Errorf("%s %s: got %+v, want %+v", what, side.name, side.got, side.want)
		}
	}
}

const specShapeDiskGB = "9180"

var (
	wantProd32 = shapeMonthlyUSD{
		Regional:    shapePriceBreakdown{Compute: 1929.536, Memory: 2125.76, Storage: 3121.2, Total: 7176.496},
		Zonal:       shapePriceBreakdown{Compute: 964.768, Memory: 1062.88, Storage: 1560.6, Total: 3588.248},
		Committed1Y: shapePriceBreakdown{Compute: 1447.152, Memory: 1594.32, Storage: 3121.2, Total: 6162.672},
		Committed3Y: shapePriceBreakdown{Compute: 926.17728, Memory: 1020.3648, Storage: 3121.2, Total: 5067.74208},
	}
	wantLarge48 = shapeMonthlyUSD{
		Regional:    shapePriceBreakdown{Compute: 2894.304, Memory: 3188.64, Storage: 3121.2, Total: 9204.144},
		Zonal:       shapePriceBreakdown{Compute: 1447.152, Memory: 1594.32, Storage: 1560.6, Total: 4602.072},
		Committed1Y: shapePriceBreakdown{Compute: 2170.728, Memory: 2391.48, Storage: 3121.2, Total: 7683.408},
		Committed3Y: shapePriceBreakdown{Compute: 1389.26592, Memory: 1530.5472, Storage: 3121.2, Total: 6041.01312},
	}
	wantN448 = shapeMonthlyUSD{
		Regional:    shapePriceBreakdown{Compute: 2894.304, Memory: 3924.48, Storage: 2111.4, IOPSThroughput: 2849.6, Total: 11779.784},
		Zonal:       shapePriceBreakdown{Compute: 1447.152, Memory: 1962.24, Storage: 1055.7, IOPSThroughput: 1424.8, Total: 5889.892},
		Committed1Y: shapePriceBreakdown{Compute: 2170.728, Memory: 2943.36, Storage: 2111.4, IOPSThroughput: 2849.6, Total: 10075.088},
		Committed3Y: shapePriceBreakdown{Compute: 1389.26592, Memory: 1883.7504, Storage: 2111.4, IOPSThroughput: 2849.6, Total: 8234.01632},
	}
	wantEP32Cache = shapeMonthlyUSD{
		Regional:    shapePriceBreakdown{Compute: 2508.864, Memory: 3401.216, Storage: 3121.2, DataCache: 480, Total: 9511.28},
		Zonal:       shapePriceBreakdown{Compute: 1254.432, Memory: 1700.608, Storage: 1560.6, DataCache: 240, Total: 4755.64},
		Committed1Y: shapePriceBreakdown{Compute: 1881.648, Memory: 2550.912, Storage: 3121.2, DataCache: 480, Total: 8033.76},
		Committed3Y: shapePriceBreakdown{Compute: 1204.25472, Memory: 1632.58368, Storage: 3121.2, DataCache: 480, Total: 6438.0384},
	}
	wantCustom64 = shapeMonthlyUSD{
		Regional:    shapePriceBreakdown{Compute: 3859.072, Memory: 4251.52, Storage: 3121.2, Total: 11231.792},
		Zonal:       shapePriceBreakdown{Compute: 1929.536, Memory: 2125.76, Storage: 1560.6, Total: 5615.896},
		Committed1Y: shapePriceBreakdown{Compute: 2894.304, Memory: 3188.64, Storage: 3121.2, Total: 9204.144},
		Committed3Y: shapePriceBreakdown{Compute: 1852.35456, Memory: 2040.7296, Storage: 3121.2, Total: 7014.28416},
	}
)

type specShape struct {
	name, instance string
	vcpus          int
	memoryGiB      float64
	cacheGiB       float64
	want           shapeMonthlyUSD
}

func specShapes() []specShape {
	n4 := instanceLine("us-west1-b", "db-custom-N4-48-393216", "ENTERPRISE", "HYPERDISK_BALANCED", 9500, 70000, 1200, false, false)
	return []specShape{
		{"prod-32", instanceLine("us-west1-b", "db-custom-32-212992", "ENTERPRISE", "PD_SSD", 9500, 0, 0, false, false), 32, 208, 0, wantProd32},
		{"large-48", instanceLine("us-west1-b", "db-custom-48-319488", "ENTERPRISE", "PD_SSD", 9500, 0, 0, false, false), 48, 312, 0, wantLarge48},
		{"alone-32", instanceLine("us-west1-b", "db-custom-32-212992", "ENTERPRISE", "PD_SSD", 9500, 0, 0, false, true), 32, 208, 0, wantProd32},
		{"n4-48", n4, 48, 384, 0, wantN448},
		{"n4-48-inrow", n4, 48, 384, 0, wantN448},
		{"ep-32-cache", instanceLine("us-west1-b", "db-perf-optimized-N-32", "ENTERPRISE_PLUS", "PD_SSD", 9500, 0, 0, true, false), 32, 256, 1500, wantEP32Cache},
		{"shared-64", instanceLine("us-west1-b", "db-custom-64-425984", "ENTERPRISE", "PD_SSD", 9500, 0, 0, false, false), 64, 416, 0, wantCustom64},
		{"alone-64", instanceLine("us-west1-b", "db-custom-64-425984", "ENTERPRISE", "PD_SSD", 9500, 0, 0, false, false), 64, 416, 0, wantCustom64},
	}
}

// Each of the seven shapes and the alone-64 tier is priced from the stored Catalog answer as a
// regional instance in us-west1 at 730 hours, with the zonal and the committed-use prices beside it
// and the same shape's price in us-central1, on the disk the readings name.
func TestShapePricePricesTheSevenShapesAndTheAlone64TierFromTheCatalog(t *testing.T) {
	for _, c := range specShapes() {
		t.Run(c.name, func(t *testing.T) {
			got, err := shapePriceRun(t, "-instance", priceTestFile(t, "instance.json", c.instance), "-disk-gb", specShapeDiskGB)
			if err != nil {
				t.Fatalf("shape-price: %v", err)
			}
			if got.Region != "us-west1" || got.VCPUs != c.vcpus || got.MemoryGiB != c.memoryGiB || got.DataCacheGiB != c.cacheGiB {
				t.Errorf("shape in %s: %d vCPUs, %v GiB, %v GiB cache; want us-west1, %d, %v, %v", got.Region, got.VCPUs, got.MemoryGiB, got.DataCacheGiB, c.vcpus, c.memoryGiB, c.cacheGiB)
			}
			if got.DiskGiB != 9180 || got.InstanceDiskGiB != 9500 || got.DiskPriced != "-disk-gb" {
				t.Errorf("priced %d GB from %q of the instance's %d; want 9180 from -disk-gb of 9500", got.DiskGiB, got.DiskPriced, got.InstanceDiskGiB)
			}
			if got.Basis.HoursPerMonth != 730 {
				t.Errorf("hours a month %v, want 730", got.Basis.HoursPerMonth)
			}
			checkMonthly(t, c.name, got.MonthlyUSD, c.want)
			if len(got.BesideRegions) != 1 || got.BesideRegions[0].Region != "us-central1" {
				t.Fatalf("beside regions %+v, want us-central1 alone", got.BesideRegions)
			}
			checkMonthly(t, c.name+" in us-central1", got.BesideRegions[0].MonthlyUSD, c.want)
		})
	}
}

// Each SKU the price sums is posted with its id, its description, its unit price and unit, the
// quantity of the shape it bills and what that comes to, and the price names the catalog file and
// the time catalog-fetch read the Catalog, which is the price's date.
func TestShapePricePostsEachSKUItsUnitPriceAndTheDateRead(t *testing.T) {
	catalog := writeCatalogFile(t, readCatalogFixture(t))
	got, err := shapePriceWith(t, catalog, "-instance", priceTestFile(t, "instance.json", specShapes()[3].instance), "-disk-gb", specShapeDiskGB)
	if err != nil {
		t.Fatalf("shape-price: %v", err)
	}
	pages := readCatalogFixture(t)
	type key struct{ component, availability string }
	want := map[key]struct {
		id       string
		usd      float64
		unit     string
		quantity float64
	}{
		{"vcpu", "regional"}: {"7D78-5211-83A3", 0.0826, "h", 48 * 730}, {"vcpu", "zonal"}: {"9D08-083B-47B7", 0.0413, "h", 48 * 730},
		{"memory", "regional"}: {"F992-CFAD-D065", 0.014, "GiBy.h", 384 * 730}, {"memory", "zonal"}: {"49EB-6C64-85FE", 0.007, "GiBy.h", 384 * 730},
		{"disk", "regional"}: {"7C13-DE37-DFED", 0.23, "GiBy.mo", 9180}, {"disk", "zonal"}: {"12F2-4F93-7F2D", 0.115, "GiBy.mo", 9180},
		{"iops", "regional"}: {"9E37-33E5-1EDE", 0.04, "mo", 67000}, {"iops", "zonal"}: {"A4A4-DB06-B181", 0.02, "mo", 67000},
		{"throughput", "regional"}: {"C148-5D22-B790", 0.16, "mo", 1060}, {"throughput", "zonal"}: {"921F-1252-A0F4", 0.08, "mo", 1060},
	}
	if len(got.SKUs) != len(want) {
		t.Errorf("%d SKUs posted, want %d: %+v", len(got.SKUs), len(want), got.SKUs)
	}
	for _, s := range got.SKUs {
		w, ok := want[key{s.Component, s.Availability}]
		if !ok {
			t.Errorf("posted %s %s, which the shape is not billed for", s.Availability, s.Component)
			continue
		}
		sku, _ := pages.sku(w.id)
		if s.SKUID != w.id || sku == nil || s.Description != sku["description"] || !closeTo(s.UnitPriceUSD, w.usd) || s.Unit != w.unit ||
			s.Quantity != w.quantity || !closeTo(s.MonthlyUSD, w.quantity*w.usd) || s.EffectiveTime.IsZero() {
			t.Errorf("%s %s: posted %+v, want SKU %s at %g per %s for %g", s.Availability, s.Component, s, w.id, w.usd, w.unit, w.quantity)
		}
	}
	b := got.Basis
	if !b.ReadAt.Equal(catalogTestFetchedAt) || b.ReadOn != "2026-12-22" {
		t.Errorf("read at %v on %q, want the catalog file's fetched_at %v, on 2026-12-22", b.ReadAt, b.ReadOn, catalogTestFetchedAt)
	}
	if b.Catalog != catalog || b.Service != catalogCloudSQLService || b.API != catalogSKUsURL(catalogBase) || b.SKUsRead != 62 {
		t.Errorf("basis %+v does not name the catalog file, the Catalog's service, the list it read and its 62 SKUs", b)
	}
}

// Beside us-west1's price stands the same shape's price in us-central1, from that region's SKUs;
// an empty -beside-region leaves it out.
func TestShapePriceGivesTheSamePriceInUSCentral1(t *testing.T) {
	for _, c := range []struct {
		shape  specShape
		vcpuID string
	}{
		{specShapes()[0], "1912-86A6-9950"},
		{specShapes()[3], "7546-1C79-A87B"},
		{specShapes()[5], "B5F6-F956-AC3A"},
	} {
		t.Run(c.shape.name, func(t *testing.T) {
			got, err := shapePriceRun(t, "-instance", priceTestFile(t, "instance.json", c.shape.instance), "-disk-gb", specShapeDiskGB)
			if err != nil {
				t.Fatalf("shape-price: %v", err)
			}
			if len(got.BesideRegions) != 1 || got.BesideRegions[0].Region != "us-central1" {
				t.Fatalf("beside regions %+v, want us-central1 alone", got.BesideRegions)
			}
			central := got.BesideRegions[0]
			checkMonthly(t, "us-central1", central.MonthlyUSD, c.shape.want)
			for _, s := range central.SKUs {
				if s.Component == "vcpu" && s.Availability == "regional" && s.SKUID != c.vcpuID {
					t.Errorf("us-central1's regional vCPU priced from %s %q, want %s", s.SKUID, s.Description, c.vcpuID)
				}
			}
		})
	}
	got, err := shapePriceRun(t, "-instance", priceTestFile(t, "instance.json", specShapes()[0].instance), "-beside-region", "")
	if err != nil {
		t.Fatalf("shape-price -beside-region '': %v", err)
	}
	if len(got.BesideRegions) != 0 {
		t.Errorf("an empty -beside-region priced %+v", got.BesideRegions)
	}
}

// A component of the shape that no SKU of the region prices is refused, naming the component, the
// region and the description it looked for; so is a region's.
func TestShapePriceRefusesAComponentNoSKUPrices(t *testing.T) {
	for _, c := range []struct {
		name, drop, instance string
		names                []string
	}{
		{"N4's regional vCPU in us-west1", "7D78-5211-83A3", specShapes()[3].instance, []string{"vcpu", "regional", "us-west1", "Enterprise N4 vCPU"}},
		{"Hyperdisk's zonal IOPS in us-west1", "A4A4-DB06-B181", specShapes()[3].instance, []string{"iops", "zonal", "us-west1", "Hyperdisk Balanced IOPS"}},
		{"Enterprise Plus's data cache in us-central1", "5AE6-95F2-7B2A", specShapes()[5].instance, []string{"data_cache", "regional", "us-central1", "Data Cache Storage"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := shapePriceWith(t, writeCatalogFile(t, readCatalogFixture(t).without(t, c.drop)), "-instance", priceTestFile(t, "instance.json", c.instance))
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

// A shape this price cannot bill is refused by name before the catalog file is read: here a file
// that is not there.
func TestShapePriceRefusesAShapeItCannotBill(t *testing.T) {
	for _, c := range []struct{ name, instance, names string }{
		{"a disk type no SKU description names", describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_HDD", "1000", ""), "PD_HDD"},
		{"a machine type it does not know", describeJSON("db-perf-optimized-C4-8", "ENTERPRISE_PLUS", "ZONAL", "HYPERDISK_BALANCED", "100", ""), "db-perf-optimized-C4-8"},
		{"a tier of another edition than the instance's", describeJSON("db-custom-32-212992", "ENTERPRISE_PLUS", "REGIONAL", "PD_SSD", "1000", ""), "ENTERPRISE_PLUS"},
		{"a data cache on a tier without one", describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", `, "dataCacheConfig": {"dataCacheEnabled": true}`), "data cache"},
		{"no zone", instanceLine("", "db-custom-32-212992", "ENTERPRISE", "PD_SSD", 1000, 0, 0, false, false), "zone"},
		{"a disk size that is no whole number", strings.Replace(instanceLine("us-west1-b", "db-custom-32-212992", "ENTERPRISE", "PD_SSD", 1000, 0, 0, false, false),
			`"dataDiskSizeGb": 1000`, `"dataDiskSizeGb": "a lot"`, 1), "a lot"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := shapePriceWith(t, filepath.Join(t.TempDir(), "no-catalog.json"), "-instance", priceTestFile(t, "instance.json", c.instance))
			if err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price answered %v; want a refusal naming %q", err, c.names)
			}
		})
	}
}

// A catalog file shape-price cannot price from is refused, naming -catalog: none given, none there,
// one that is no catalog-fetch file, another service's, one with no fetched_at and one with no SKU.
func TestShapePriceRefusesACatalogFileItCannotRead(t *testing.T) {
	inst := priceTestFile(t, "instance.json", specShapes()[0].instance)
	edited := func(change func(map[string]any)) string {
		var f map[string]any
		b, err := os.ReadFile(writeCatalogFile(t, readCatalogFixture(t)))
		if err == nil {
			err = json.Unmarshal(b, &f)
		}
		if err != nil {
			t.Fatal(err)
		}
		change(f)
		b, _ = json.Marshal(f)
		return priceTestFile(t, "catalog.json", string(b))
	}
	for _, c := range []struct {
		name, catalog, names string
	}{
		{"none there", filepath.Join(t.TempDir(), "absent.json"), "-catalog"},
		{"not catalog-fetch's", priceTestFile(t, "catalog.json", `[1, 2]`), "-catalog"},
		{"another service", edited(func(f map[string]any) { f["service"] = "6F81-5844-456A" }), "6F81-5844-456A"},
		{"no fetched_at", edited(func(f map[string]any) { delete(f, "fetched_at") }), "fetched_at"},
		{"no SKU", edited(func(f map[string]any) { f["skus"] = []any{} }), "no SKU"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := shapePriceWith(t, c.catalog, "-instance", inst); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price answered %v; want a refusal naming %q", err, c.names)
			}
		})
	}
	if err := shapePriceCommand([]string{"-instance", inst}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "-catalog") {
		t.Errorf("no -catalog answered %v, want a refusal naming -catalog", err)
	}
}

// A catalog file whose regions lack -region or -beside-region is refused, naming the missing
// region, though its SKUs serve both; one whose regions hold every region the price is made in
// prices it.
func TestShapePriceRefusesACatalogWithoutItsRegions(t *testing.T) {
	pages := readCatalogFixture(t)
	inst := priceTestFile(t, "instance.json", specShapes()[0].instance)
	west := writeCatalogFileFor(t, pages, "us-west1")
	central := writeCatalogFileFor(t, pages, "us-central1")
	for _, c := range []struct {
		name, catalog string
		args          []string
		names         string
	}{
		{"us-west1's file beside us-central1", west, nil, "us-central1"},
		{"us-central1's file in us-west1", central, nil, "us-west1"},
		{"us-central1's file in us-west1 alone", central, []string{"-beside-region", ""}, "us-west1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := shapePriceWith(t, c.catalog, append([]string{"-instance", inst}, c.args...)...); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price answered %v; want a refusal naming %q", err, c.names)
			}
		})
	}
	for _, c := range []struct {
		catalog string
		args    []string
	}{
		{west, []string{"-beside-region", ""}},
		{central, []string{"-region", "us-central1", "-beside-region", ""}},
	} {
		if got, err := shapePriceWith(t, c.catalog, append([]string{"-instance", inst, "-disk-gb", specShapeDiskGB}, c.args...)...); err != nil || !closeTo(got.MonthlyUSD.Regional.Total, wantProd32.Regional.Total) {
			t.Errorf("shape-price %v on a file of its region answered %v, regional %v; want %v", c.args, err, got.MonthlyUSD.Regional.Total, wantProd32.Regional.Total)
		}
	}
}

// A shape is priced in the region the price names, whichever region its instance ran in.
func TestShapePricePricesTheShapeInTheRegionItNames(t *testing.T) {
	inst := instanceLine("us-central1-a", "db-custom-N4-48-393216", "ENTERPRISE", "HYPERDISK_BALANCED", 9500, 70000, 1200, false, false)
	got, err := shapePriceRun(t, "-instance", priceTestFile(t, "instance.json", inst), "-disk-gb", specShapeDiskGB, "-region", "us-central1", "-beside-region", "us-west1")
	if err != nil {
		t.Fatalf("shape-price: %v", err)
	}
	if got.Region != "us-central1" || len(got.BesideRegions) != 1 || got.BesideRegions[0].Region != "us-west1" {
		t.Fatalf("priced in %s beside %+v, want us-central1 beside us-west1", got.Region, got.BesideRegions)
	}
	checkMonthly(t, "us-central1", got.MonthlyUSD, wantN448)
	for _, s := range got.SKUs {
		if s.Component == "vcpu" && s.Availability == "regional" && s.SKUID != "7546-1C79-A87B" {
			t.Errorf("priced us-central1's vCPU from %s", s.SKUID)
		}
	}
	if _, err := shapePriceRun(t, "-instance", priceTestFile(t, "instance.json", inst), "-region", "us-west1", "-beside-region", "us-west1"); err == nil || !strings.Contains(err.Error(), "-beside-region") {
		t.Errorf("the same region twice answered %v, want a refusal naming -beside-region", err)
	}
}

// With -peak-iops and -peak-mibps the price of the Hyperdisk provisioning a measured peak needs
// stands beside the shape's own, which stays the provisioning it ran with. Worked by hand on n4-48:
// a peak of 41,234.5 IOPS and 812.2 MiB/s needs 41,235 and 813, so (41235 − 3000) × 0.04 +
// (813 − 140) × 0.16 = 1529.4 + 107.68 regional and 764.7 + 53.84 zonal beside its compute, memory
// and 9180 GB; a peak under the baseline needs the baseline, which bills nothing.
func TestShapePricePricesTheProvisioningAPeakNeeds(t *testing.T) {
	n4 := priceTestFile(t, "instance.json", specShapes()[3].instance)
	got, err := shapePriceRun(t, "-instance", n4, "-disk-gb", specShapeDiskGB, "-peak-iops", "41234.5", "-peak-mibps", "812.2")
	if err != nil {
		t.Fatalf("shape-price: %v", err)
	}
	checkMonthly(t, "the shape's own", got.MonthlyUSD, wantN448)
	p := got.Peak
	if p == nil || p.PeakIOPS != 41234.5 || p.PeakThroughputMiBps != 812.2 || p.ProvisionedIOPS != 41235 || p.ProvisionedThroughputMiBps != 813 {
		t.Fatalf("peak %+v, want 41234.5 IOPS and 812.2 MiB/s needing 41235 and 813", p)
	}
	if !sameBreakdown(p.MonthlyUSD.Regional, shapePriceBreakdown{Compute: 2894.304, Memory: 3924.48, Storage: 2111.4, IOPSThroughput: 1637.08, Total: 10567.264}) ||
		!sameBreakdown(p.MonthlyUSD.Zonal, shapePriceBreakdown{Compute: 1447.152, Memory: 1962.24, Storage: 1055.7, IOPSThroughput: 818.54, Total: 5283.632}) {
		t.Errorf("peak's price %+v", p.MonthlyUSD)
	}
	low, err := shapePriceRun(t, "-instance", n4, "-disk-gb", specShapeDiskGB, "-peak-iops", "2100", "-peak-mibps", "90")
	if err != nil {
		t.Fatalf("shape-price: %v", err)
	}
	if low.Peak == nil || low.Peak.ProvisionedIOPS != 3000 || low.Peak.ProvisionedThroughputMiBps != 140 || low.Peak.MonthlyUSD.Regional.IOPSThroughput != 0 {
		t.Errorf("a peak under the baseline: %+v, want the baseline's 3000 IOPS and 140 MiB/s, billing nothing", low.Peak)
	}
	for _, c := range []struct {
		name     string
		instance string
		args     []string
		names    string
	}{
		{"a disk with no provisioning", specShapes()[0].instance, []string{"-peak-iops", "41234", "-peak-mibps", "812"}, "HYPERDISK_BALANCED"},
		{"IOPS with no throughput", specShapes()[3].instance, []string{"-peak-iops", "41234"}, "-peak-mibps"},
		{"throughput with no IOPS", specShapes()[3].instance, []string{"-peak-mibps", "812"}, "-peak-iops"},
		{"a peak of none", specShapes()[3].instance, []string{"-peak-iops", "0", "-peak-mibps", "812"}, "-peak-iops"},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"-instance", priceTestFile(t, "instance.json", c.instance)}, c.args...)
			if _, err := shapePriceRun(t, args...); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price %v answered %v; want a refusal naming %q", c.args, err, c.names)
			}
		})
	}
}

// With -disk-gb the disk line prices that many GB of the instance's disk type in place of its own
// disk, and Hyperdisk's IOPS and throughput stay the instance's provisioning; the output names both
// sizes and which it priced. Worked by hand: 1000 × 0.34 and 2500 × 0.34 beside production's tier's
// compute and memory.
func TestShapePricePricesTheDiskTheReadingsCallFor(t *testing.T) {
	prod := describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", "")
	for _, c := range []struct {
		name               string
		flags              []string
		priced             int64
		source             string
		regional, zonalTot float64
	}{
		{"at its own disk", nil, 1000, "instance", 1929.536 + 2125.76 + 340, 964.768 + 1062.88 + 170},
		{"at 2500 GB", []string{"-disk-gb", "2500"}, 2500, "-disk-gb", 1929.536 + 2125.76 + 850, 964.768 + 1062.88 + 425},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := shapePriceRun(t, append([]string{"-instance", priceTestFile(t, "instance.json", prod)}, c.flags...)...)
			if err != nil {
				t.Fatalf("shape-price: %v", err)
			}
			if got.InstanceDiskGiB != 1000 || got.DiskGiB != c.priced || got.DiskPriced != c.source {
				t.Errorf("instance disk %d GB, priced %d GB from %q; want 1000, %d from %q", got.InstanceDiskGiB, got.DiskGiB, got.DiskPriced, c.priced, c.source)
			}
			if !closeTo(got.MonthlyUSD.Regional.Total, c.regional) || !closeTo(got.MonthlyUSD.Zonal.Total, c.zonalTot) {
				t.Errorf("totals %v regional and %v zonal, want %v and %v", got.MonthlyUSD.Regional.Total, got.MonthlyUSD.Zonal.Total, c.regional, c.zonalTot)
			}
		})
	}
	for _, c := range []struct {
		name  string
		args  []string
		names string
	}{
		{"a disk under Cloud SQL's least", []string{"-instance", priceTestFile(t, "instance.json", prod), "-disk-gb", "5"}, "-disk-gb"},
		{"-disk-gb beside -cpu-target", []string{"-cpu-target", "3.1", "-storage-gb", "100", "-disk-gb", "200"}, "-disk-gb"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := shapePriceRun(t, c.args...); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price %v answered %v; want a refusal naming %q", c.args, err, c.names)
			}
		})
	}
}

// The scratch tool's instance line prices as describe's form of the same instance does, its whole
// numbers read as numbers or strings.
func TestShapePriceReadsTheScratchToolsInstanceLineAsDescribe(t *testing.T) {
	for _, c := range []struct {
		name, instance string
		want           shapeMonthlyUSD
	}{
		{"describe, N2-32 with its data cache",
			describeJSON("db-perf-optimized-N-32", "ENTERPRISE_PLUS", "ZONAL", "PD_SSD", "9180", `, "dataCacheConfig": {"dataCacheEnabled": true}`), wantEP32Cache},
		{"instance line, N2-32 with its data cache",
			instanceLine("us-west1-b", "db-perf-optimized-N-32", "ENTERPRISE_PLUS", "PD_SSD", 9180, 0, 0, true, false), wantEP32Cache},
		{"describe, N4-48 on Hyperdisk above its baseline",
			describeJSON("db-custom-N4-48-393216", "ENTERPRISE", "ZONAL", "HYPERDISK_BALANCED", "9180", `, "dataDiskProvisionedIops": "70000", "dataDiskProvisionedThroughput": "1200"`), wantN448},
		{"instance line with strings, N4-48 on Hyperdisk above its baseline",
			instanceLine("us-west1-c", "db-custom-N4-48-393216", "ENTERPRISE", "HYPERDISK_BALANCED", 9180, 70000, 1200, false, true), wantN448},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := shapePriceRun(t, "-instance", priceTestFile(t, "instance.json", c.instance))
			if err != nil {
				t.Fatalf("shape-price: %v", err)
			}
			if got.Instance != "example-scratch-a" || got.DiskPriced != "instance" {
				t.Errorf("instance %q priced from %q, want example-scratch-a from its own disk", got.Instance, got.DiskPriced)
			}
			checkMonthly(t, c.name, got.MonthlyUSD, c.want)
		})
	}
}

// Sized from a CPU target, shape-price takes the fewest vCPUs a db-custom tier takes (1, or an even
// count up to 96) whose 65% covers the target, production's 6.5 GiB a vCPU (db-custom-32-212992,
// 6656 MiB) and PD-SSD of -storage-gb, priced as an instance of that tier is. Each want is worked by
// hand: 3.1 / 0.65 = 4.77, so 6 vCPUs and 39 GiB, regional 6 × 0.0826 × 730 + 39 × 0.014 × 730 +
// 100 × 0.34, zonal at 0.0413, 0.007 and 0.17; 0.5 / 0.65 = 0.77, so 1 vCPU and 6.5 GiB;
// 0.66 / 0.65 = 1.02, so 2 vCPUs; 62.4 / 0.65 = 96 exactly.
func TestShapePriceSizesATierFromACPUTarget(t *testing.T) {
	for _, c := range []struct {
		target, storage string
		tier            string
		vcpus           int
		memoryGiB       float64
		zonal, regional shapePriceBreakdown
	}{
		{"3.1", "100", "db-custom-6-39936", 6, 39,
			shapePriceBreakdown{Compute: 180.894, Memory: 199.29, Storage: 17, Total: 397.184},
			shapePriceBreakdown{Compute: 361.788, Memory: 398.58, Storage: 34, Total: 794.368}},
		{"0.5", "10", "db-custom-1-6656", 1, 6.5,
			shapePriceBreakdown{Compute: 30.149, Memory: 33.215, Storage: 1.7, Total: 65.064},
			shapePriceBreakdown{Compute: 60.298, Memory: 66.43, Storage: 3.4, Total: 130.128}},
		{"0.66", "10", "db-custom-2-13312", 2, 13,
			shapePriceBreakdown{Compute: 60.298, Memory: 66.43, Storage: 1.7, Total: 128.428},
			shapePriceBreakdown{Compute: 120.596, Memory: 132.86, Storage: 3.4, Total: 256.856}},
		{"62.4", "100", "db-custom-96-638976", 96, 624,
			shapePriceBreakdown{Compute: 2894.304, Memory: 3188.64, Storage: 17, Total: 6099.944},
			shapePriceBreakdown{Compute: 5788.608, Memory: 6377.28, Storage: 34, Total: 12199.888}},
	} {
		t.Run(c.target, func(t *testing.T) {
			got, err := shapePriceRun(t, "-cpu-target", c.target, "-storage-gb", c.storage, "-name", "broker")
			if err != nil {
				t.Fatalf("shape-price -cpu-target %s: %v", c.target, err)
			}
			if got.Tier != c.tier || got.VCPUs != c.vcpus || got.MemoryGiB != c.memoryGiB || got.DiskType != "PD_SSD" || got.Instance != "broker" {
				t.Errorf("sized %s (%d vCPU, %v GiB, %s) named %q; want %s (%d, %v, PD_SSD) named broker",
					got.Tier, got.VCPUs, got.MemoryGiB, got.DiskType, got.Instance, c.tier, c.vcpus, c.memoryGiB)
			}
			if fmt.Sprint(got.DiskGiB) != c.storage || got.DiskPriced != "-storage-gb" {
				t.Errorf("priced %d GB from %q, want %s GB from -storage-gb", got.DiskGiB, got.DiskPriced, c.storage)
			}
			s := got.Sizing
			if s == nil || fmt.Sprint(s.CPUTarget) != c.target || s.Utilization != 0.65 || s.VCPUs != c.vcpus || s.MemoryGiB != c.memoryGiB || s.Rule == "" {
				t.Errorf("sizing %+v, want the target %s at 0.65 giving %d vCPUs and %v GiB with its rule", s, c.target, c.vcpus, c.memoryGiB)
			}
			if !sameBreakdown(got.MonthlyUSD.Zonal, c.zonal) || !sameBreakdown(got.MonthlyUSD.Regional, c.regional) {
				t.Errorf("zonal %+v and regional %+v, want %+v and %+v", got.MonthlyUSD.Zonal, got.MonthlyUSD.Regional, c.zonal, c.regional)
			}
		})
	}
}

func neighbourTierTestProfile() string {
	const gib = 1 << 30
	return fmt.Sprintf(`{"hour": "2026-11-30T22:00:00Z", "multiple": 10, "databases": [
  {"name": "broker", "group": "broker", "relations": [{"name": "secrets", "kind": "table", "bytes": %d}, {"name": "secrets_pkey", "kind": "index", "bytes": %d}]},
  {"name": "legion", "group": "daemons", "relations": [{"name": "events", "kind": "table", "bytes": %d}]},
  {"name": "ledger", "group": "daemons", "relations": []}]}`, 250*gib, 50*gib, 400*gib+1<<20)
}

const neighbourDecidedTier = `{"tier": "db-custom-48-319488", "vcpus": 48, "memory_mib": 319488,
  "why": "32 vCPUs are the fewest that hold the target; the load alone measured on 32 vCPUs, which miss; on 48, which hold: db-custom-48-319488",
  "target_p95_s_per_s": 20, "target_peak_s_per_s": 26, "target_vcpus": 32}`

func neighbourTierFiles(t *testing.T, tier, profile string) (tierPath, profilePath string) {
	t.Helper()
	sum := sha256.Sum256([]byte(profile))
	return priceTestFile(t, "neighbour-cpu.json", fmt.Sprintf(`{"profile_sha256": %q, "vcpus": 48, "meets": true, "tier": %s,
  "own_work_tier": {"tier": "db-custom-32-212992", "vcpus": 32, "memory_mib": 212992, "why": "the own work target", "target_p95_s_per_s": 9, "target_peak_s_per_s": 12}}`,
			hex.EncodeToString(sum[:]), tier)),
		priceTestFile(t, "neighbour-profile.json", profile)
}

// The neighbours' own instance is the tier the calibration's neighbour-cpu.json posts, not its
// own work tier, on PD-SSD of the profile's databases' total size plus 30%: 700 GiB and 1 MiB give
// 910.0013, so 911 GB. Worked by hand for db-custom-48-319488: 48 × 0.0826 × 730 + 312 × 0.014 ×
// 730 + 911 × 0.34 regional, and 48 × 0.0413 × 730 + 312 × 0.007 × 730 + 911 × 0.17 zonal.
func TestShapePricePricesTheNeighboursTier(t *testing.T) {
	tierPath, profilePath := neighbourTierFiles(t, neighbourDecidedTier, neighbourTierTestProfile())
	got, err := shapePriceRun(t, "-neighbour-tier", tierPath, "-neighbour-profile", profilePath)
	if err != nil {
		t.Fatalf("shape-price: %v", err)
	}
	if got.Instance != "neighbours" || got.Tier != "db-custom-48-319488" || got.Edition != "ENTERPRISE" || got.DiskType != "PD_SSD" ||
		got.DiskGiB != 911 || got.DiskPriced != "-neighbour-profile" || got.Sizing != nil {
		t.Errorf("priced %q as %s %s on %s %d GB from %q, sizing %+v; want neighbours as db-custom-48-319488 ENTERPRISE on PD_SSD 911 GB from -neighbour-profile",
			got.Instance, got.Tier, got.Edition, got.DiskType, got.DiskGiB, got.DiskPriced, got.Sizing)
	}
	gzipped, err := keepGzipped(profilePath, filepath.Join(t.TempDir(), "profile.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if kept, err := shapePriceRun(t, "-neighbour-tier", tierPath, "-neighbour-profile", gzipped); err != nil || kept.DiskGiB != got.DiskGiB {
		t.Errorf("the profile gzipped, as the campaign keeps it, is priced on %d GB with %v; want the plain one's %d GB", kept.DiskGiB, err, got.DiskGiB)
	}
	tierBytes, _ := os.ReadFile(tierPath)
	tierSum := sha256.Sum256(tierBytes)
	profileSum := sha256.Sum256([]byte(neighbourTierTestProfile()))
	n := got.NeighbourTier
	if n == nil || n.File != tierPath || n.SHA256 != hex.EncodeToString(tierSum[:]) || n.Tier != "db-custom-48-319488" || n.VCPUs != 48 || n.MemoryMiB != 319488 ||
		n.Why == "" || n.Profile != profilePath || n.ProfileSHA256 != hex.EncodeToString(profileSum[:]) || n.DatabasesBytes != 700<<30+1<<20 ||
		len(n.Unsized) != 1 || n.Unsized[0] != "ledger" || n.StorageGB != 911 || n.StorageRule == "" {
		t.Errorf("neighbour_tier %+v; want the file, its sha256, its tier, the profile and its sha256, 700 GiB and 1 MiB with ledger unsized, and 911 GB", n)
	}
	checkMonthly(t, "neighbours", got.MonthlyUSD, shapeMonthlyUSD{
		Regional:    shapePriceBreakdown{Compute: 2894.304, Memory: 3188.64, Storage: 309.74, Total: 6392.684},
		Zonal:       shapePriceBreakdown{Compute: 1447.152, Memory: 1594.32, Storage: 154.87, Total: 3196.342},
		Committed1Y: shapePriceBreakdown{Compute: 2170.728, Memory: 2391.48, Storage: 309.74, Total: 4871.948},
		Committed3Y: shapePriceBreakdown{Compute: 1389.26592, Memory: 1530.5472, Storage: 309.74, Total: 3229.55312},
	})
	named, err := shapePriceRun(t, "-neighbour-tier", tierPath, "-neighbour-profile", profilePath, "-name", "neighbours-of-alone-32")
	if err != nil || named.Instance != "neighbours-of-alone-32" {
		t.Errorf("-name priced %q (%v), want neighbours-of-alone-32", named.Instance, err)
	}
}

// A calibration whose load missed its limit in the highest minute alone is priced where a ruling reaches that
// minute, and the output names the miss and who allowed it. A ruling reaches no other miss.
func TestShapePriceTakesARulingOnTheHighestMinuteAlone(t *testing.T) {
	tierPath, profilePath := neighbourTierFiles(t, neighbourDecidedTier, neighbourTierTestProfile())
	b, err := os.ReadFile(tierPath)
	if err != nil {
		t.Fatal(err)
	}
	const highest, blocks = "the highest minute (minute 46) is 1.127 of its target", "ledger: 130 blocks a call"
	calibration := func(hour, p95 bool, peak float64, misses ...string) string {
		var f map[string]any
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		f["meets"], f["misses"] = len(misses) == 0, misses
		f["load"] = map[string]any{"cpu_hour_within": hour, "cpu_p95_within": p95, "cpu_peak_within": len(misses) == 0, "cpu_peak_of_target": peak}
		out, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		return priceTestFile(t, "calibration.json", string(out))
	}
	const ruling = "1.13,dispatch://EX-1/comment/1"
	for _, c := range []struct {
		name, tier, ruling, refusal string
	}{
		{"the ruling reaches it", calibration(true, true, 1.127, highest), ruling, ""},
		{"no ruling", calibration(true, true, 1.127, highest), "", "missed a limit"},
		{"past the ruling's value", calibration(true, true, 1.131, highest), ruling, "missed a limit"},
		{"below its target", calibration(true, true, 0.99, highest), ruling, "missed a limit"},
		{"the hour missed too", calibration(false, true, 1.127, "the hour is 1.11", highest), ruling, "the hour is 1.11"},
		{"the p95 minute missed alone", calibration(true, false, 1.127, "the p95 minute is 1.11"), ruling, "missed a limit"},
		{"blocks missed too", calibration(true, true, 1.127, highest, blocks), ruling, blocks},
		{"every limit met", calibration(true, true, 1.05), ruling, "nothing to allow"},
		{"no reference", calibration(true, true, 1.127, highest), "1.13", "VALUE,REFERENCE"},
	} {
		args := []string{"-neighbour-tier", c.tier, "-neighbour-profile", profilePath}
		if c.ruling != "" {
			args = append(args, "-neighbour-tier-ruling", c.ruling)
		}
		got, err := shapePriceRun(t, args...)
		if c.refusal != "" {
			if err == nil || !strings.Contains(err.Error(), c.refusal) {
				t.Errorf("%s: the error is %v, want a refusal that says %q", c.name, err, c.refusal)
			}
			continue
		}
		if err != nil || got.NeighbourTier == nil || got.NeighbourTier.Ruled != highest+": allowed up to 1.13 by dispatch://EX-1/comment/1" {
			t.Errorf("%s: priced %+v (%v), want the miss with the ruling that allows it", c.name, got.NeighbourTier, err)
		}
	}
}

// A neighbour-cpu.json that posts no tier or no tier yet, or a tier that is no Enterprise db-custom
// tier of the vCPUs and memory it posts, a profile other than the one it names, a profile with no
// database size, and a mix of -neighbour-tier with the flags of another mode are refused by name.
func TestShapePriceRefusesANeighboursTierItCannotPrice(t *testing.T) {
	profile := neighbourTierTestProfile()
	tierOf := func(tier string) []string {
		tierPath, profilePath := neighbourTierFiles(t, tier, profile)
		return []string{"-neighbour-tier", tierPath, "-neighbour-profile", profilePath}
	}
	decided := tierOf(neighbourDecidedTier)
	noSizes := tierOf(neighbourDecidedTier)
	noSizes[1], noSizes[3] = neighbourTierFiles(t, neighbourDecidedTier, `{"multiple": 10, "databases": [{"name": "ledger", "relations": []}]}`)
	instance := priceTestFile(t, "instance.json", specShapes()[0].instance)
	met, err := os.ReadFile(decided[1])
	if err != nil {
		t.Fatal(err)
	}
	missed := []string{"-neighbour-tier", priceTestFile(t, "missed.json", strings.Replace(string(met), `"meets": true`, `"meets": false`, 1)), "-neighbour-profile", decided[3]}
	for _, c := range []struct {
		name  string
		args  []string
		names []string
	}{
		{"no tier", tierOf(`null`), []string{"posts no tier"}},
		{"a calibration that missed", missed, []string{"missed a limit"}},
		{"no tier yet", tierOf(`{"why": "no run of the load alone on 48 vCPUs measured it yet: run it there", "next_run_vcpus": 48, "target_p95_s_per_s": 20, "target_peak_s_per_s": 26}`),
			[]string{"no tier yet", "run it there"}},
		{"a tier of other vCPUs", tierOf(`{"tier": "db-custom-48-319488", "vcpus": 64, "memory_mib": 319488, "why": "w"}`), []string{"db-custom-48-319488", "64"}},
		{"an N4 tier", tierOf(`{"tier": "db-custom-N4-48-393216", "vcpus": 48, "memory_mib": 393216, "why": "w"}`), []string{"db-custom-N4-48-393216"}},
		{"another profile", []string{"-neighbour-tier", decided[1], "-neighbour-profile", priceTestFile(t, "other.json", profile+"\n")}, []string{"-neighbour-profile", "is of profile"}},
		{"a profile with no size", noSizes, []string{"no database size"}},
		{"a tier with no profile", decided[:2], []string{"-neighbour-profile"}},
		{"a profile with no tier", decided[2:], []string{"-neighbour-tier"}},
		{"a tier beside -storage-gb", append(slices.Clone(decided), "-storage-gb", "100"), []string{"-storage-gb"}},
		{"a tier beside -cpu-target", append(slices.Clone(decided), "-cpu-target", "3.1"), []string{"-cpu-target", "-neighbour-tier"}},
		{"a tier beside -instance", append(slices.Clone(decided), "-instance", instance), []string{"-instance"}},
		{"a tier beside -disk-gb", append(slices.Clone(decided), "-disk-gb", "100"), []string{"-disk-gb"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := shapePriceRun(t, c.args...)
			if err == nil {
				t.Fatalf("shape-price %v priced, want a refusal", c.args)
			}
			for _, want := range c.names {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not name %q", err, want)
				}
			}
		})
	}
}

// A target past the most a db-custom tier takes is refused, naming that most, and so is a mix of
// the two modes or a sizing missing its storage.
func TestShapePriceRefusesASizingItCannotMake(t *testing.T) {
	instance := priceTestFile(t, "instance.json", describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", ""))
	for _, c := range []struct {
		name  string
		args  []string
		names string
	}{
		{"a target past 96 vCPUs at 65%", []string{"-cpu-target", "62.5", "-storage-gb", "100"}, "96"},
		{"-instance beside -cpu-target", []string{"-instance", instance, "-cpu-target", "3.1", "-storage-gb", "100"}, "-cpu-target"},
		{"a sizing with no storage", []string{"-cpu-target", "3.1"}, "-storage-gb"},
		{"a target of none", []string{"-cpu-target", "0", "-storage-gb", "100"}, "-cpu-target"},
		{"storage with no target", []string{"-instance", instance, "-storage-gb", "100"}, "-storage-gb"},
		{"nothing to price", []string{}, "-instance"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := shapePriceRun(t, c.args...); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price %v answered %v; want a refusal naming %q", c.args, err, c.names)
			}
		})
	}
}
