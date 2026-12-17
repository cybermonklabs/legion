// Package dbgauge reads the database instance's disk and CPU behind one interface, Gauge, so the
// index upkeep's guards judge one reading whatever platform answers it.
package dbgauge

import (
	"context"
	"time"
)

// Gauge answers one reading of the instance, or an error. A reading it cannot make whole is an
// error, never a zero.
type Gauge interface {
	Read(ctx context.Context) (Reading, error)
}

// Reading is what the guards judge.
type Reading struct {
	ProvisionedBytes int64     // the smaller of the newest database/disk/quota point and settings.dataDiskSizeGb × 2^30
	FreeBytes        int64     // ProvisionedBytes − the newest database/disk/bytes_used point
	ReserveBytes     int64     // MIN(5 + ProvisionedBytes / 2^30 / 25, 25) × 2^30: automatic increase's threshold
	GrowableBytes    int64     // what automatic storage increase could add later; reported, never counted
	CurrentCores     float64   // the Admin API instance's tier (db-custom-<cpus>-<mib>, db-perf-optimized-N-<cpus>)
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

// Summarize gives the mean busy cores of samples and the end of the newest one.
func Summarize(samples []Sample) (busy float64, newest time.Time, err error) {
	return 0, time.Time{}, nil
}

// Provisioned is the smaller of the two disk sizes.
func Provisioned(quotaBytes, settingsBytes int64) int64 {
	return 0
}

// ReserveBytes is the disk Cloud SQL keeps free.
func ReserveBytes(provisionedBytes int64) int64 {
	return 0
}
