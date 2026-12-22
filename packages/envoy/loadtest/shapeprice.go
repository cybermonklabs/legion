package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// loadgen shape-price: a Cloud SQL shape's monthly list price from the Cloud Billing Catalog API's
// SKUs as catalog-fetch read them on the day of the run, regional as production runs, with the
// zonal and committed-use prices and another region's beside it. A run's scratch instance is zonal
// while production's is regional, so every shape is priced both ways.

const (
	// shapePriceRegion is production's region, where each shape is priced and ranked.
	shapePriceRegion = "us-west1"
	// shapePriceBesideRegion is the region Dispatch's database moves to while that move is open.
	shapePriceBesideRegion = "us-central1"
	// shapePriceHoursPerMonth is the month an hourly price is billed over.
	shapePriceHoursPerMonth = 730
)

// Committed use takes these shares off vCPU and memory alone
// (https://docs.cloud.google.com/sql/docs/postgres/cud).
const (
	committedDiscount1Y = 0.25
	committedDiscount3Y = 0.52
)

// Hyperdisk Balanced bills its provisioned IOPS and throughput above these
// (https://cloud.google.com/sql/pricing, "Storage and networking"); the Catalog holds the prices,
// not the baseline.
const (
	hyperdiskBaselineIOPS  = 3000
	hyperdiskBaselineMiBps = 140
)

// hyperdiskBalanced is the one disk type whose provisioned IOPS and throughput Cloud SQL bills.
const hyperdiskBalanced = "HYPERDISK_BALANCED"

// shapePriceSources are the pages of the figures a price takes beside the Catalog's.
var shapePriceSources = []string{
	"https://cloud.google.com/sql/pricing",
	"https://docs.cloud.google.com/sql/docs/postgres/cud",
	"https://cloud.google.com/sql/docs/postgres/machine-series-overview",
	"https://docs.cloud.google.com/sql/docs/postgres/region-availability-overview",
}

// cloudSQLSettings is what a price reads of an instance's settings.
type cloudSQLSettings struct {
	Tier                          string    `json:"tier"`
	Edition                       string    `json:"edition"`
	AvailabilityType              string    `json:"availabilityType"`
	DataDiskType                  string    `json:"dataDiskType"`
	DataDiskSizeGb                jsonInt64 `json:"dataDiskSizeGb"`
	DataDiskProvisionedIops       jsonInt64 `json:"dataDiskProvisionedIops"`
	DataDiskProvisionedThroughput jsonInt64 `json:"dataDiskProvisionedThroughput"`
	DataCacheConfig               struct {
		DataCacheEnabled bool `json:"dataCacheEnabled"`
	} `json:"dataCacheConfig"`
}

// cloudSQLDescribe is an instance as `gcloud sql instances describe --format=json` writes it.
type cloudSQLDescribe struct {
	Name     string           `json:"name"`
	Region   string           `json:"region"`
	Settings cloudSQLSettings `json:"settings"`
}

// cloudSQLInstanceLine is the scratch tool's `instance {json}` line, which a run keeps as
// instance.json because its Job deletes the clone, so describe cannot be read afterwards: the
// settings at its top level, the data cache as one flag, and a zone in place of a region.
type cloudSQLInstanceLine struct {
	Name string `json:"name"`
	Zone string `json:"zone"`
	cloudSQLSettings
	DataCacheEnabled bool `json:"dataCacheEnabled"`
}

// jsonInt64 is a whole number Cloud SQL's API writes as a string and the scratch tool, which is
// Python and may copy the API's, writes as a number or a string.
type jsonInt64 int64

func (n *jsonInt64) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	s := string(b)
	if strings.HasPrefix(s, `"`) {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("%s is no whole number", b)
	}
	*n = jsonInt64(v)
	return nil
}

// readCloudSQLInstance reads either form of an instance, told apart by a top-level tier, which
// only the scratch tool's line has.
func readCloudSQLInstance(path string) (cloudSQLDescribe, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return cloudSQLDescribe{}, err
	}
	var probe struct {
		Tier *string `json:"tier"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return cloudSQLDescribe{}, fmt.Errorf("%s is not an instance: %w", path, err)
	}
	if probe.Tier == nil {
		var d cloudSQLDescribe
		if err := json.Unmarshal(b, &d); err != nil {
			return cloudSQLDescribe{}, fmt.Errorf("%s is not an instance's describe output: %w", path, err)
		}
		return d, nil
	}
	var line cloudSQLInstanceLine
	if err := json.Unmarshal(b, &line); err != nil {
		return cloudSQLDescribe{}, fmt.Errorf("%s is not the scratch tool's instance line: %w", path, err)
	}
	cut := strings.LastIndex(line.Zone, "-")
	if cut <= 0 {
		return cloudSQLDescribe{}, fmt.Errorf("%s names no zone to take its region from (zone %q)", path, line.Zone)
	}
	d := cloudSQLDescribe{Name: line.Name, Region: line.Zone[:cut], Settings: line.cloudSQLSettings}
	d.Settings.DataCacheConfig.DataCacheEnabled = line.DataCacheEnabled
	return d, nil
}

// cloudSQLSeries is a machine series a price knows: its edition and the parts of its SKUs'
// descriptions that name its vCPU, its memory and, where it has one, its data cache.
type cloudSQLSeries struct {
	edition, vcpu, memory, dataCache string
}

var cloudSQLSeriesParts = map[string]cloudSQLSeries{
	"enterprise-general-purpose": {edition: "ENTERPRISE", vcpu: "vCPU", memory: "RAM"},
	"enterprise-n4":              {edition: "ENTERPRISE", vcpu: "Enterprise N4 vCPU", memory: "Enterprise N4 RAM"},
	"enterprise-plus-n2": {edition: "ENTERPRISE_PLUS", vcpu: "Enterprise Plus N vCPU", memory: "Enterprise Plus N RAM",
		dataCache: "Enterprise Plus Data Cache Storage"},
}

// cloudSQLDiskParts is the parts of the SKUs' descriptions that name a disk type's capacity and,
// on Hyperdisk Balanced, its provisioned IOPS and throughput, by edition and disk type.
type cloudSQLDiskParts struct{ capacity, iops, throughput string }

var cloudSQLDisks = map[string]map[string]cloudSQLDiskParts{
	"ENTERPRISE": {
		"PD_SSD": {capacity: "Standard storage"},
		hyperdiskBalanced: {capacity: "Enterprise Storage Hyperdisk Balanced Capacity",
			iops: "Enterprise Storage Hyperdisk Balanced IOPS", throughput: "Enterprise Storage Hyperdisk Balanced Throughput"},
	},
	"ENTERPRISE_PLUS": {
		"PD_SSD": {capacity: "Enterprise Plus Standard Storage"},
		hyperdiskBalanced: {capacity: "Enterprise Plus Standard Storage HyperDisk Capacity",
			iops: "Enterprise Plus Standard Storage HyperDisk IOPS", throughput: "Enterprise Plus Standard Storage HyperDisk Throughput"},
	},
}

// perfOptimizedNTier is a db-perf-optimized-N tier's size, which its name does not carry: its
// vCPUs, its memory and its data cache, each GB read as GiB, the unit its SKUs bill
// (https://cloud.google.com/sql/docs/postgres/machine-series-overview, "N2 machine types").
type perfOptimizedNTier struct {
	vcpus                   int
	memoryGiB, dataCacheGiB float64
}

var perfOptimizedNTiers = map[string]perfOptimizedNTier{
	"db-perf-optimized-N-2":   {2, 16, 375},
	"db-perf-optimized-N-4":   {4, 32, 375},
	"db-perf-optimized-N-8":   {8, 64, 375},
	"db-perf-optimized-N-16":  {16, 128, 750},
	"db-perf-optimized-N-32":  {32, 256, 1500},
	"db-perf-optimized-N-48":  {48, 384, 3000},
	"db-perf-optimized-N-64":  {64, 512, 6000},
	"db-perf-optimized-N-80":  {80, 640, 6000},
	"db-perf-optimized-N-96":  {96, 768, 6000},
	"db-perf-optimized-N-128": {128, 864, 9000},
}

// customTier is a db-custom tier: Enterprise's general-purpose series, or with N4- its N4 series,
// with its vCPUs and its memory in MiB.
var customTier = regexp.MustCompile(`^db-custom-(N4-)?(\d+)-(\d+)$`)

// What a db-custom tier may be (machine-series-overview, "General purpose dedicated core"): 1 vCPU
// or an even count up to 96, which us-west1 and us-central1 both take, no footnote limiting either
// to 80 (region-availability-overview); 0.9 to 6.5 GB of memory a vCPU, a multiple of 256 MB and at
// least 3.75 GB, a GB being 1024 MB.
const (
	customTierMaxVCPUs           = 96
	customTierMemoryGBPerVCPUMin = 0.9
	customTierMemoryGBPerVCPUMax = 6.5
	customTierMemoryMultipleMB   = 256
	customTierMemoryMinMB        = 3840
)

// shapePriceOut is the shape and its price in -region, with what stands beside it.
type shapePriceOut struct {
	Instance                   string              `json:"instance"`
	Region                     string              `json:"region"`
	Tier                       string              `json:"tier"`
	Edition                    string              `json:"edition"`
	Series                     string              `json:"series"`
	AvailabilityType           string              `json:"availability_type"`
	VCPUs                      int                 `json:"vcpus"`
	MemoryGiB                  float64             `json:"memory_gib"`
	DiskType                   string              `json:"disk_type"`
	DiskGiB                    int64               `json:"disk_gib"`
	InstanceDiskGiB            int64               `json:"instance_disk_gib"`
	DiskPriced                 string              `json:"disk_priced"`
	ProvisionedIOPS            int64               `json:"provisioned_iops"`
	ProvisionedThroughputMiBps int64               `json:"provisioned_throughput_mibps"`
	DataCacheGiB               float64             `json:"data_cache_gib"`
	MonthlyUSD                 shapeMonthlyUSD     `json:"monthly_usd"`
	SKUs                       []shapeSKUUse       `json:"skus"`
	BesideRegions              []shapeRegionPrice  `json:"beside_regions"`
	Peak                       *shapePeakPrice     `json:"peak,omitempty"`
	Basis                      shapePriceBasis     `json:"basis"`
	Sizing                     *shapeSizing        `json:"sizing,omitempty"`
	NeighbourTier              *shapeNeighbourTier `json:"neighbour_tier,omitempty"`
}

// shapeRegionPrice is a shape's monthly price in one region and each SKU it sums.
type shapeRegionPrice struct {
	Region     string          `json:"region"`
	MonthlyUSD shapeMonthlyUSD `json:"monthly_usd"`
	SKUs       []shapeSKUUse   `json:"skus"`
}

type shapeMonthlyUSD struct {
	Regional    shapePriceBreakdown `json:"regional"`
	Zonal       shapePriceBreakdown `json:"zonal"`
	Committed1Y shapePriceBreakdown `json:"committed_1y"`
	Committed3Y shapePriceBreakdown `json:"committed_3y"`
}

type shapePriceBreakdown struct {
	Compute        float64 `json:"compute"`
	Memory         float64 `json:"memory"`
	Storage        float64 `json:"storage"`
	IOPSThroughput float64 `json:"iops_throughput"`
	DataCache      float64 `json:"data_cache"`
	Total          float64 `json:"total"`
}

// shapeSKUUse is one SKU a price sums: the part it bills, at which availability, the SKU, the
// quantity of the shape in the SKU's unit and what that comes to in a month.
type shapeSKUUse struct {
	Component    string `json:"component"`
	Availability string `json:"availability"`
	catalogRate
	Quantity   float64 `json:"quantity"`
	MonthlyUSD float64 `json:"monthly_usd"`
}

// shapePeakPrice is the shape's price at the Hyperdisk provisioning its measured peak needs.
type shapePeakPrice struct {
	PeakIOPS                   float64         `json:"peak_iops"`
	PeakThroughputMiBps        float64         `json:"peak_throughput_mibps"`
	ProvisionedIOPS            int64           `json:"provisioned_iops"`
	ProvisionedThroughputMiBps int64           `json:"provisioned_throughput_mibps"`
	MonthlyUSD                 shapeMonthlyUSD `json:"monthly_usd"`
	SKUs                       []shapeSKUUse   `json:"skus"`
}

type shapePriceBasis struct {
	Catalog                          string    `json:"catalog"`
	Service                          string    `json:"service"`
	API                              string    `json:"api"`
	ReadAt                           time.Time `json:"read_at"`
	ReadOn                           string    `json:"read_on"`
	SKUsRead                         int       `json:"skus_read"`
	HoursPerMonth                    float64   `json:"hours_per_month"`
	CommittedDiscount1Y              float64   `json:"committed_discount_1y"`
	CommittedDiscount3Y              float64   `json:"committed_discount_3y"`
	HyperdiskBaselineIOPS            int64     `json:"hyperdisk_baseline_iops"`
	HyperdiskBaselineThroughputMiBps int64     `json:"hyperdisk_baseline_throughput_mibps"`
	Sources                          []string  `json:"sources"`
}

// shapeSizing is why a sized tier is the tier it is.
type shapeSizing struct {
	CPUTarget   float64 `json:"cpu_target"`
	Utilization float64 `json:"utilization"`
	VCPUs       int     `json:"vcpus"`
	MemoryGiB   float64 `json:"memory_gib"`
	Rule        string  `json:"rule"`
}

// shapeNeighbourTier is where the neighbours' own instance comes from: the tier the calibration's
// neighbour-cpu.json posts, and the disk their databases' sizes in the profile it names give.
type shapeNeighbourTier struct {
	File           string   `json:"file"`
	SHA256         string   `json:"sha256"`
	Tier           string   `json:"tier"`
	VCPUs          int      `json:"vcpus"`
	MemoryMiB      int      `json:"memory_mib"`
	Why            string   `json:"why"`
	Profile        string   `json:"profile"`
	ProfileSHA256  string   `json:"profile_sha256"`
	DatabasesBytes int64    `json:"databases_bytes"`
	Unsized        []string `json:"unsized_databases,omitempty"`
	StorageGB      int64    `json:"storage_gb"`
	StorageRule    string   `json:"storage_rule"`
}

// neighbourCPUTier is the part of neighbour-cpu.json the neighbours' instance is priced from.
type neighbourCPUTier struct {
	ProfileSHA256 string `json:"profile_sha256"`
	Tier          *struct {
		Tier      string `json:"tier"`
		VCPUs     int    `json:"vcpus"`
		MemoryMiB int    `json:"memory_mib"`
		Why       string `json:"why"`
	} `json:"tier"`
}

// neighbourProfileSizes is the part of neighbour-profile's file the neighbours' disk is sized from.
type neighbourProfileSizes struct {
	Databases []struct {
		Name      string `json:"name"`
		Relations []struct {
			Bytes int64 `json:"bytes"`
		} `json:"relations"`
	} `json:"databases"`
}

// neighbourDiskHeadroom is the share the neighbours' disk adds to their databases' total size.
const neighbourDiskHeadroom = 0.30

// sizingUtilization is the share of its CPU a sized tier serves its target at: the judge's limit
// on the database's CPU p95, db.cpu.p95_1m.
const sizingUtilization = 0.65

// sizingMiBPerVCPU is the memory a vCPU of production's tier, db-custom-32-212992, which a sized
// tier keeps.
const sizingMiBPerVCPU = 212992 / 32

// cloudSQLMinDiskGB is the least data disk Cloud SQL takes (the Admin API's dataDiskSizeGb).
const cloudSQLMinDiskGB = 10

func runShapePrice(args []string) error { return shapePriceCommand(args, os.Stdout, os.Stderr) }

func shapePriceCommand(args []string, stdout, stderr io.Writer) error {
	fs := newCommandFlagSet("shape-price", "", "")
	instanceFile := fs.String("instance", "", "the instance to price: the scratch tool's instance line (instance.json) or gcloud sql instances describe --format=json's output (this, -cpu-target or -neighbour-tier)")
	cpuTarget := fs.Float64("cpu-target", 0, "size a db-custom tier in place of -instance: the CPU-seconds a second it must serve, which it serves at 65% of its vCPUs")
	neighbourTier := fs.String("neighbour-tier", "", "price the neighbours' own instance in place of -instance, for a shape that runs Dispatch alone: the neighbour-cpu.json of the calibration's run of the whole load, whose tier it prices; with -neighbour-profile")
	profile := fs.String("neighbour-profile", "", "with -neighbour-tier, the profile that file names by its profile_sha256, whose databases' total size plus 30% is the instance's PD-SSD")
	storageGB := fs.Int64("storage-gb", 0, "with -cpu-target, the sized tier's PD-SSD in GB, at least 10 (required with it)")
	name := fs.String("name", "", "with -cpu-target or -neighbour-tier, the label the output names the instance by (default sized, or neighbours)")
	diskGB := fs.Int64("disk-gb", 0, "with -instance, price this many GB of the instance's disk type in place of its own disk, at least 10: the readings' disk at ten times, the larger of the copy and the projection with 30% free (Hyperdisk's IOPS and throughput stay the instance's)")
	peakIOPS := fs.Float64("peak-iops", 0, "with -peak-mibps, on Hyperdisk Balanced: the run's measured peak IOPS, reads and writes in one budget, whose provisioning is priced beside the shape's own")
	peakMiBps := fs.Float64("peak-mibps", 0, "with -peak-iops, on Hyperdisk Balanced: the run's measured peak throughput in MiB/s, whose provisioning is priced beside the shape's own")
	region := fs.String("region", shapePriceRegion, "the region the shape is priced and ranked in: production's")
	beside := fs.String("beside-region", shapePriceBesideRegion, "a second region the same shape is priced in beside it; empty for none")
	catalog := fs.String("catalog", "", "the file loadgen catalog-fetch wrote on the day of the run, every Cloud SQL SKU of the Cloud Billing Catalog API (required)")
	out := fs.String("out", "", "where the JSON is written (default stdout)")
	fs.Usage = func() {
		w := fs.Output()
		_, _ = fmt.Fprintln(w, "usage: loadgen shape-price -catalog <catalog.json> (-instance <instance.json> [-disk-gb <GB>] [-peak-iops <IOPS> -peak-mibps <MiB/s>] | -cpu-target <cpu-s/s> -storage-gb <GB> [-name <label>] | -neighbour-tier <neighbour-cpu.json> -neighbour-profile <profile.json> [-name <label>]) [-region <region>] [-beside-region <region>] [-out <file>]")
		_, _ = fmt.Fprintf(w, `Prices a Cloud SQL shape a month at list price from the Cloud Billing Catalog API's SKUs of Cloud SQL
(service %s) in -catalog, the file loadgen catalog-fetch wrote on the day of the run, whose
fetched_at is the price's date; it reads no API itself. A file of another service, with no
fetched_at, with no SKU, or whose regions lack -region or -beside-region is refused, naming it.
The price is a regional instance's in -region at %d hours a month,
summing the vCPU, the memory, the disk of the shape's disk type, Hyperdisk Balanced's provisioned
IOPS and throughput above its baseline of %d IOPS and %d MiB/s, and the data cache; beside it stand
the zonal price, the one-year and three-year committed-use prices (%g%% and %g%% off vCPU and memory
alone) and the same prices in -beside-region.

Each part is the one OnDemand SKU serving the region whose description is "Cloud SQL for
PostgreSQL: <Regional|Zonal> - <part> in <place>": vCPU and RAM (Enterprise's general-purpose
db-custom tiers), Enterprise N4 vCPU and RAM (db-custom-N4), Enterprise Plus N vCPU and RAM and
Enterprise Plus Data Cache Storage (db-perf-optimized-N); Standard storage (Enterprise PD-SSD),
Enterprise Storage Hyperdisk Balanced Capacity, IOPS and Throughput, Enterprise Plus Standard Storage
and its HyperDisk Capacity, IOPS and Throughput. A part no SKU prices, two SKUs for one part, or a SKU
in another unit than the part's (h for vCPU, GiBy.h for memory, GiBy.mo for disk and data cache, mo
for IOPS and throughput), in tiers or in another currency than USD is refused, naming it.

-instance takes describe's output (settings nested) or the scratch tool's instance line (settings
at the top level, dataCacheEnabled), told apart by a top-level tier; a whole number may be a JSON
number or a string. A db-custom tier carries its vCPUs and memory (MiB); a db-perf-optimized-N
tier's size and data cache are the machine series' table's. With -disk-gb the disk is that many GB
of the instance's disk type in place of dataDiskSizeGb. With -peak-iops and -peak-mibps, on
Hyperdisk Balanced, the price of the provisioning the run's peak needs (each rounded up, at least
the baseline) stands beside the shape's, which keeps its own provisioning.

-cpu-target sizes an Enterprise db-custom tier instead: the fewest vCPUs Cloud SQL takes (1, or an
even count up to %d) of which %g covers the target, with production's 6.5 GiB a vCPU
(db-custom-32-212992) kept within Cloud SQL's memory bounds, on PD-SSD of -storage-gb, priced as an
instance of that tier is; a target past the largest tier is refused.

-neighbour-tier prices the neighbours' own instance, which a shape that runs Dispatch alone adds
(shapes-report -alone-extra): the Enterprise db-custom tier the calibration's neighbour-cpu.json
posts as tier, on PD-SSD of the total size of the databases of -neighbour-profile plus 30%%, in GB
of 1024 MiB rounded up and at least 10; a file that posts no tier yet, a tier that is no such
db-custom tier, a profile other than the one the file names by its profile_sha256 and a profile
with no database size are refused.

Disk and data cache sizes are priced as GiB. Writes the JSON and one summary line on stderr.

JSON fields:
  instance (the label of a sized tier), region (-region), tier, edition, series, availability_type
  (the instance's own; empty when sized), vcpus, memory_gib, disk_type, disk_gib (the size priced),
  instance_disk_gib (the instance's own), disk_priced (instance, -disk-gb, -storage-gb or
  -neighbour-profile),
  provisioned_iops, provisioned_throughput_mibps, data_cache_gib;
  monthly_usd: regional, zonal, committed_1y and committed_3y, each with compute, memory, storage,
  iops_throughput, data_cache and total, in USD a month;
  skus: each SKU summed, with component (vcpu, memory, disk, iops, throughput or data_cache),
  availability (regional or zonal), sku_id, description, unit_price_usd, unit, unit_description,
  effective_time, quantity (in the unit, a month) and monthly_usd;
  beside_regions: for -beside-region, its region, monthly_usd and skus as above;
  peak (with -peak-iops): peak_iops, peak_throughput_mibps, provisioned_iops,
  provisioned_throughput_mibps, monthly_usd and skus;
  basis: catalog (-catalog), service, api (the list catalog-fetch read), read_at (its fetched_at),
  read_on (that day, UTC), skus_read, hours_per_month, committed_discount_1y,
  committed_discount_3y, hyperdisk_baseline_iops, hyperdisk_baseline_throughput_mibps and sources
  (the pages of the figures the Catalog does not hold);
  sizing (with -cpu-target): cpu_target, utilization, vcpus, memory_gib and rule;
  neighbour_tier (with -neighbour-tier): file, sha256, tier, vcpus, memory_mib, why, profile,
  profile_sha256, databases_bytes, unsized_databases (those with no size), storage_gb and
  storage_rule.
`, catalogCloudSQLService, shapePriceHoursPerMonth, hyperdiskBaselineIOPS, hyperdiskBaselineMiBps,
			committedDiscount1Y*100, committedDiscount3Y*100, customTierMaxVCPUs, sizingUtilization)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	sizing := given["cpu-target"] || given["neighbour-tier"]
	peak := given["peak-iops"] || given["peak-mibps"]
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case given["cpu-target"] && given["neighbour-tier"]:
		return errors.New("-cpu-target and -neighbour-tier are refused together: size a tier for a target, or price the neighbours' tier")
	case sizing && *instanceFile != "":
		return errors.New("-instance is refused beside -cpu-target or -neighbour-tier: price an instance, or size a tier")
	case given["neighbour-profile"] != given["neighbour-tier"]:
		return errors.New("-neighbour-profile and -neighbour-tier go together: the profile whose databases' sizes give the neighbours' disk")
	case given["storage-gb"] && !given["cpu-target"]:
		return errors.New("-storage-gb goes with -cpu-target; the neighbours' disk is their databases' total size plus 30%")
	case given["name"] && !sizing:
		return errors.New("-name goes with -cpu-target or -neighbour-tier")
	case !sizing && *instanceFile == "":
		return errors.New("-instance, -cpu-target or -neighbour-tier is required: the instance to price, or the tier to price")
	case given["cpu-target"] && !(*cpuTarget > 0):
		return fmt.Errorf("-cpu-target must be above 0, not %g", *cpuTarget)
	case given["cpu-target"] && *storageGB < cloudSQLMinDiskGB:
		return fmt.Errorf("-storage-gb is required with -cpu-target, at least %d GB, the least data disk Cloud SQL takes; not %d", cloudSQLMinDiskGB, *storageGB)
	case sizing && (given["disk-gb"] || peak):
		return errors.New("-disk-gb, -peak-iops and -peak-mibps go with -instance")
	case given["disk-gb"] && *diskGB < cloudSQLMinDiskGB:
		return fmt.Errorf("-disk-gb must be at least %d GB, the least data disk Cloud SQL takes; not %d", cloudSQLMinDiskGB, *diskGB)
	case peak && !(*peakIOPS > 0):
		return fmt.Errorf("-peak-iops must be above 0 beside -peak-mibps, not %g", *peakIOPS)
	case peak && !(*peakMiBps > 0):
		return fmt.Errorf("-peak-mibps must be above 0 beside -peak-iops, not %g", *peakMiBps)
	case *region == "":
		return errors.New("-region is required: the region the shape is priced in")
	case *beside == *region:
		return fmt.Errorf("-beside-region %s is -region's; give another region or none", *beside)
	case *catalog == "":
		return errors.New("-catalog is required: the file loadgen catalog-fetch wrote, whose SKUs price the shape")
	}

	var inst cloudSQLDescribe
	var why *shapeSizing
	var neighbours *shapeNeighbourTier
	var err error
	switch {
	case given["neighbour-tier"]:
		inst, neighbours, err = pricedNeighbourInstance(*neighbourTier, *profile, cmp.Or(*name, "neighbours"))
	case sizing:
		inst, why, err = sizeShape(*cpuTarget, *storageGB, cmp.Or(*name, "sized"))
	default:
		inst, err = readCloudSQLInstance(*instanceFile)
	}
	if err != nil {
		return err
	}
	price, err := shapeOf(inst, *diskGB)
	if err != nil {
		return err
	}
	price.Sizing, price.NeighbourTier = why, neighbours
	switch {
	case why != nil:
		price.DiskPriced = "-storage-gb"
	case neighbours != nil:
		price.DiskPriced = "-neighbour-profile"
	}
	if peak && price.DiskType != hyperdiskBalanced {
		return fmt.Errorf("-peak-iops and -peak-mibps price %s's provisioning, and the shape's disk is %s, which provisions none", hyperdiskBalanced, price.DiskType)
	}

	need := []string{*region}
	if *beside != "" {
		need = append(need, *beside)
	}
	file, skus, err := readCatalogFile(*catalog, need...)
	if err != nil {
		return err
	}
	ix := indexCatalog(skus)
	readAt := file.FetchedAt.UTC()
	price.Basis = shapePriceBasis{
		Catalog: *catalog, Service: file.Service, API: file.API, ReadAt: readAt, ReadOn: readAt.Format(time.DateOnly), SKUsRead: len(skus),
		HoursPerMonth: shapePriceHoursPerMonth, CommittedDiscount1Y: committedDiscount1Y, CommittedDiscount3Y: committedDiscount3Y,
		HyperdiskBaselineIOPS: hyperdiskBaselineIOPS, HyperdiskBaselineThroughputMiBps: hyperdiskBaselineMiBps, Sources: shapePriceSources,
	}
	home, err := price.priceIn(ix, *region, price.ProvisionedIOPS, price.ProvisionedThroughputMiBps)
	if err != nil {
		return err
	}
	price.Region, price.MonthlyUSD, price.SKUs = home.Region, home.MonthlyUSD, home.SKUs
	price.BesideRegions = []shapeRegionPrice{}
	if *beside != "" {
		p, err := price.priceIn(ix, *beside, price.ProvisionedIOPS, price.ProvisionedThroughputMiBps)
		if err != nil {
			return err
		}
		price.BesideRegions = append(price.BesideRegions, p)
	}
	if peak {
		needIOPS := max(hyperdiskBaselineIOPS, int64(math.Ceil(*peakIOPS)))
		needMiBps := max(hyperdiskBaselineMiBps, int64(math.Ceil(*peakMiBps)))
		p, err := price.priceIn(ix, *region, needIOPS, needMiBps)
		if err != nil {
			return err
		}
		price.Peak = &shapePeakPrice{PeakIOPS: *peakIOPS, PeakThroughputMiBps: *peakMiBps, ProvisionedIOPS: needIOPS,
			ProvisionedThroughputMiBps: needMiBps, MonthlyUSD: p.MonthlyUSD, SKUs: p.SKUs}
	}

	b, err := json.MarshalIndent(price, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if *out == "" {
		_, err = stdout.Write(b)
	} else {
		err = os.WriteFile(*out, b, 0o644)
	}
	if err != nil {
		return err
	}
	sized := ""
	if why != nil {
		sized = fmt.Sprintf(", sized for %g CPU-s/s at %g", why.CPUTarget, why.Utilization)
	}
	besides := ""
	for _, p := range price.BesideRegions {
		besides += fmt.Sprintf("; %s $%.2f regional", p.Region, p.MonthlyUSD.Regional.Total)
	}
	m := price.MonthlyUSD
	_, _ = fmt.Fprintf(stderr, "loadgen shape-price: %s %s (%s, %d vCPU, %g GiB, %s %d GiB, data cache %g GiB%s): $%.2f a month regional in %s, $%.2f zonal, $%.2f and $%.2f committed 1 and 3 years%s; Catalog read %s\n",
		price.Instance, price.Tier, price.Edition, price.VCPUs, price.MemoryGiB, price.DiskType, price.DiskGiB, price.DataCacheGiB, sized,
		m.Regional.Total, price.Region, m.Zonal.Total, m.Committed1Y.Total, m.Committed3Y.Total, besides, price.Basis.ReadOn)
	return nil
}

// sizeShape is the db-custom instance of the fewest vCPUs Cloud SQL takes whose sizingUtilization
// share covers target, with production's memory a vCPU kept within Cloud SQL's custom-tier bounds,
// on PD-SSD of storageGB.
func sizeShape(target float64, storageGB int64, name string) (cloudSQLDescribe, *shapeSizing, error) {
	vcpus := 0
	// A db-custom tier takes 1 vCPU or an even count.
	for v := 1; v <= customTierMaxVCPUs; v = v/2*2 + 2 {
		if float64(v)*sizingUtilization >= target {
			vcpus = v
			break
		}
	}
	if vcpus == 0 {
		return cloudSQLDescribe{}, nil, fmt.Errorf("a CPU target of %g needs more than %d vCPUs at %g, the most a db-custom tier takes",
			target, customTierMaxVCPUs, sizingUtilization)
	}
	step := float64(customTierMemoryMultipleMB)
	lowest := max(float64(customTierMemoryMinMB), math.Ceil(customTierMemoryGBPerVCPUMin*1024*float64(vcpus)/step)*step)
	highest := math.Floor(customTierMemoryGBPerVCPUMax*1024*float64(vcpus)/step) * step
	mib := min(max(math.Floor(float64(sizingMiBPerVCPU*vcpus)/step)*step, lowest), highest)
	inst := cloudSQLDescribe{Name: name}
	inst.Settings.Tier = fmt.Sprintf("db-custom-%d-%d", vcpus, int64(mib))
	inst.Settings.Edition = cloudSQLSeriesParts["enterprise-general-purpose"].edition
	inst.Settings.DataDiskType = "PD_SSD"
	inst.Settings.DataDiskSizeGb = jsonInt64(storageGB)
	return inst, &shapeSizing{
		CPUTarget: target, Utilization: sizingUtilization, VCPUs: vcpus, MemoryGiB: mib / 1024,
		Rule: fmt.Sprintf("the fewest vCPUs a db-custom tier takes (1, or an even count up to %d) of which %g covers cpu_target; "+
			"production's %d MiB a vCPU (db-custom-32-212992) within Cloud SQL's %g to %g GB a vCPU in steps of %d MB; PD-SSD",
			customTierMaxVCPUs, sizingUtilization, sizingMiBPerVCPU, customTierMemoryGBPerVCPUMin, customTierMemoryGBPerVCPUMax, customTierMemoryMultipleMB),
	}, nil
}

// pricedNeighbourInstance is the neighbours' own instance, labelled name: the Enterprise db-custom
// tier the calibration's neighbour-cpu.json at tierPath posts, on PD-SSD of the total size of the
// databases of the profile at profilePath, which must be the one that file names, plus
// neighbourDiskHeadroom.
func pricedNeighbourInstance(tierPath, profilePath, name string) (cloudSQLDescribe, *shapeNeighbourTier, error) {
	tb, err := os.ReadFile(tierPath)
	if err != nil {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-tier: %w", err)
	}
	var f neighbourCPUTier
	if err := json.Unmarshal(tb, &f); err != nil {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-tier %s does not decode as a neighbour-cpu.json: %w", tierPath, err)
	}
	t := f.Tier
	switch {
	case t == nil:
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-tier %s posts no tier: it is of no calibration run of the whole load", tierPath)
	case t.Tier == "":
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-tier %s decides no tier yet: %s", tierPath, t.Why)
	}
	if m := customTier.FindStringSubmatch(t.Tier); m == nil || m[1] != "" || m[2] != strconv.Itoa(t.VCPUs) || m[3] != strconv.Itoa(t.MemoryMiB) {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-tier %s posts tier %q with %d vCPUs and %d MiB, which is no Enterprise db-custom tier of those", tierPath, t.Tier, t.VCPUs, t.MemoryMiB)
	}
	pb, err := os.ReadFile(profilePath)
	if err != nil {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-profile: %w", err)
	}
	psum := sha256.Sum256(pb)
	if psha := hex.EncodeToString(psum[:]); psha != f.ProfileSHA256 {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-profile %s is profile %s, and -neighbour-tier %s is of profile %s", profilePath, psha, tierPath, f.ProfileSHA256)
	}
	var p neighbourProfileSizes
	if err := json.Unmarshal(pb, &p); err != nil {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-profile %s does not decode: %w", profilePath, err)
	}
	n := &shapeNeighbourTier{File: tierPath, Tier: t.Tier, VCPUs: t.VCPUs, MemoryMiB: t.MemoryMiB, Why: t.Why,
		Profile: profilePath, ProfileSHA256: f.ProfileSHA256}
	for _, d := range p.Databases {
		var bytes int64
		for _, r := range d.Relations {
			bytes += r.Bytes
		}
		if bytes == 0 {
			n.Unsized = append(n.Unsized, d.Name)
		}
		n.DatabasesBytes += bytes
	}
	if n.DatabasesBytes <= 0 {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-neighbour-profile %s holds no database size to size the neighbours' disk from", profilePath)
	}
	tsum := sha256.Sum256(tb)
	n.SHA256 = hex.EncodeToString(tsum[:])
	n.StorageGB = max(cloudSQLMinDiskGB, int64(math.Ceil(float64(n.DatabasesBytes)*(1+neighbourDiskHeadroom)/(1<<30))))
	n.StorageRule = fmt.Sprintf("the profile's databases' total size plus %g%%, in GB of 1024 MiB rounded up, at least %d", 100*neighbourDiskHeadroom, cloudSQLMinDiskGB)
	inst := cloudSQLDescribe{Name: name}
	inst.Settings.Tier = t.Tier
	inst.Settings.Edition = cloudSQLSeriesParts["enterprise-general-purpose"].edition
	inst.Settings.DataDiskType = "PD_SSD"
	inst.Settings.DataDiskSizeGb = jsonInt64(n.StorageGB)
	return inst, n, nil
}

// shapeOf is inst's shape as a price bills it: its series, its size, its data cache and its disk,
// the disk at diskGB of its type where diskGB is above 0, each checked against what this price
// knows before the Catalog is read, so a refusal names the first thing it cannot bill.
func shapeOf(inst cloudSQLDescribe, diskGB int64) (shapePriceOut, error) {
	s := inst.Settings
	out := shapePriceOut{
		Instance: inst.Name, Tier: s.Tier, Edition: s.Edition, AvailabilityType: s.AvailabilityType,
		DiskType: s.DataDiskType, DiskGiB: int64(s.DataDiskSizeGb), InstanceDiskGiB: int64(s.DataDiskSizeGb), DiskPriced: "instance",
		ProvisionedIOPS: int64(s.DataDiskProvisionedIops), ProvisionedThroughputMiBps: int64(s.DataDiskProvisionedThroughput),
	}
	if diskGB > 0 {
		out.DiskGiB, out.DiskPriced = diskGB, "-disk-gb"
	}
	var cacheGiB float64
	if m := customTier.FindStringSubmatch(s.Tier); m != nil {
		out.Series = "enterprise-general-purpose"
		if m[1] != "" {
			out.Series = "enterprise-n4"
		}
		out.VCPUs, _ = strconv.Atoi(m[2])
		mib, _ := strconv.ParseFloat(m[3], 64)
		out.MemoryGiB = mib / 1024
	} else if t, ok := perfOptimizedNTiers[s.Tier]; ok {
		out.Series, out.VCPUs, out.MemoryGiB, cacheGiB = "enterprise-plus-n2", t.vcpus, t.memoryGiB, t.dataCacheGiB
	} else {
		return out, fmt.Errorf("tier %q is no db-custom tier and no db-perf-optimized-N tier, the tiers this price knows", s.Tier)
	}
	series := cloudSQLSeriesParts[out.Series]
	if series.edition != s.Edition {
		return out, fmt.Errorf("tier %s is of series %s, edition %s, and the instance's edition is %q", s.Tier, out.Series, series.edition, s.Edition)
	}
	if s.DataCacheConfig.DataCacheEnabled {
		if series.dataCache == "" || cacheGiB <= 0 {
			return out, fmt.Errorf("the instance's data cache is on, and tier %s of series %s has no data cache", s.Tier, out.Series)
		}
		out.DataCacheGiB = cacheGiB
	}
	if _, ok := cloudSQLDisks[s.Edition][s.DataDiskType]; !ok {
		return out, fmt.Errorf("disk type %q of edition %s is no disk type this price knows (PD_SSD or %s)", s.DataDiskType, s.Edition, hyperdiskBalanced)
	}
	return out, nil
}

// priceIn prices the shape in region from ix, its Hyperdisk provisioning at iops and mibps: each
// part the shape is billed for, regional and zonal, is the SKU ix.rate finds, and the committed
// prices take their shares off the regional vCPU and memory.
func (s shapePriceOut) priceIn(ix catalogIndex, region string, iops, mibps int64) (shapeRegionPrice, error) {
	series := cloudSQLSeriesParts[s.Series]
	disk := cloudSQLDisks[s.Edition][s.DiskType]
	ofSeries := "of series " + s.Series
	ofDisk := fmt.Sprintf("of %s's %s disk", s.Edition, s.DiskType)
	type part struct {
		component, description, unit, of string
		quantity                         float64
	}
	parts := []part{
		{"vcpu", series.vcpu, "h", ofSeries, float64(s.VCPUs) * shapePriceHoursPerMonth},
		{"memory", series.memory, "GiBy.h", ofSeries, s.MemoryGiB * shapePriceHoursPerMonth},
		{"disk", disk.capacity, "GiBy.mo", ofDisk, float64(s.DiskGiB)},
	}
	if s.DiskType == hyperdiskBalanced {
		if extra := iops - hyperdiskBaselineIOPS; extra > 0 {
			parts = append(parts, part{"iops", disk.iops, "mo", ofDisk, float64(extra)})
		}
		if extra := mibps - hyperdiskBaselineMiBps; extra > 0 {
			parts = append(parts, part{"throughput", disk.throughput, "mo", ofDisk, float64(extra)})
		}
	}
	if s.DataCacheGiB > 0 {
		parts = append(parts, part{"data_cache", series.dataCache, "GiBy.mo", ofSeries, s.DataCacheGiB})
	}
	out := shapeRegionPrice{Region: region}
	var regional, zonal shapePriceBreakdown
	for _, side := range []struct {
		availability string
		sum          *shapePriceBreakdown
	}{{catalogRegional, &regional}, {catalogZonal, &zonal}} {
		for _, p := range parts {
			r, err := ix.rate(region, side.availability, p.description, p.unit, "the "+p.component+" "+p.of)
			if err != nil {
				return out, err
			}
			usd := p.quantity * r.UnitPriceUSD
			side.sum.add(p.component, usd)
			out.SKUs = append(out.SKUs, shapeSKUUse{Component: p.component, Availability: side.availability, catalogRate: r, Quantity: p.quantity, MonthlyUSD: cents(usd)})
		}
	}
	committed := func(share float64) shapePriceBreakdown {
		b := regional
		b.Compute *= 1 - share
		b.Memory *= 1 - share
		return b
	}
	out.MonthlyUSD = shapeMonthlyUSD{
		Regional: inCents(regional), Zonal: inCents(zonal),
		Committed1Y: inCents(committed(committedDiscount1Y)), Committed3Y: inCents(committed(committedDiscount3Y)),
	}
	return out, nil
}

// add puts usd of component on the figure of b that sums it.
func (b *shapePriceBreakdown) add(component string, usd float64) {
	switch component {
	case "vcpu":
		b.Compute += usd
	case "memory":
		b.Memory += usd
	case "disk":
		b.Storage += usd
	case "iops", "throughput":
		b.IOPSThroughput += usd
	case "data_cache":
		b.DataCache += usd
	}
}

// inCents totals b and rounds each figure to the cent, the total from the unrounded parts.
func inCents(b shapePriceBreakdown) shapePriceBreakdown {
	total := b.Compute + b.Memory + b.Storage + b.IOPSThroughput + b.DataCache
	return shapePriceBreakdown{
		Compute: cents(b.Compute), Memory: cents(b.Memory), Storage: cents(b.Storage),
		IOPSThroughput: cents(b.IOPSThroughput), DataCache: cents(b.DataCache), Total: cents(total),
	}
}

func cents(usd float64) float64 { return math.Round(usd*100) / 100 }
