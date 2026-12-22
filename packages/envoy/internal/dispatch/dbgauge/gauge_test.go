package dbgauge

import (
	"math"
	"testing"
	"time"
)

const gib = int64(1) << 30

// TestSummarizeMultipliesEachSampleByItsOwnReservedCores: the busy cores are the mean of each
// sample's utilization times that sample's own reserved cores, so a window that spans a resize
// counts each minute at the cores the instance had then. Samples of 40% at 32 reserved cores
// average 12.8 busy cores; the same samples read against 16 cores, the tier after a resize down,
// would give 6.4, which is wrong. The newest sample is the latest end, whatever the order.
func TestSummarizeMultipliesEachSampleByItsOwnReservedCores(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	samples := []Sample{
		{End: at.Add(-2 * time.Minute), Utilization: 0.4, ReservedCores: 32},
		{End: at, Utilization: 0.4, ReservedCores: 32},
		{End: at.Add(-time.Minute), Utilization: 0.4, ReservedCores: 32},
	}
	busy, newest, err := Summarize(samples)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(busy-12.8) > 1e-9 {
		t.Errorf("busy cores = %v, want 12.8 (0.4 x 32 in each sample); 6.4 would read them against 16 cores", busy)
	}
	if !newest.Equal(at) {
		t.Errorf("newest sample = %v, want %v", newest, at)
	}
	resized := []Sample{
		{End: at.Add(-time.Minute), Utilization: 0.5, ReservedCores: 32},
		{End: at, Utilization: 0.5, ReservedCores: 16},
	}
	if busy, _, err := Summarize(resized); err != nil || math.Abs(busy-12) > 1e-9 {
		t.Errorf("busy cores across a resize = %v, %v, want 12 ((16 + 8) / 2): the mean utilization times the newest sample's cores would give 8", busy, err)
	}
}

// TestAnEmptyWindowIsAnError: a window with no sample is a failed reading, never zero busy cores.
func TestAnEmptyWindowIsAnError(t *testing.T) {
	t.Parallel()
	for name, samples := range map[string][]Sample{"nil": nil, "empty": {}} {
		if busy, newest, err := Summarize(samples); err == nil {
			t.Errorf("Summarize of a %s window = %v, %v, nil, want an error", name, busy, newest)
		}
	}
}

// TestProvisionedIsTheSmallerOfQuotaAndSettings: Cloud Monitoring's disk quota and the Admin API's
// configured disk size can differ after a resize (production read a quota of 850.31 GiB against
// 864 GiB configured), and free disk is counted from the smaller; settings of 0, which a fixed
// gauge's file that names none leaves, take the quota alone. A quota of 0 is no reading of the
// disk, an error, whatever the settings say.
func TestProvisionedIsTheSmallerOfQuotaAndSettings(t *testing.T) {
	t.Parallel()
	readGiB := 850.31
	quota := int64(readGiB * float64(gib))
	for _, row := range []struct {
		quota, settings, want int64
	}{
		{quota, 864 * gib, quota},
		{864 * gib, quota, quota},
		{quota, 0, quota},
	} {
		if got, err := Provisioned(row.quota, row.settings); err != nil || got != row.want {
			t.Errorf("Provisioned(%d, %d) = %d, %v, want %d", row.quota, row.settings, got, err, row.want)
		}
	}
	for _, settings := range []int64{864 * gib, 0} {
		if got, err := Provisioned(0, settings); err == nil {
			t.Errorf("Provisioned(0, %d) = %d, nil, want an error: a quota of 0 is no reading", settings, got)
		}
	}
}

// TestTheReserveIsTheAutomaticIncreaseThreshold: the disk Cloud SQL keeps free is its automatic
// storage increase's threshold, MIN(5 + provisioned GB / 25, 25) GB.
func TestTheReserveIsTheAutomaticIncreaseThreshold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ provisioned, want int64 }{
		{100 * gib, 9 * gib},
		{1000 * gib, 25 * gib},
		{500 * gib, 25 * gib},
		{10 * gib, 5*gib + 10*gib/25},
	} {
		if got := ReserveBytes(row.provisioned); got != row.want {
			t.Errorf("ReserveBytes(%d GiB) = %d, want %d", row.provisioned/gib, got, row.want)
		}
	}
}
