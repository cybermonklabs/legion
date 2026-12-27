package dbgaugetest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

const gib = int64(1) << 30

// RefuseBar is the load bar the refusing capture is judged at, in place of the default 0.6:
// production ran 0.21 and 0.12 of its 32 cores in the two captures, so no capture of it refuses at
// the default bar, and production is not loaded to make one. At 0.2 × 32 = 6.4 cores, the
// capture's 3.89 busy cores and a 4-worker build's 5 are refused, while utilization read as a
// percentage, 0.04 busy cores, would be admitted.
const RefuseBar = 0.2

// HandRead is the reading a person read from the capture's files, with jq as testdata/README.md
// records, field by field as the rebuild guards define each, never through the gauge's decoder.
func HandRead(t testing.TB, capture string) dbgauge.Reading {
	t.Helper()
	switch capture {
	case Admit:
		return dbgauge.Reading{
			// disk-quota-page-1.json's newest point (08:04:02Z), 913013764096 (850.31 GiB), is
			// below instance.json's settings.dataDiskSizeGb, 864 GiB (927712935936).
			ProvisionedBytes: 913013764096,
			// Less disk-bytes_used-page-1.json's newest point (08:04:02Z), 674261413888.
			FreeBytes: 913013764096 - 674261413888,
			// MIN(5 + 850.31 / 25, 25) GiB: 25 GiB.
			ReserveBytes: 25 * gib,
			// settings.storageAutoResize true and storageAutoResizeLimit "0", no limit: up to
			// Cloud SQL's largest disk, 65536 GB, from 864.
			GrowableBytes: (65536 - 864) * gib,
			// settings.tier db-custom-32-212992.
			CurrentCores: 32,
			// The 13 utilization points of cpu-utilization-page-1.json and -page-2.json, each
			// times the reserved_cores point of its minute (32 in each), averaged.
			BusyCores: 6.866541718124323,
			// The newest utilization point with a reserved_cores point of its minute.
			NewestSample: time.Date(2026, 12, 17, 8, 4, 2, 0, time.UTC),
			// capture.json's captured_at.
			ReadAt: time.Date(2026, 12, 17, 8, 6, 2, 0, time.UTC),
		}
	case Refuse:
		return dbgauge.Reading{
			// disk-quota-page-1.json's newest point (08:18:45Z), 913013764096, below the
			// settings' 864 GiB.
			ProvisionedBytes: 913013764096,
			// Less disk-bytes_used-page-1.json's newest point (08:18:45Z), 674409873408.
			FreeBytes:     913013764096 - 674409873408,
			ReserveBytes:  25 * gib,
			GrowableBytes: (65536 - 864) * gib,
			CurrentCores:  32,
			// The 14 utilization points of both pages, each times its minute's 32 reserved
			// cores, averaged.
			BusyCores:    3.894359241856416,
			NewestSample: time.Date(2026, 12, 17, 8, 18, 45, 0, time.UTC),
			ReadAt:       time.Date(2026, 12, 17, 8, 19, 45, 0, time.UTC),
		}
	}
	t.Fatalf("no hand-read reading of the capture %q", capture)
	return dbgauge.Reading{}
}

// PassingReading is a reading that passes every rebuild guard at the default settings, its newest
// sample at now: 700 GiB of 1 TiB free, which less the 25 GiB reserve covers a rebuild of an index
// of up to 337.5 GiB at the default disk factor (2.0 times the index); 4 busy cores of 32, well
// under the bar of 0.6 × 32 with a 4-worker build's 5 cores beside them; and nothing growable.
func PassingReading(now time.Time) dbgauge.Reading {
	const provisioned = 1024 * gib
	return dbgauge.Reading{
		ProvisionedBytes: provisioned,
		FreeBytes:        700 * gib,
		ReserveBytes:     dbgauge.ReserveBytes(provisioned),
		CurrentCores:     32,
		BusyCores:        4,
		NewestSample:     now,
		ReadAt:           now,
	}
}
