package main

import (
	_ "embed"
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
)

// loadgen shape-price: a Cloud SQL instance shape's monthly list price, zonal and regional side by
// side, from its settings or from a CPU target it sizes a db-custom tier for, and a rates file read
// from Google's pricing page. A run's scratch instance is zonal while production's is regional, so
// every shape is priced both ways.

// shapePriceDefaultRatesName is the committed rates file shape-price reads when -rates is empty;
// the binary carries it, so the judge's pod prices a shape from any working directory.
const shapePriceDefaultRatesName = "cloudsql-prices-us-west1-2026-12.json"

//go:embed cloudsql-prices-us-west1-2026-12.json
var shapePriceDefaultRates []byte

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

// cloudSQLRates is the rates file. Each figure carries its unit, which priceShape holds to the
// unit its arithmetic assumes, so a figure entered per month where an hourly one belongs is
// refused rather than priced.
type cloudSQLRates struct {
	Region  string `json:"region"`
	ReadOn  string `json:"read_on"`
	Sources []struct {
		URL string `json:"url"`
	} `json:"sources"`
	HoursPerMonth struct {
		Value float64 `json:"value"`
	} `json:"hours_per_month"`
	Series       map[string]rateSeries      `json:"series"`
	Storage      map[string]rateStorage     `json:"storage"`
	MachineTypes map[string]rateMachineType `json:"machine_types"`
	CustomTier   *rateCustomTier            `json:"custom_tier"`
}

// rateCustomTier is what a db-custom tier may be in the rates file's region, which a sizing keeps
// to.
type rateCustomTier struct {
	Series             string  `json:"series"`
	MaxVCPUs           int     `json:"max_vcpus"`
	MemoryGBPerVCPUMin float64 `json:"memory_gb_per_vcpu_min"`
	MemoryGBPerVCPUMax float64 `json:"memory_gb_per_vcpu_max"`
	MemoryMultipleMB   int     `json:"memory_multiple_mb"`
	MemoryMinMB        int     `json:"memory_min_mb"`
}

// ratePair is one figure, zonal and regional (the pricing page's HA price).
type ratePair struct {
	Zonal    float64 `json:"zonal"`
	Regional float64 `json:"regional"`
	Unit     string  `json:"unit"`
}

type rateSeries struct {
	Edition   string    `json:"edition"`
	VCPU      *ratePair `json:"vcpu"`
	Memory    *ratePair `json:"memory"`
	DataCache *ratePair `json:"data_cache"`
}

type rateStorage struct {
	Capacity               *ratePair `json:"capacity"`
	IOPS                   *ratePair `json:"iops"`
	Throughput             *ratePair `json:"throughput"`
	BaselineIOPS           int64     `json:"baseline_iops"`
	BaselineThroughputMBps int64     `json:"baseline_throughput_mbps"`
}

// rateMachineType is a predefined tier's size, which its name does not carry.
type rateMachineType struct {
	Series       string  `json:"series"`
	VCPUs        int     `json:"vcpus"`
	MemoryGiB    float64 `json:"memory_gib"`
	DataCacheGiB float64 `json:"data_cache_gib"`
}

// The units priceShape's arithmetic assumes of each figure.
const (
	unitVCPUHour       = "USD per vCPU hour"
	unitGiBHour        = "USD per GiB hour"
	unitGiBMonth       = "USD per GiB month"
	unitIOPSMonth      = "USD per provisioned IOPS month above baseline_iops"
	unitThroughputMBps = "USD per provisioned MBps month above baseline_throughput_mbps"
)

// hyperdiskBalanced is the one disk type whose provisioned IOPS and throughput Cloud SQL bills.
const hyperdiskBalanced = "HYPERDISK_BALANCED"

// customTier is a db-custom tier: Enterprise's general-purpose series, or with N4- its N4 series,
// with its vCPUs and its memory in MiB.
var customTier = regexp.MustCompile(`^db-custom-(N4-)?(\d+)-(\d+)$`)

type shapePriceOut struct {
	Instance                  string  `json:"instance"`
	Region                    string  `json:"region"`
	Tier                      string  `json:"tier"`
	Edition                   string  `json:"edition"`
	Series                    string  `json:"series"`
	AvailabilityType          string  `json:"availability_type"`
	VCPUs                     int     `json:"vcpus"`
	MemoryGiB                 float64 `json:"memory_gib"`
	DiskType                  string  `json:"disk_type"`
	DiskGiB                   int64   `json:"disk_gib"`
	InstanceDiskGiB           int64   `json:"instance_disk_gib"`
	DiskPriced                string  `json:"disk_priced"`
	ProvisionedIOPS           int64   `json:"provisioned_iops"`
	ProvisionedThroughputMBps int64   `json:"provisioned_throughput_mbps"`
	DataCacheGiB              float64 `json:"data_cache_gib"`
	MonthlyUSD                struct {
		Zonal    shapePriceBreakdown `json:"zonal"`
		Regional shapePriceBreakdown `json:"regional"`
	} `json:"monthly_usd"`
	Basis  shapePriceBasis `json:"basis"`
	Sizing *shapeSizing    `json:"sizing,omitempty"`
}

// shapeSizing is why a sized tier is the tier it is.
type shapeSizing struct {
	CPUTarget   float64 `json:"cpu_target"`
	Utilization float64 `json:"utilization"`
	VCPUs       int     `json:"vcpus"`
	MemoryGiB   float64 `json:"memory_gib"`
	Rule        string  `json:"rule"`
}

// sizingUtilization is the share of its CPU a sized tier serves its target at: the judge's limit
// on the database's CPU p95, db.cpu.p95_1m.
const sizingUtilization = 0.65

// sizingMiBPerVCPU is the memory a vCPU of production's tier, db-custom-32-212992, which a sized
// tier keeps.
const sizingMiBPerVCPU = 212992 / 32

// cloudSQLMinDiskGB is the least data disk Cloud SQL takes (the Admin API's dataDiskSizeGb).
const cloudSQLMinDiskGB = 10

type shapePriceBreakdown struct {
	Compute        float64 `json:"compute"`
	Memory         float64 `json:"memory"`
	Storage        float64 `json:"storage"`
	IOPSThroughput float64 `json:"iops_throughput"`
	DataCache      float64 `json:"data_cache"`
	Total          float64 `json:"total"`
}

type shapePriceBasis struct {
	RatesFile     string   `json:"rates_file"`
	ReadOn        string   `json:"read_on"`
	Region        string   `json:"region"`
	HoursPerMonth float64  `json:"hours_per_month"`
	Sources       []string `json:"sources"`
}

func runShapePrice(args []string) error { return shapePriceCommand(args, os.Stdout, os.Stderr) }

func shapePriceCommand(args []string, stdout, stderr io.Writer) error {
	fs := newCommandFlagSet("shape-price", "", "")
	instanceFile := fs.String("instance", "", "the instance to price: the scratch tool's instance line (instance.json) or gcloud sql instances describe --format=json's output (this or -cpu-target)")
	cpuTarget := fs.Float64("cpu-target", 0, "size a db-custom tier in place of -instance: the CPU-seconds a second it must serve, which it serves at 65% of its vCPUs")
	storageGB := fs.Int64("storage-gb", 0, "with -cpu-target, the sized tier's PD-SSD in GB, at least 10 (required with -cpu-target)")
	name := fs.String("name", "sized", "with -cpu-target, the label the output names the sized tier by")
	diskGB := fs.Int64("disk-gb", 0, "with -instance, price this many GB of the instance's disk type in place of its own disk, at least 10: the disk the readings call for (Hyperdisk's IOPS and throughput stay the instance's)")
	ratesFile := fs.String("rates", "", "a rates file of the form of "+shapePriceDefaultRatesName+"; empty is that file, which the binary carries")
	out := fs.String("out", "", "where the JSON is written (default stdout)")
	fs.Usage = func() {
		w := fs.Output()
		_, _ = fmt.Fprintln(w, "usage: loadgen shape-price (-instance <instance.json> [-disk-gb <GB>] | -cpu-target <cpu-s/s> -storage-gb <GB> [-name <label>]) [-rates <rates.json>] [-out <file>]")
		_, _ = fmt.Fprintln(w, `Prices a Cloud SQL instance's shape a month at list price, zonal and regional side by side, from its
tier, edition, dataDiskType, dataDiskSizeGb, data cache and, on Hyperdisk Balanced,
dataDiskProvisionedIops and dataDiskProvisionedThroughput above the rates file's baseline. -instance
takes describe's output (settings nested, region given) or the scratch tool's instance line
(settings at the top level, dataCacheEnabled, the region taken from the zone), told apart by a
top-level tier; a whole number may be a JSON number or a string. A db-custom tier carries its vCPUs
and memory (MiB); any other tier's size and data cache come from the rates file's machine_types.
With -disk-gb the storage line prices that many GB of the instance's disk type in place of
dataDiskSizeGb: the disk the readings call for rather than the scratch instance's own.

-cpu-target sizes an Enterprise db-custom tier instead: the fewest vCPUs Cloud SQL takes (1, or an
even count up to the rates file's custom_tier max_vcpus) of which 65% covers the target, with
production's 6.5 GiB a vCPU (db-custom-32-212992) kept within Cloud SQL's memory bounds, on PD-SSD
of -storage-gb, priced as an instance of that tier is. A target past the largest tier is refused.

A shape that needs a figure the rates file lacks is refused, naming the figure, as is an instance of
another region than the rates file's or a tier of another edition than the instance's. Disk and
data cache sizes are priced as GiB. Writes the JSON and one summary line on stderr.

JSON fields:
  instance (the -name of a sized tier), region, tier, edition, series, availability_type (the
  instance's own; empty when sized), vcpus, memory_gib, disk_type, disk_gib (the size priced),
  instance_disk_gib (the instance's own), disk_priced (instance, -disk-gb or -storage-gb),
  provisioned_iops, provisioned_throughput_mbps, data_cache_gib; monthly_usd.zonal and
  monthly_usd.regional, each with compute, memory, storage, iops_throughput, data_cache and total,
  in USD a month; basis: rates_file, read_on, region, hours_per_month and sources (the rates file's
  source URLs); with -cpu-target,
  sizing: cpu_target, utilization, vcpus, memory_gib and rule.`)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	sizing := given["cpu-target"]
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case sizing && *instanceFile != "":
		return errors.New("-instance and -cpu-target are refused together: price an instance, or size a tier")
	case !sizing && (given["storage-gb"] || given["name"]):
		return errors.New("-storage-gb and -name go with -cpu-target")
	case !sizing && *instanceFile == "":
		return errors.New("-instance or -cpu-target is required: the instance to price, or the CPU target to size a tier for")
	case sizing && !(*cpuTarget > 0):
		return fmt.Errorf("-cpu-target must be above 0, not %g", *cpuTarget)
	case sizing && *storageGB < cloudSQLMinDiskGB:
		return fmt.Errorf("-storage-gb is required with -cpu-target, at least %d GB, the least data disk Cloud SQL takes; not %d", cloudSQLMinDiskGB, *storageGB)
	case sizing && given["disk-gb"]:
		return errors.New("-disk-gb goes with -instance; a sized tier's disk is -storage-gb")
	case given["disk-gb"] && *diskGB < cloudSQLMinDiskGB:
		return fmt.Errorf("-disk-gb must be at least %d GB, the least data disk Cloud SQL takes; not %d", cloudSQLMinDiskGB, *diskGB)
	}
	ratesName, ratesBytes := shapePriceDefaultRatesName+" (embedded)", shapePriceDefaultRates
	if *ratesFile != "" {
		var err error
		if ratesBytes, err = os.ReadFile(*ratesFile); err != nil {
			return err
		}
		ratesName = *ratesFile
	}
	var rates cloudSQLRates
	if err := json.Unmarshal(ratesBytes, &rates); err != nil {
		return fmt.Errorf("%s is not a rates file: %w", ratesName, err)
	}
	var inst cloudSQLDescribe
	var why *shapeSizing
	var err error
	if sizing {
		inst, why, err = sizeShape(*cpuTarget, *storageGB, *name, rates)
	} else {
		inst, err = readCloudSQLInstance(*instanceFile)
	}
	if err != nil {
		return err
	}
	price, err := priceShape(inst, rates, *diskGB)
	if err != nil {
		return err
	}
	price.Basis.RatesFile, price.Sizing = ratesName, why
	if sizing {
		price.DiskPriced = "-storage-gb"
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
	_, _ = fmt.Fprintf(stderr, "loadgen shape-price: %s %s (%s, %d vCPU, %g GiB, %s %d GiB, data cache %g GiB%s): $%.2f a month regional, $%.2f zonal, at %s's rates of %s\n",
		price.Instance, price.Tier, price.Edition, price.VCPUs, price.MemoryGiB, price.DiskType, price.DiskGiB, price.DataCacheGiB, sized,
		price.MonthlyUSD.Regional.Total, price.MonthlyUSD.Zonal.Total, price.Basis.Region, price.Basis.ReadOn)
	return nil
}

// sizeShape is the db-custom instance of the fewest vCPUs Cloud SQL takes whose sizingUtilization
// share covers target, with production's memory a vCPU kept within the rates file's custom_tier
// bounds, on PD-SSD of storageGB.
func sizeShape(target float64, storageGB int64, name string, rates cloudSQLRates) (cloudSQLDescribe, *shapeSizing, error) {
	ct := rates.CustomTier
	if ct == nil || ct.MaxVCPUs < 1 || ct.MemoryMultipleMB <= 0 || ct.MemoryGBPerVCPUMax <= 0 {
		return cloudSQLDescribe{}, nil, errors.New("the rates file names no custom_tier limits, which a sizing needs")
	}
	vcpus := 0
	// A db-custom tier takes 1 vCPU or an even count.
	for v := 1; v <= ct.MaxVCPUs; v = v/2*2 + 2 {
		if float64(v)*sizingUtilization >= target {
			vcpus = v
			break
		}
	}
	if vcpus == 0 {
		return cloudSQLDescribe{}, nil, fmt.Errorf("-cpu-target %g needs more than %d vCPUs at %g, the most a db-custom tier takes in %s",
			target, ct.MaxVCPUs, sizingUtilization, rates.Region)
	}
	step := float64(ct.MemoryMultipleMB)
	lowest := max(float64(ct.MemoryMinMB), math.Ceil(ct.MemoryGBPerVCPUMin*1024*float64(vcpus)/step)*step)
	highest := math.Floor(ct.MemoryGBPerVCPUMax*1024*float64(vcpus)/step) * step
	mib := min(max(math.Floor(float64(sizingMiBPerVCPU*vcpus)/step)*step, lowest), highest)
	inst := cloudSQLDescribe{Name: name, Region: rates.Region}
	inst.Settings.Tier = fmt.Sprintf("db-custom-%d-%d", vcpus, int64(mib))
	inst.Settings.Edition = rates.Series[ct.Series].Edition
	inst.Settings.DataDiskType = "PD_SSD"
	inst.Settings.DataDiskSizeGb = jsonInt64(storageGB)
	return inst, &shapeSizing{
		CPUTarget: target, Utilization: sizingUtilization, VCPUs: vcpus, MemoryGiB: mib / 1024,
		Rule: fmt.Sprintf("the fewest vCPUs a db-custom tier takes in %s (1, or an even count up to %d) of which %g covers cpu_target; "+
			"production's %d MiB a vCPU (db-custom-32-212992) within Cloud SQL's %g to %g GB a vCPU in steps of %d MB; PD-SSD",
			rates.Region, ct.MaxVCPUs, sizingUtilization, sizingMiBPerVCPU, ct.MemoryGBPerVCPUMin, ct.MemoryGBPerVCPUMax, ct.MemoryMultipleMB),
	}, nil
}

// priceShape prices inst's shape from rates, zonal and regional, its storage at diskGB of its disk
// type where diskGB is above 0, else at its own disk. Every figure the shape needs is checked
// before any is used, so a refusal names the first figure missing.
func priceShape(inst cloudSQLDescribe, rates cloudSQLRates, diskGB int64) (shapePriceOut, error) {
	s := inst.Settings
	out := shapePriceOut{
		Instance: inst.Name, Region: inst.Region, Tier: s.Tier, Edition: s.Edition, AvailabilityType: s.AvailabilityType,
		DiskType: s.DataDiskType, DiskGiB: int64(s.DataDiskSizeGb), InstanceDiskGiB: int64(s.DataDiskSizeGb), DiskPriced: "instance",
		ProvisionedIOPS: int64(s.DataDiskProvisionedIops), ProvisionedThroughputMBps: int64(s.DataDiskProvisionedThroughput),
		Basis: shapePriceBasis{ReadOn: rates.ReadOn, Region: rates.Region, HoursPerMonth: rates.HoursPerMonth.Value},
	}
	if diskGB > 0 {
		out.DiskGiB, out.DiskPriced = diskGB, "-disk-gb"
	}
	for _, src := range rates.Sources {
		out.Basis.Sources = append(out.Basis.Sources, src.URL)
	}
	if inst.Region != rates.Region {
		return out, fmt.Errorf("the instance is in %q, and the rates file prices %q", inst.Region, rates.Region)
	}
	hours := rates.HoursPerMonth.Value
	if hours <= 0 {
		return out, errors.New("the rates file names no hours_per_month")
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
	} else {
		mt, ok := rates.MachineTypes[s.Tier]
		if !ok {
			return out, fmt.Errorf("tier %q is no db-custom tier, and the rates file's machine_types do not hold it", s.Tier)
		}
		out.Series, out.VCPUs, out.MemoryGiB, cacheGiB = mt.Series, mt.VCPUs, mt.MemoryGiB, mt.DataCacheGiB
	}
	series, ok := rates.Series[out.Series]
	if !ok {
		return out, fmt.Errorf("the rates file has no series %q, tier %s's", out.Series, s.Tier)
	}
	if series.Edition != s.Edition {
		return out, fmt.Errorf("tier %s is of series %s, edition %s, and the instance's edition is %q", s.Tier, out.Series, series.Edition, s.Edition)
	}
	vcpu, err := needRate(series.VCPU, unitVCPUHour, "series "+out.Series+" vcpu")
	if err != nil {
		return out, err
	}
	memory, err := needRate(series.Memory, unitGiBHour, "series "+out.Series+" memory")
	if err != nil {
		return out, err
	}
	var dataCache ratePair
	if s.DataCacheConfig.DataCacheEnabled {
		if cacheGiB <= 0 {
			return out, fmt.Errorf("the instance's data cache is on, and the rates file names no data_cache_gib for tier %s", s.Tier)
		}
		if dataCache, err = needRate(series.DataCache, unitGiBMonth, "series "+out.Series+" data_cache"); err != nil {
			return out, err
		}
		out.DataCacheGiB = cacheGiB
	}

	disk, ok := rates.Storage[s.DataDiskType]
	if !ok {
		return out, fmt.Errorf("the rates file has no storage rate for disk type %q", s.DataDiskType)
	}
	capacity, err := needRate(disk.Capacity, unitGiBMonth, "storage "+s.DataDiskType+" capacity")
	if err != nil {
		return out, err
	}
	var extraIOPS, extraThroughput int64
	var iops, throughput ratePair
	if s.DataDiskType == hyperdiskBalanced {
		if s.DataDiskProvisionedIops > 0 && disk.BaselineIOPS <= 0 {
			return out, fmt.Errorf("the rates file names no storage %s baseline_iops", s.DataDiskType)
		}
		if s.DataDiskProvisionedThroughput > 0 && disk.BaselineThroughputMBps <= 0 {
			return out, fmt.Errorf("the rates file names no storage %s baseline_throughput_mbps", s.DataDiskType)
		}
		extraIOPS = max(0, int64(s.DataDiskProvisionedIops)-disk.BaselineIOPS)
		extraThroughput = max(0, int64(s.DataDiskProvisionedThroughput)-disk.BaselineThroughputMBps)
		if extraIOPS > 0 {
			if iops, err = needRate(disk.IOPS, unitIOPSMonth, "storage "+s.DataDiskType+" iops"); err != nil {
				return out, err
			}
		}
		if extraThroughput > 0 {
			if throughput, err = needRate(disk.Throughput, unitThroughputMBps, "storage "+s.DataDiskType+" throughput"); err != nil {
				return out, err
			}
		}
	}

	breakdown := func(pick func(ratePair) float64) shapePriceBreakdown {
		b := shapePriceBreakdown{
			Compute:        float64(out.VCPUs) * pick(vcpu) * hours,
			Memory:         out.MemoryGiB * pick(memory) * hours,
			Storage:        float64(out.DiskGiB) * pick(capacity),
			IOPSThroughput: float64(extraIOPS)*pick(iops) + float64(extraThroughput)*pick(throughput),
			DataCache:      out.DataCacheGiB * pick(dataCache),
		}
		b.Total = b.Compute + b.Memory + b.Storage + b.IOPSThroughput + b.DataCache
		return shapePriceBreakdown{
			Compute: cents(b.Compute), Memory: cents(b.Memory), Storage: cents(b.Storage),
			IOPSThroughput: cents(b.IOPSThroughput), DataCache: cents(b.DataCache), Total: cents(b.Total),
		}
	}
	out.MonthlyUSD.Zonal = breakdown(func(r ratePair) float64 { return r.Zonal })
	out.MonthlyUSD.Regional = breakdown(func(r ratePair) float64 { return r.Regional })
	return out, nil
}

// needRate is the figure r, refused by name when the rates file left it out or gives it in
// another unit than unit.
func needRate(r *ratePair, unit, name string) (ratePair, error) {
	switch {
	case r == nil:
		return ratePair{}, fmt.Errorf("the shape needs the rates file's %s rate, which it does not hold", name)
	case r.Unit != unit:
		return ratePair{}, fmt.Errorf("the rates file's %s rate is in %q, not %q", name, r.Unit, unit)
	}
	return *r, nil
}

func cents(usd float64) float64 { return math.Round(usd*100) / 100 }
