package dbgauge

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeGaugeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestTheFixedGaugeReadsItsFileAtEachRead: each Read decodes the file as it is then, so a test
// moves the reading by writing the file again. The free disk is the smaller of quota and settings
// less the used bytes, the reserve is that size's automatic increase threshold, and each sample
// ends its age before the Read.
func TestTheFixedGaugeReadsItsFileAtEachRead(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gauge.json")
	writeGaugeFile(t, path, `{"quota_bytes":107374182400,"settings_bytes":214748364800,"used_bytes":10737418240,
		"growable_bytes":1099511627776,"current_cores":16,
		"samples":[{"age":"3m","utilization":0.25,"reserved_cores":16},{"age":"1m","utilization":0.75,"reserved_cores":16}]}`)
	gauge := Fixed{Path: path}
	before := time.Now()
	reading, err := gauge.Read(context.Background())
	after := time.Now()
	if err != nil {
		t.Fatalf("Read = %v, want the file's reading", err)
	}
	if reading.ProvisionedBytes != 100*gib || reading.FreeBytes != 90*gib || reading.ReserveBytes != 9*gib || reading.GrowableBytes != 1024*gib {
		t.Errorf("disk = provisioned %d, free %d, reserve %d, growable %d, want 100, 90, 9 and 1024 GiB",
			reading.ProvisionedBytes, reading.FreeBytes, reading.ReserveBytes, reading.GrowableBytes)
	}
	if reading.CurrentCores != 16 || math.Abs(reading.BusyCores-8) > 1e-9 {
		t.Errorf("cores = current %v, busy %v, want 16 and 8 ((0.25 + 0.75) / 2 x 16)", reading.CurrentCores, reading.BusyCores)
	}
	if reading.ReadAt.Before(before) || reading.ReadAt.After(after) {
		t.Errorf("ReadAt = %v, want a moment of the Read, between %v and %v", reading.ReadAt, before, after)
	}
	if age := reading.ReadAt.Sub(reading.NewestSample); age != time.Minute {
		t.Errorf("the newest sample ends %v before the Read, want 1m, the youngest sample's age", age)
	}

	writeGaugeFile(t, path, `{"quota_bytes":107374182400,"used_bytes":96636764160,"current_cores":32,
		"samples":[{"age":"30s","utilization":0.5,"reserved_cores":32}]}`)
	reading, err = gauge.Read(context.Background())
	if err != nil {
		t.Fatalf("second Read = %v, want the rewritten file's reading", err)
	}
	if reading.FreeBytes != 10*gib || reading.CurrentCores != 32 || math.Abs(reading.BusyCores-16) > 1e-9 || reading.GrowableBytes != 0 {
		t.Errorf("second reading = %+v, want free 10 GiB, 32 current cores, 16 busy and nothing growable: the gauge must read its file at each Read", reading)
	}
}

// TestTheFixedGaugeAnswersItsError: a file whose error is set answers that error and no reading,
// and so do a file with no sample, which is a failed reading and never zero busy cores, and a file
// that is not there.
func TestTheFixedGaugeAnswersItsError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	failing := filepath.Join(dir, "failing.json")
	writeGaugeFile(t, failing, `{"quota_bytes":107374182400,"used_bytes":1,"current_cores":16,
		"samples":[{"age":"1m","utilization":0.1,"reserved_cores":16}],"error":"timeSeries.list answered 403"}`)
	if reading, err := (Fixed{Path: failing}).Read(context.Background()); err == nil || !strings.Contains(err.Error(), "timeSeries.list answered 403") {
		t.Errorf("Read of a file with an error = %+v, %v, want that error", reading, err)
	}
	empty := filepath.Join(dir, "empty.json")
	writeGaugeFile(t, empty, `{"quota_bytes":107374182400,"used_bytes":1,"current_cores":16,"samples":[]}`)
	if reading, err := (Fixed{Path: empty}).Read(context.Background()); err == nil {
		t.Errorf("Read of a file with no sample = %+v, nil, want an error", reading)
	}
	if reading, err := (Fixed{Path: filepath.Join(dir, "absent.json")}).Read(context.Background()); err == nil {
		t.Errorf("Read of an absent file = %+v, nil, want an error", reading)
	}
}
