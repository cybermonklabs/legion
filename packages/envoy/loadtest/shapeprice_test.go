package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// describeJSON is an instance as `gcloud sql instances describe --format=json` writes it, with
// the settings a price reads and the neighbours it ignores.
func describeJSON(tier, edition, availability, diskType, diskGB string, extra string) string {
	return fmt.Sprintf(`{
  "kind": "sql#instance",
  "name": "dispatch-scratch-a",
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

// priceInstance runs shape-price on describe with the rates file rates, or the embedded one where
// rates is "", and any further flags.
func priceInstance(t *testing.T, describe, rates string, flags ...string) (shapePriceOut, error) {
	t.Helper()
	dir := t.TempDir()
	instance := filepath.Join(dir, "instance.json")
	if err := os.WriteFile(instance, []byte(describe), 0o644); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"-instance", instance}, flags...)
	if rates != "" {
		args = append(args, "-rates", rates)
	}
	return shapePriceRun(t, args...)
}

// shapePriceRun runs shape-price with args and an -out of its own, and decodes what it wrote.
func shapePriceRun(t *testing.T, args ...string) (shapePriceOut, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "price.json")
	var stderr bytes.Buffer
	if err := shapePriceCommand(append(args, "-out", out), &bytes.Buffer{}, &stderr); err != nil {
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

func closeTo(a, b float64) bool { return math.Abs(a-b) < 0.006 }

// The us-west1 figures are the page's: Enterprise $0.0413 and HA $0.0826 a vCPU hour, $0.007 and
// $0.014 a GiB hour; Enterprise Plus N2 $0.0537 and $0.1074, $0.0091 and $0.0182, its data cache
// $0.16 and $0.32 a GiB month; PD-SSD $0.17 and $0.34 a GiB month; Hyperdisk Balanced $0.115 and
// $0.23 a GiB month, $0.02 and $0.04 an IOPS month and $0.08 and $0.16 an MBps month above 3,000
// IOPS and 140 MBps; 730 hours a month. Each want below is worked from those by hand.
func TestShapePriceWorksEachShapesMonthlyPriceZonalAndRegional(t *testing.T) {
	for _, c := range []struct {
		name               string
		describe           string
		zonal, regional    shapePriceBreakdown
		vcpus              int
		memoryGiB, cacheGB float64
	}{
		{
			// 32 × 0.0826 × 730, 208 × 0.014 × 730, 1000 × 0.34; zonal 32 × 0.0413 × 730,
			// 208 × 0.007 × 730, 1000 × 0.17.
			name:     "production's tier, Enterprise on PD-SSD",
			describe: describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", ""),
			regional: shapePriceBreakdown{Compute: 1929.536, Memory: 2125.76, Storage: 340, Total: 4395.296},
			zonal:    shapePriceBreakdown{Compute: 964.768, Memory: 1062.88, Storage: 170, Total: 2197.648},
			vcpus:    32, memoryGiB: 208,
		},
		{
			// 32 × 0.1074 × 730, 256 × 0.0182 × 730, 1000 × 0.34, 1500 × 0.32; zonal
			// 32 × 0.0537 × 730, 256 × 0.0091 × 730, 1000 × 0.17, 1500 × 0.16.
			name: "Enterprise Plus N2-32 with its data cache",
			describe: describeJSON("db-perf-optimized-N-32", "ENTERPRISE_PLUS", "ZONAL", "PD_SSD", "1000",
				`, "dataCacheConfig": {"dataCacheEnabled": true}`),
			regional: shapePriceBreakdown{Compute: 2508.864, Memory: 3401.216, Storage: 340, DataCache: 480, Total: 6730.08},
			zonal:    shapePriceBreakdown{Compute: 1254.432, Memory: 1700.608, Storage: 170, DataCache: 240, Total: 3365.04},
			vcpus:    32, memoryGiB: 256, cacheGB: 1500,
		},
		{
			name: "Enterprise Plus N2-32 with its data cache off",
			describe: describeJSON("db-perf-optimized-N-32", "ENTERPRISE_PLUS", "ZONAL", "PD_SSD", "1000",
				`, "dataCacheConfig": {"dataCacheEnabled": false}`),
			regional: shapePriceBreakdown{Compute: 2508.864, Memory: 3401.216, Storage: 340, Total: 6250.08},
			zonal:    shapePriceBreakdown{Compute: 1254.432, Memory: 1700.608, Storage: 170, Total: 3125.04},
			vcpus:    32, memoryGiB: 256,
		},
		{
			// 48 × 0.0413 × 730, 384 × 0.007 × 730, 2000 × 0.115, (10000 − 3000) × 0.02 +
			// (400 − 140) × 0.08; regional 48 × 0.0826 × 730, 384 × 0.014 × 730, 2000 × 0.23,
			// 7000 × 0.04 + 260 × 0.16.
			name: "Enterprise N4-48 on Hyperdisk Balanced above its baseline",
			describe: describeJSON("db-custom-N4-48-393216", "ENTERPRISE", "ZONAL", "HYPERDISK_BALANCED", "2000",
				`, "dataDiskProvisionedIops": "10000", "dataDiskProvisionedThroughput": "400"`),
			regional: shapePriceBreakdown{Compute: 2894.304, Memory: 3924.48, Storage: 460, IOPSThroughput: 321.6, Total: 7600.384},
			zonal:    shapePriceBreakdown{Compute: 1447.152, Memory: 1962.24, Storage: 230, IOPSThroughput: 160.8, Total: 3800.192},
			vcpus:    48, memoryGiB: 384,
		},
		{
			name: "Hyperdisk Balanced at its baseline bills no IOPS or throughput",
			describe: describeJSON("db-custom-N4-48-393216", "ENTERPRISE", "ZONAL", "HYPERDISK_BALANCED", "2000",
				`, "dataDiskProvisionedIops": "3000", "dataDiskProvisionedThroughput": "140"`),
			regional: shapePriceBreakdown{Compute: 2894.304, Memory: 3924.48, Storage: 460, Total: 7278.784},
			zonal:    shapePriceBreakdown{Compute: 1447.152, Memory: 1962.24, Storage: 230, Total: 3639.392},
			vcpus:    48, memoryGiB: 384,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := priceInstance(t, c.describe, "")
			if err != nil {
				t.Fatalf("shape-price: %v", err)
			}
			if got.VCPUs != c.vcpus || got.MemoryGiB != c.memoryGiB || got.DataCacheGiB != c.cacheGB {
				t.Errorf("shape: %d vCPUs, %v GiB, %v GiB cache; want %d, %v, %v", got.VCPUs, got.MemoryGiB, got.DataCacheGiB, c.vcpus, c.memoryGiB, c.cacheGB)
			}
			for _, side := range []struct {
				name      string
				got, want shapePriceBreakdown
			}{{"zonal", got.MonthlyUSD.Zonal, c.zonal}, {"regional", got.MonthlyUSD.Regional, c.regional}} {
				g, w := side.got, side.want
				if !closeTo(g.Compute, w.Compute) || !closeTo(g.Memory, w.Memory) || !closeTo(g.Storage, w.Storage) ||
					!closeTo(g.IOPSThroughput, w.IOPSThroughput) || !closeTo(g.DataCache, w.DataCache) || !closeTo(g.Total, w.Total) {
					t.Errorf("%s: got %+v, want %+v", side.name, g, w)
				}
			}
			if got.Basis.Region != "us-west1" || got.Basis.ReadOn != "2026-12-22" || got.Basis.RatesFile != shapePriceDefaultRatesName+" (embedded)" {
				t.Errorf("basis %+v does not name the rates file, its date and region", got.Basis)
			}
		})
	}
}

// With -disk-gb the storage line prices that many GB of the instance's disk type in place of its own
// disk, and Hyperdisk's IOPS and throughput stay the instance's provisioning; the output names both
// sizes and which it priced. Worked by hand: 2500 × 0.17 and × 0.34 beside production's tier's
// compute and memory; 3000 × 0.115 and × 0.23 beside the N4-48's, its IOPS and throughput as before.
func TestShapePricePricesTheDiskTheReadingsCallFor(t *testing.T) {
	for _, c := range []struct {
		name, describe     string
		flags              []string
		instanceGB, priced int64
		source             string
		zonal, regional    shapePriceBreakdown
	}{
		{"production's tier at its own disk", describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", ""),
			nil, 1000, 1000, "instance",
			shapePriceBreakdown{Compute: 964.768, Memory: 1062.88, Storage: 170, Total: 2197.648},
			shapePriceBreakdown{Compute: 1929.536, Memory: 2125.76, Storage: 340, Total: 4395.296}},
		{"production's tier at 2500 GB", describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", ""),
			[]string{"-disk-gb", "2500"}, 1000, 2500, "-disk-gb",
			shapePriceBreakdown{Compute: 964.768, Memory: 1062.88, Storage: 425, Total: 2452.648},
			shapePriceBreakdown{Compute: 1929.536, Memory: 2125.76, Storage: 850, Total: 4905.296}},
		{"N4-48 on Hyperdisk at 3000 GB", describeJSON("db-custom-N4-48-393216", "ENTERPRISE", "ZONAL", "HYPERDISK_BALANCED", "2000",
			`, "dataDiskProvisionedIops": "10000", "dataDiskProvisionedThroughput": "400"`),
			[]string{"-disk-gb", "3000"}, 2000, 3000, "-disk-gb",
			shapePriceBreakdown{Compute: 1447.152, Memory: 1962.24, Storage: 345, IOPSThroughput: 160.8, Total: 3915.192},
			shapePriceBreakdown{Compute: 2894.304, Memory: 3924.48, Storage: 690, IOPSThroughput: 321.6, Total: 7830.384}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := priceInstance(t, c.describe, "", c.flags...)
			if err != nil {
				t.Fatalf("shape-price: %v", err)
			}
			if got.InstanceDiskGiB != c.instanceGB || got.DiskGiB != c.priced || got.DiskPriced != c.source {
				t.Errorf("instance disk %d GB, priced %d GB from %q; want %d, %d from %q", got.InstanceDiskGiB, got.DiskGiB, got.DiskPriced, c.instanceGB, c.priced, c.source)
			}
			for _, side := range []struct {
				name      string
				got, want shapePriceBreakdown
			}{{"zonal", got.MonthlyUSD.Zonal, c.zonal}, {"regional", got.MonthlyUSD.Regional, c.regional}} {
				g, w := side.got, side.want
				if !closeTo(g.Compute, w.Compute) || !closeTo(g.Memory, w.Memory) || !closeTo(g.Storage, w.Storage) ||
					!closeTo(g.IOPSThroughput, w.IOPSThroughput) || !closeTo(g.DataCache, w.DataCache) || !closeTo(g.Total, w.Total) {
					t.Errorf("%s: got %+v, want %+v", side.name, g, w)
				}
			}
		})
	}
	for _, c := range []struct {
		name  string
		args  []string
		names string
	}{
		{"a disk under Cloud SQL's least", []string{"-disk-gb", "5"}, "-disk-gb"},
		{"-disk-gb beside -cpu-target", []string{"-cpu-target", "3.1", "-storage-gb", "100", "-disk-gb", "200"}, "-disk-gb"},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := c.args
			if args[0] == "-disk-gb" {
				_, err := priceInstance(t, describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", ""), "", args...)
				if err == nil || !strings.Contains(err.Error(), c.names) {
					t.Fatalf("shape-price %v answered %v; want a refusal naming %q", args, err, c.names)
				}
				return
			}
			if _, err := shapePriceRun(t, args...); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price %v answered %v; want a refusal naming %q", args, err, c.names)
			}
		})
	}
}

// writeRates writes the committed rates file with edit applied to its decoded JSON, so a test can
// take one figure out.
func writeRates(t *testing.T, edit func(map[string]any)) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(shapePriceDefaultRates, &doc); err != nil {
		t.Fatal(err)
	}
	edit(doc)
	path := filepath.Join(t.TempDir(), "rates.json")
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A shape that needs a figure the rates file left out is refused, naming the figure; the same
// shape without that need is priced from the same file.
func TestShapePriceRefusesAShapeWhoseRateIsMissing(t *testing.T) {
	noCache := writeRates(t, func(doc map[string]any) {
		delete(doc["series"].(map[string]any)["enterprise-plus-n2"].(map[string]any), "data_cache")
	})
	noHyperdiskIOPS := writeRates(t, func(doc map[string]any) {
		delete(doc["storage"].(map[string]any)["HYPERDISK_BALANCED"].(map[string]any), "iops")
	})
	for _, c := range []struct {
		name, describe, rates, names string
	}{
		{"a data cache with no data cache rate",
			describeJSON("db-perf-optimized-N-32", "ENTERPRISE_PLUS", "ZONAL", "PD_SSD", "1000", `, "dataCacheConfig": {"dataCacheEnabled": true}`),
			noCache, "data_cache"},
		{"IOPS above the baseline with no IOPS rate",
			describeJSON("db-custom-N4-48-393216", "ENTERPRISE", "ZONAL", "HYPERDISK_BALANCED", "2000", `, "dataDiskProvisionedIops": "10000", "dataDiskProvisionedThroughput": "140"`),
			noHyperdiskIOPS, "iops"},
		{"a disk type the file has no rate for",
			describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_HDD", "1000", ""),
			"", "PD_HDD"},
		{"a machine type the file does not hold",
			describeJSON("db-perf-optimized-C4-8", "ENTERPRISE_PLUS", "ZONAL", "HYPERDISK_BALANCED", "100", ""),
			"", "db-perf-optimized-C4-8"},
		{"a tier of another edition than the instance's",
			describeJSON("db-custom-32-212992", "ENTERPRISE_PLUS", "REGIONAL", "PD_SSD", "1000", ""),
			"", "ENTERPRISE_PLUS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := priceInstance(t, c.describe, c.rates)
			if err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price answered %v; want a refusal naming %q", err, c.names)
			}
		})
	}
	if _, err := priceInstance(t, describeJSON("db-perf-optimized-N-32", "ENTERPRISE_PLUS", "ZONAL", "PD_SSD", "1000", `, "dataCacheConfig": {"dataCacheEnabled": false}`), noCache); err != nil {
		t.Errorf("a shape with its data cache off needs no data cache rate, yet: %v", err)
	}
	if _, err := priceInstance(t, describeJSON("db-custom-N4-48-393216", "ENTERPRISE", "ZONAL", "HYPERDISK_BALANCED", "2000", `, "dataDiskProvisionedIops": "3000", "dataDiskProvisionedThroughput": "140"`), noHyperdiskIOPS); err != nil {
		t.Errorf("a disk at its baseline needs no IOPS rate, yet: %v", err)
	}
}

// An instance of another region than the rates file's is refused, naming both: a price from
// another region's rates is no price of it.
func TestShapePriceRefusesAnInstanceOfAnotherRegion(t *testing.T) {
	describe := strings.Replace(describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", ""),
		`"region": "us-west1"`, `"region": "us-central1"`, 1)
	_, err := priceInstance(t, describe, "")
	if err == nil || !strings.Contains(err.Error(), "us-central1") || !strings.Contains(err.Error(), "us-west1") {
		t.Fatalf("shape-price answered %v; want a refusal naming us-central1 and us-west1", err)
	}
}

// instanceLine is the scratch tool's `instance {json}` line for a shape, its whole numbers written
// as numbers or, copied from the API, as strings (quoted).
func instanceLine(zone, tier, edition, diskType string, diskGB, iops, throughput int, cache, quoted bool) string {
	n := func(v int) string {
		if quoted {
			return fmt.Sprintf("%q", fmt.Sprint(v))
		}
		return fmt.Sprint(v)
	}
	return fmt.Sprintf(`{"name": "dispatch-scratch-a", "secret": "dispatch-scratch-a-login", "address": "10.20.0.5",
  "databaseVersion": "POSTGRES_18", "zone": %q, "tier": %q, "edition": %q, "availabilityType": "ZONAL",
  "dataDiskType": %q, "dataDiskSizeGb": %s, "dataDiskProvisionedIops": %s, "dataDiskProvisionedThroughput": %s,
  "dataCacheEnabled": %t, "databaseFlags": [{"name": "max_connections", "value": "1000"}]}`,
		zone, tier, edition, diskType, n(diskGB), n(iops), n(throughput), cache)
}

// The scratch tool's instance line prices as describe's form of the same instance does, its region
// taken from its zone and its whole numbers read as numbers or strings.
func TestShapePriceReadsTheScratchToolsInstanceLineAsDescribe(t *testing.T) {
	cacheShape := shapePriceBreakdown{Total: 3365.04}
	cacheRegional := shapePriceBreakdown{Total: 6730.08}
	diskShape := shapePriceBreakdown{Total: 3800.192}
	diskRegional := shapePriceBreakdown{Total: 7600.384}
	for _, c := range []struct {
		name, instance  string
		zonal, regional shapePriceBreakdown
	}{
		{"describe, N2-32 with its data cache",
			describeJSON("db-perf-optimized-N-32", "ENTERPRISE_PLUS", "ZONAL", "PD_SSD", "1000", `, "dataCacheConfig": {"dataCacheEnabled": true}`),
			cacheShape, cacheRegional},
		{"instance line, N2-32 with its data cache",
			instanceLine("us-west1-b", "db-perf-optimized-N-32", "ENTERPRISE_PLUS", "PD_SSD", 1000, 0, 0, true, false),
			cacheShape, cacheRegional},
		{"describe, N4-48 on Hyperdisk above its baseline",
			describeJSON("db-custom-N4-48-393216", "ENTERPRISE", "ZONAL", "HYPERDISK_BALANCED", "2000", `, "dataDiskProvisionedIops": "10000", "dataDiskProvisionedThroughput": "400"`),
			diskShape, diskRegional},
		{"instance line with numbers, N4-48 on Hyperdisk above its baseline",
			instanceLine("us-west1-a", "db-custom-N4-48-393216", "ENTERPRISE", "HYPERDISK_BALANCED", 2000, 10000, 400, false, false),
			diskShape, diskRegional},
		{"instance line with strings, N4-48 on Hyperdisk above its baseline",
			instanceLine("us-west1-c", "db-custom-N4-48-393216", "ENTERPRISE", "HYPERDISK_BALANCED", 2000, 10000, 400, false, true),
			diskShape, diskRegional},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := priceInstance(t, c.instance, "")
			if err != nil {
				t.Fatalf("shape-price: %v", err)
			}
			if got.Instance != "dispatch-scratch-a" || got.Region != "us-west1" {
				t.Errorf("instance %q in %q, want dispatch-scratch-a in us-west1", got.Instance, got.Region)
			}
			if !closeTo(got.MonthlyUSD.Zonal.Total, c.zonal.Total) || !closeTo(got.MonthlyUSD.Regional.Total, c.regional.Total) {
				t.Errorf("totals %v zonal and %v regional, want %v and %v", got.MonthlyUSD.Zonal.Total, got.MonthlyUSD.Regional.Total, c.zonal.Total, c.regional.Total)
			}
		})
	}
	for _, c := range []struct{ name, instance, names string }{
		{"no zone", instanceLine("", "db-custom-32-212992", "ENTERPRISE", "PD_SSD", 1000, 0, 0, false, false), "zone"},
		{"a zone of another region", instanceLine("us-central1-a", "db-custom-32-212992", "ENTERPRISE", "PD_SSD", 1000, 0, 0, false, false), "us-central1"},
		{"a disk size that is no whole number", strings.Replace(instanceLine("us-west1-b", "db-custom-32-212992", "ENTERPRISE", "PD_SSD", 1000, 0, 0, false, false),
			`"dataDiskSizeGb": 1000`, `"dataDiskSizeGb": "a lot"`, 1), "a lot"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := priceInstance(t, c.instance, ""); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price answered %v; want a refusal naming %q", err, c.names)
			}
		})
	}
}

// Sized from a CPU target, shape-price takes the fewest vCPUs a db-custom tier takes (1, or an even
// count up to 96 in us-west1) whose 65% covers the target, production's 6.5 GiB a vCPU
// (db-custom-32-212992, 6656 MiB) and PD-SSD of -storage-gb, priced as an instance of that tier is.
// Each want is worked by hand: 3.1 / 0.65 = 4.77, so 6 vCPUs and 39 GiB, zonal 6 × 0.0413 × 730 +
// 39 × 0.007 × 730 + 100 × 0.17, regional at 0.0826, 0.014 and 0.34; 0.5 / 0.65 = 0.77, so 1 vCPU
// and 6.5 GiB; 0.66 / 0.65 = 1.02, so 2 vCPUs; 62.4 / 0.65 = 96 exactly.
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
			for _, side := range []struct {
				name      string
				got, want shapePriceBreakdown
			}{{"zonal", got.MonthlyUSD.Zonal, c.zonal}, {"regional", got.MonthlyUSD.Regional, c.regional}} {
				g, w := side.got, side.want
				if !closeTo(g.Compute, w.Compute) || !closeTo(g.Memory, w.Memory) || !closeTo(g.Storage, w.Storage) ||
					g.IOPSThroughput != 0 || g.DataCache != 0 || !closeTo(g.Total, w.Total) {
					t.Errorf("%s: got %+v, want %+v", side.name, g, w)
				}
			}
		})
	}
}

// A target past the most a db-custom tier takes is refused, naming that most, and so is a mix of
// the two modes or a sizing missing its storage.
func TestShapePriceRefusesASizingItCannotMake(t *testing.T) {
	instance := filepath.Join(t.TempDir(), "instance.json")
	if err := os.WriteFile(instance, []byte(describeJSON("db-custom-32-212992", "ENTERPRISE", "REGIONAL", "PD_SSD", "1000", "")), 0o644); err != nil {
		t.Fatal(err)
	}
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
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := shapePriceRun(t, c.args...); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("shape-price %v answered %v; want a refusal naming %q", c.args, err, c.names)
			}
		})
	}
}
