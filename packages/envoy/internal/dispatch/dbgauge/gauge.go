// Package dbgauge reads the database instance's disk and CPU behind one interface, Gauge, so the
// index upkeep's guards judge one reading whatever answers it: the Cloud SQL gauge in a deployment,
// or a fixed file under the test hooks.
package dbgauge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Gauge answers one reading of the instance, or an error. A reading it cannot make whole is an
// error, never a zero: a guard that read zero busy cores from a missing series would admit a
// statement on a loaded instance.
type Gauge interface {
	Read(ctx context.Context) (Reading, error)
}

// Reading is what the guards judge.
type Reading struct {
	ProvisionedBytes int64     // the smaller of the newest database/disk/quota point and settings.dataDiskSizeGb × 2^30
	FreeBytes        int64     // ProvisionedBytes − the newest database/disk/bytes_used point
	ReserveBytes     int64     // MIN(5 + ProvisionedBytes / 2^30 / 25, 25) × 2^30: automatic increase's threshold
	GrowableBytes    int64     // what automatic storage increase could add later; reported, never counted
	CurrentCores     float64   // the Admin API instance's tier (db-custom-<cpus>-<mib>, db-custom-N4-<cpus>-<mib>, db-perf-optimized-N-<cpus>)
	BusyCores        float64   // mean over the window's samples of utilization × that sample's reserved cores
	NewestSample     time.Time // end time of the newest CPU sample
	ReadAt           time.Time
}

// Sample is one aligned CPU point of the window.
type Sample struct {
	End           time.Time
	Utilization   float64 // a fraction, 0..1
	ReservedCores float64
}

// Window is how far back the CPU samples of one reading reach.
const Window = 15 * time.Minute

// errNoSample is Summarize's answer for a window with no sample.
var errNoSample = errors.New("the CPU window holds no sample, so the busy cores are unknown")

// Summarize gives the mean, over samples, of each sample's utilization times that sample's own
// reserved cores, so a window that spans a resize counts each minute at the cores the instance had
// then, and the end of the newest sample. A window with no sample is an error, never zero busy cores.
func Summarize(samples []Sample) (busy float64, newest time.Time, err error) {
	if len(samples) == 0 {
		return 0, time.Time{}, errNoSample
	}
	var sum float64
	for _, sample := range samples {
		sum += sample.Utilization * sample.ReservedCores
		if sample.End.After(newest) {
			newest = sample.End
		}
	}
	return sum / float64(len(samples)), newest, nil
}

// Provisioned is the smaller of the disk quota Cloud Monitoring reads and the disk size the
// instance's settings hold, which differ after a resize. R8 takes the smaller of the two, so a quota
// of 0 or less is no reading of the disk: an error, never the settings alone. Settings of 0 leave
// the quota alone, as a fixed gauge's file that names no settings does; the Cloud SQL gauge refuses
// an instance whose settings carry no disk size before it reads the quota.
func Provisioned(quotaBytes, settingsBytes int64) (int64, error) {
	if quotaBytes <= 0 {
		return 0, fmt.Errorf("the disk quota reads %d bytes, which is no reading of the disk", quotaBytes)
	}
	if settingsBytes <= 0 {
		return quotaBytes, nil
	}
	return min(quotaBytes, settingsBytes), nil
}

// ReserveBytes is the disk Cloud SQL keeps free for a disk of provisionedBytes: its automatic
// storage increase's threshold, MIN(5 + provisioned GB / 25, 25) GB, in bytes of 2^30.
func ReserveBytes(provisionedBytes int64) int64 {
	return min(5<<30+provisionedBytes/25, 25<<30)
}
