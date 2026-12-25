package dbgauge_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/dbgauge/dbgaugetest"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

const gib = int64(1) << 30

// TestAConnectionNameNamesProjectRegionAndInstance: DISPATCH_DATABASE_GAUGE names the instance by
// its connection name, <project>:<region>:<instance>, in the form infra/gcp's connectionNameRule
// takes, a domain-scoped project's domain included; anything else is refused naming the form.
func TestAConnectionNameNamesProjectRegionAndInstance(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][3]string{
		"example-project:us-central1:example-instance":                  {"example-project", "us-central1", "example-instance"},
		"example.com:example-project:europe-west4:db-1":                 {"example.com:example-project", "europe-west4", "db-1"},
		"project-123:asia-southeast1:a" + strings.Repeat("b", 96) + "9": {"project-123", "asia-southeast1", "a" + strings.Repeat("b", 96) + "9"},
	} {
		gauge, err := dbgauge.ParseConnectionName(name)
		if err != nil {
			t.Errorf("ParseConnectionName(%q): %v", name, err)
			continue
		}
		if got := [3]string{gauge.Project, gauge.Region, gauge.Instance}; got != want {
			t.Errorf("ParseConnectionName(%q) = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{
		"", "example-project:example-instance", "Example-project:us-central1:example-instance",
		"example-project:us-central1:Example-instance", "example-project:us-central1:example-instance:extra",
		"example-project:us-central1:", ":us-central1:example-instance", "example-project:central:example-instance",
		" example-project:us-central1:example-instance",
	} {
		if gauge, err := dbgauge.ParseConnectionName(name); err == nil || !strings.Contains(err.Error(), "<project>:<region>:<instance>") {
			t.Errorf("ParseConnectionName(%q) = %+v, %v, want a refusal naming the form", name, gauge, err)
		}
	}
}

// read reads the gauge, failing the test on an error.
func read(t *testing.T, gauge dbgauge.CloudSQL) dbgauge.Reading {
	t.Helper()
	reading, err := gauge.Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return reading
}

// sameReading fails the test for each field of got that is not the hand-read value; busy cores, a
// mean of products, within 1e-9 of it.
func sameReading(t *testing.T, got, want dbgauge.Reading) {
	t.Helper()
	for _, field := range []struct {
		name      string
		got, want int64
	}{
		{"ProvisionedBytes", got.ProvisionedBytes, want.ProvisionedBytes},
		{"FreeBytes", got.FreeBytes, want.FreeBytes},
		{"ReserveBytes", got.ReserveBytes, want.ReserveBytes},
		{"GrowableBytes", got.GrowableBytes, want.GrowableBytes},
	} {
		if field.got != field.want {
			t.Errorf("%s = %d, want %d (hand-read)", field.name, field.got, field.want)
		}
	}
	if got.CurrentCores != want.CurrentCores {
		t.Errorf("CurrentCores = %v, want %v (hand-read)", got.CurrentCores, want.CurrentCores)
	}
	if math.Abs(got.BusyCores-want.BusyCores) > 1e-9 {
		t.Errorf("BusyCores = %v, want %v (hand-read)", got.BusyCores, want.BusyCores)
	}
	if !got.NewestSample.Equal(want.NewestSample) {
		t.Errorf("NewestSample = %v, want %v (hand-read)", got.NewestSample, want.NewestSample)
	}
	if !got.ReadAt.Equal(want.ReadAt) {
		t.Errorf("ReadAt = %v, want %v (hand-read)", got.ReadAt, want.ReadAt)
	}
}

// decide is R8's verdict on reading, from indexupkeep.Admit, for a parallel rebuild at the
// default settings and bar: its cores and the default workers' beside the busy ones, and disk for
// a 45 GiB graph, about production's main graph, at the default disk factor (2.0 times the graph),
// judged at the reading's own time.
func decide(reading dbgauge.Reading, bar float64) string {
	return decideRead(reading, nil, bar)
}

// decideRead is decide on one Read's answer: a reading, or the gauge's error, which R8 takes as a
// missing or failed reading.
func decideRead(reading dbgauge.Reading, readErr error, bar float64) string {
	in := indexupkeep.GuardInput{
		Statement:       indexupkeep.StatementRebuild,
		OldestAge:       1_000_000,
		OldestName:      "public.t",
		FreezeThreshold: 150_000_000,
		Now:             reading.ReadAt,
		CPUBar:          bar,
		StatementCores:  1 + indexupkeep.DefaultBuildWorkers,
		IndexBytes:      45 * gib,
		DiskFactor:      indexupkeep.DefaultDiskFactor,
	}
	if readErr != nil {
		in.GaugeErr = readErr
	} else {
		in.Reading = &reading
	}
	if admission := indexupkeep.Admit(in); !admission.Admitted {
		return "refused by " + string(admission.Guard)
	}
	return "admitted"
}

// sameDecision fails the test when R8 decides the decoded reading otherwise than the hand-read
// one, or the hand-read one otherwise than want.
func sameDecision(t *testing.T, decoded, handRead dbgauge.Reading, bar float64, want string) {
	t.Helper()
	if hand := decide(handRead, bar); hand != want {
		t.Fatalf("the hand-read reading is %s at bar %v, want %s", hand, bar, want)
	}
	if got := decide(decoded, bar); got != want {
		t.Errorf("decision differs: the decoded reading is %s, the hand-read one %s", got, want)
	}
}

// TestTheCloudSQLGaugeDecodesTheAdmittingCapture: the gauge's reading of production's answers at a
// quiet hour is, field by field, what a person read from the same files, and R8 admits a rebuild
// on it, as on the hand-read values. Free disk counts from the 850.31 GiB quota, below the 864 GiB
// the settings still name after a resize.
func TestTheCloudSQLGaugeDecodesTheAdmittingCapture(t *testing.T) {
	t.Parallel()
	want := dbgaugetest.HandRead(t, dbgaugetest.Admit)
	got := read(t, dbgaugetest.Serve(t, dbgaugetest.Admit))
	sameReading(t, got, want)
	sameDecision(t, got, want, indexupkeep.DefaultCPUBar, "admitted")
}

// TestTheCloudSQLGaugeDecodesTheRefusingCapture: the later capture decodes to what a person read
// from it, and R8 refuses a rebuild on it by load at RefuseBar, as on the hand-read values; a
// decoder that took utilization for a percentage would admit it.
func TestTheCloudSQLGaugeDecodesTheRefusingCapture(t *testing.T) {
	t.Parallel()
	want := dbgaugetest.HandRead(t, dbgaugetest.Refuse)
	got := read(t, dbgaugetest.Serve(t, dbgaugetest.Refuse))
	sameReading(t, got, want)
	sameDecision(t, got, want, dbgaugetest.RefuseBar, "refused by load")
}

// recordingTransport records the query of each request it carries.
type recordingTransport struct {
	next    http.RoundTripper
	mu      sync.Mutex
	queries []string
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.queries = append(r.queries, req.URL.Query().Get("filter")+" pageToken="+req.URL.Query().Get("pageToken"))
	r.mu.Unlock()
	return r.next.RoundTrip(req)
}

// TestASecondPageOfOneSeriesIsRead: read with pageSize 10, each CPU series of the admitting capture
// comes in two pages, and the gauge asks for each second page with the token the first answered;
// its busy cores are the mean of all 13 samples, not of the first page's.
func TestASecondPageOfOneSeriesIsRead(t *testing.T) {
	t.Parallel()
	gauge := dbgaugetest.Serve(t, dbgaugetest.Admit)
	transport := &recordingTransport{next: gauge.Client.Transport}
	gauge.Client = &http.Client{Transport: transport}
	got := read(t, gauge)
	for _, metric := range []string{"database/cpu/utilization", "database/cpu/reserved_cores"} {
		asked := false
		for _, query := range transport.queries {
			asked = asked || strings.Contains(query, metric) && strings.HasSuffix(query, " pageToken=page-2")
		}
		if !asked {
			t.Errorf("the second page of %s was never asked for: %q", metric, transport.queries)
		}
	}
	if want := dbgaugetest.HandRead(t, dbgaugetest.Admit).BusyCores; math.Abs(got.BusyCores-want) > 1e-9 {
		t.Errorf("BusyCores = %v, want %v, the mean of both pages' 13 samples", got.BusyCores, want)
	}
}

// editCopy copies the capture and replaces old by new in one of its files, which must hold it.
func editCopy(t *testing.T, capture, file, old, new string) string {
	t.Helper()
	dir := dbgaugetest.CopyCapture(t, capture)
	path := filepath.Join(dir, file)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("%s of %s holds no %q", file, capture, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestReservedCoresComeFromEachSample: with the instance's tier made db-custom-16-106496 while each
// sample still reports 32 reserved cores, the busy cores stay each sample's utilization times its
// own 32 cores, 6.87, and the current cores are the tier's 16, so at the default bar (0.6 × 16 =
// 9.6) a 4-worker rebuild's 5 cores beside them are refused by load. A gauge that took the cores
// from the tier would read 3.43 busy cores and admit it.
func TestReservedCoresComeFromEachSample(t *testing.T) {
	t.Parallel()
	want := dbgaugetest.HandRead(t, dbgaugetest.Admit)
	want.CurrentCores = 16
	got := read(t, dbgaugetest.Serve(t, editCopy(t, dbgaugetest.Admit, "instance.json", `"tier": "db-custom-32-212992"`, `"tier": "db-custom-16-106496"`)))
	sameReading(t, got, want)
	sameDecision(t, got, want, indexupkeep.DefaultCPUBar, "refused by load")
}

// TestASampleWithoutItsMinutesReservedCoresIsLeftOut: Cloud SQL writes the two CPU series apart,
// and the newest minute of utilization may have no reserved_cores point yet. With the newest
// reserved_cores point (08:04:02Z) taken out, that minute's utilization counts for nothing: the
// busy cores are the mean of the 12 older samples, 7.07, and the newest sample is 08:03:02Z. With
// no reserved_cores point at all, the reading is an error, never zero busy cores.
func TestASampleWithoutItsMinutesReservedCoresIsLeftOut(t *testing.T) {
	t.Parallel()
	dir := dbgaugetest.CopyCapture(t, dbgaugetest.Admit)
	editPoints(t, filepath.Join(dir, "cpu-reserved_cores-page-1.json"), func(points []any) []any { return points[1:] })
	got := read(t, dbgaugetest.Serve(t, dir))
	if math.Abs(got.BusyCores-7.067801438139495) > 1e-9 || !got.NewestSample.Equal(time.Date(2026, 12, 17, 8, 3, 2, 0, time.UTC)) {
		t.Errorf("BusyCores %v and NewestSample %v, want 7.067801438139495 (the 12 older samples) and 08:03:02Z", got.BusyCores, got.NewestSample)
	}
	for _, file := range []string{"cpu-reserved_cores-page-1.json", "cpu-reserved_cores-page-2.json"} {
		editPoints(t, filepath.Join(dir, file), func([]any) []any { return []any{} })
	}
	reading, err := dbgaugetest.Serve(t, dir).Read(context.Background())
	if err == nil || reading != (dbgauge.Reading{}) || !strings.Contains(err.Error(), "database/cpu/reserved_cores") {
		t.Errorf("Read with no reserved_cores point = %+v, %v, want an error naming reserved_cores and no reading", reading, err)
	}
}

// editPoints rewrites the points of the one series of a timeSeries.list page.
func editPoints(t *testing.T, path string, edit func([]any) []any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var page map[string]any
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	series := page["timeSeries"].([]any)[0].(map[string]any)
	series["points"] = edit(series["points"].([]any))
	if data, err = json.Marshal(page); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestAMissingSeriesIsAnErrorNeverZero: a window with no utilization point, or no disk quota
// point, is a failed reading naming the metric, never zero busy cores or zero disk.
func TestAMissingSeriesIsAnErrorNeverZero(t *testing.T) {
	t.Parallel()
	for file, metric := range map[string]string{
		"cpu-utilization-page-1.json": "database/cpu/utilization",
		"disk-quota-page-1.json":      "database/disk/quota",
		"disk-bytes_used-page-1.json": "database/disk/bytes_used",
	} {
		dir := dbgaugetest.CopyCapture(t, dbgaugetest.Admit)
		if err := os.WriteFile(filepath.Join(dir, file), []byte(`{"unit": "1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		reading, err := dbgaugetest.Serve(t, dir).Read(context.Background())
		if err == nil || reading != (dbgauge.Reading{}) || !strings.Contains(err.Error(), metric) || !strings.Contains(err.Error(), "is not 0") {
			t.Errorf("Read with %s empty = %+v, %v, want an error naming %s and no reading", file, reading, err, metric)
		}
	}
}

// TestAForbiddenReadNamesTheStatus: an Admin API answer of 403 and a Cloud Monitoring answer of 404
// are each an error naming the read, its permission and the status, and no reading.
func TestAForbiddenReadNamesTheStatus(t *testing.T) {
	t.Parallel()
	for file, want := range map[string]struct {
		status int
		names  []string
	}{
		"instance.json":               {http.StatusForbidden, []string{"403", "cloudsql.instances.get", "lacks the permission"}},
		"disk-bytes_used-page-1.json": {http.StatusNotFound, []string{"404", "database/disk/bytes_used", "monitoring.timeSeries.list"}},
	} {
		dir := dbgaugetest.CopyAnswering(t, dbgaugetest.Admit, file, want.status)
		reading, err := dbgaugetest.Serve(t, dir).Read(context.Background())
		if err == nil || reading != (dbgauge.Reading{}) {
			t.Errorf("Read with %s answered %d = %+v, %v, want an error and no reading", file, want.status, reading, err)
			continue
		}
		for _, name := range want.names {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("Read with %s answered %d: %v, want it to name %q", file, want.status, err, name)
			}
		}
	}
}

// TestTheTierGivesTheCurrentCores: the current cores are the count the instance's tier names, for
// a custom tier of either form, an N4 one's included, and a performance-optimized tier; a tier that
// names no count the gauge reads is an error naming it, never a guess.
func TestTheTierGivesTheCurrentCores(t *testing.T) {
	t.Parallel()
	for tier, cores := range map[string]float64{"db-custom-32-212992": 32, "db-custom-2-7680": 2, "db-custom-N4-48-393216": 48, "db-perf-optimized-N-8": 8} {
		got := read(t, dbgaugetest.Serve(t, editCopy(t, dbgaugetest.Admit, "instance.json", `"tier": "db-custom-32-212992"`, `"tier": "`+tier+`"`)))
		if got.CurrentCores != cores {
			t.Errorf("tier %s: CurrentCores = %v, want %v", tier, got.CurrentCores, cores)
		}
	}
	for _, tier := range []string{"db-f1-micro", "db-n1-standard-4", "db-custom-0-3840", "db-custom-N4-0-4096", "db-custom-N2-4-16384", ""} {
		reading, err := dbgaugetest.Serve(t, editCopy(t, dbgaugetest.Admit, "instance.json", `"tier": "db-custom-32-212992"`, `"tier": "`+tier+`"`)).Read(context.Background())
		if err == nil || reading != (dbgauge.Reading{}) || !strings.Contains(err.Error(), `tier "`+tier+`"`) {
			t.Errorf("tier %q: Read = %+v, %v, want an error naming the tier", tier, reading, err)
		}
	}
}

// TestFreeDiskUsesTheSmallerOfQuotaAndSettings: production read a quota of 850.31 GiB against the
// 864 GiB its settings named after a resize, and free disk counts from the quota: a gauge that read
// the settings alone would over-count free disk by 13.69 GiB (14699171840 bytes). Where the
// settings name less than the quota, they count.
func TestFreeDiskUsesTheSmallerOfQuotaAndSettings(t *testing.T) {
	t.Parallel()
	const quota, used = 913013764096, 674261413888
	got := read(t, dbgaugetest.Serve(t, dbgaugetest.Admit))
	if got.ProvisionedBytes != quota || got.FreeBytes != quota-used {
		t.Errorf("ProvisionedBytes %d and FreeBytes %d, want the quota %d and %d", got.ProvisionedBytes, got.FreeBytes, int64(quota), int64(quota-used))
	}
	if overCount := 864*gib - used - got.FreeBytes; overCount != 14699171840 {
		t.Errorf("the settings alone would count %d bytes more free disk, want 14699171840 (13.69 GiB)", overCount)
	}
	got = read(t, dbgaugetest.Serve(t, editCopy(t, dbgaugetest.Admit, "instance.json", `"dataDiskSizeGb": "864"`, `"dataDiskSizeGb": "800"`)))
	if got.ProvisionedBytes != 800*gib || got.FreeBytes != 800*gib-used {
		t.Errorf("with 800 GiB in the settings: ProvisionedBytes %d and FreeBytes %d, want %d and %d", got.ProvisionedBytes, got.FreeBytes, 800*gib, 800*gib-used)
	}
}

// TestAQuotaOfZeroIsNoReading: R8 takes the smaller of the configured disk size and Cloud
// Monitoring's disk quota, so a quota that reads 0 is no reading of the disk, and R8 refuses the
// start as it refuses any missing or failed reading: the gauge answers an error naming
// database/disk/quota and no reading, never the configured 864 GiB alone. The control is the same
// capture with its real quota, 850.31 GiB, on which R8 admits the rebuild.
func TestAQuotaOfZeroIsNoReading(t *testing.T) {
	t.Parallel()
	dir := dbgaugetest.CopyCapture(t, dbgaugetest.Admit)
	control, controlErr := dbgaugetest.Serve(t, dir).Read(context.Background())
	if got := decideRead(control, controlErr, indexupkeep.DefaultCPUBar); got != "admitted" {
		t.Fatalf("control: the capture with its real quota is %s (%v), want admitted", got, controlErr)
	}
	editPoints(t, filepath.Join(dir, "disk-quota-page-1.json"), func(points []any) []any {
		for _, point := range points {
			point.(map[string]any)["value"] = map[string]any{"doubleValue": 0}
		}
		return points
	})
	reading, err := dbgaugetest.Serve(t, dir).Read(context.Background())
	if err == nil || reading != (dbgauge.Reading{}) || !strings.Contains(err.Error(), "database/disk/quota") {
		t.Errorf("Read with a quota of 0 = %+v, %v, want an error naming database/disk/quota and no reading", reading, err)
	}
	if got := decideRead(reading, err, indexupkeep.DefaultCPUBar); got != "refused by "+string(indexupkeep.GuardGauge) {
		t.Errorf("R8 on the capture with a quota of 0 is %s, want refused by %s", got, indexupkeep.GuardGauge)
	}
}

// TestGrowableBytesFollowTheAutoResizeLimit: what automatic storage increase could add is reported
// from the disk's 864 GiB up to its limit, up to Cloud SQL's largest disk (65536 GB) with no limit,
// and nothing when it is off or the limit is already reached; it changes no other field.
func TestGrowableBytesFollowTheAutoResizeLimit(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		old, new string
		want     int64
	}{
		"no limit":      {`"storageAutoResizeLimit": "0"`, `"storageAutoResizeLimit": "0"`, (65536 - 864) * gib},
		"limit 1000":    {`"storageAutoResizeLimit": "0"`, `"storageAutoResizeLimit": "1000"`, 136 * gib},
		"limit reached": {`"storageAutoResizeLimit": "0"`, `"storageAutoResizeLimit": "800"`, 0},
		"off":           {`"storageAutoResize": true`, `"storageAutoResize": false`, 0},
	} {
		got := read(t, dbgaugetest.Serve(t, editCopy(t, dbgaugetest.Admit, "instance.json", row.old, row.new)))
		want := dbgaugetest.HandRead(t, dbgaugetest.Admit)
		want.GrowableBytes = row.want
		t.Run(name, func(t *testing.T) { sameReading(t, got, want) })
	}
}
