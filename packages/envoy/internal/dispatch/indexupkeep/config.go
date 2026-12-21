package indexupkeep

import (
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
)

// Config is the upkeep's configuration, which the server's settings fill. A field documented with a
// zero default takes that default where it is zero.
type Config struct {
	Tables []namedtables.Match
	// CPUBar is the load guard's bar, a fraction in (0, 1]; 0 = DefaultCPUBar.
	CPUBar float64
	// BuildWorkers is every build's max_parallel_maintenance_workers: 0 (no workers) or 2 to 4.
	BuildWorkers int
	// BuildMemory is every build's maintenance_work_mem in PostgreSQL units, and BuildMemoryBytes
	// the same in bytes; New fills whichever is missing, and both missing are DefaultBuildMemory.
	BuildMemory      string
	BuildMemoryBytes int64
	// DiskFactor is the disk guard's need of a rebuild as a multiple of the index's present size;
	// 0 = DefaultDiskFactor.
	DiskFactor float64
	// RestartWindow is how long after its last rebuild a cycle whose cleanup has not started starts
	// again.
	RestartWindow time.Duration
	// CycleDeadline is how long after it became due a cycle may run before the overdue warning,
	// which the deployment's alert matches, is logged at each pass; the cycle runs on to its
	// cleanup. The want cuts read it too (wantCut): from half of it the cycle takes every turn, and a
	// want starts only where its recorded duration leaves the cycle's recorded remainder room before
	// it.
	CycleDeadline time.Duration
	// FailingAge is the telemetry warning's age, from the gauge's last good reading or its first pass.
	FailingAge time.Duration
	// Interval is a test override of the loop's cadence; 0 = Interval.
	Interval time.Duration
	// RebuildWait is a rebuild's lock_timeout; 0 = RebuildWait.
	RebuildWait time.Duration
	// OptionWait is an option change's lock wait; 0 = OptionWait.
	OptionWait time.Duration
	// FreezeThreshold is the freezing guard's age; 0 = the server's autovacuum_freeze_max_age less
	// hnswfreeze.Margin, as the freeze takes it.
	FreezeThreshold int64
	// NearLimit is the near-limit age, absolute; 0 = hnswfreeze.FreezeMaxAge − NearLimitMargin.
	NearLimit int64
	// ExtraRetired is a test hook: names treated as retired beside store.RetiredIndexes().
	ExtraRetired []string
	// NoPasses is a test hook: the process stamps the tables its setting names and makes no pass,
	// as a server does whose ticks never come first in a pass's period.
	NoPasses bool
}

const (
	// NearLimitMargin is how far below autovacuum_freeze_max_age the upkeep cancels a running
	// rebuild, whose snapshot holds back the freeze: about a day and a half at 16M transaction IDs a
	// day.
	NearLimitMargin int64 = 25_000_000
	// RebuildWait is a rebuild's lock_timeout.
	RebuildWait = time.Hour
	// OptionWait is an option change's lock wait.
	OptionWait = 30 * time.Second
	// LoadFreshness is the age past which the load guard refuses a reading's newest sample.
	LoadFreshness = 6 * time.Minute
	// NamedSettle is how long after a process last stamped a recorded table (stamp) a pass may take
	// it as named by no server, reset its option and forget it. Every process whose setting names
	// the table stamps it every Interval while it runs, however long a roll lasts, so this only has
	// to stay well above that interval.
	NamedSettle = 10 * time.Minute
)

const (
	DefaultCPUBar = 0.6
	// DefaultBuildWorkers and DefaultBuildMemory are the build setting: at 44 GiB the copy's cycle
	// took 97.1 min with 4 workers and 117.6 min with 2, and 5 statement cores beside production's
	// mean of 3.1 busy ones stay under 60% of its 32.
	DefaultBuildWorkers = 4
	DefaultBuildMemory  = "44GB"
	// DefaultDiskFactor covers a rebuild's measured disk: the new index (1.0 times the old), the
	// write-ahead log its build writes (0.87) and the table's growth over the build (0.1).
	DefaultDiskFactor = 2.0
	// DefaultRestartWindow is the delay after a cycle's last rebuild at which a delayed cleanup's
	// extra repair, about 0.41 h for each hour of delay, passes one rebuild window (2.4 h for the
	// copy's 60.3 min), rounded up.
	DefaultRestartWindow = 3 * time.Hour
	DefaultCycleDeadline = 20 * time.Hour
	DefaultFailingAge    = time.Hour
)

// BuildMemoryCeiling is the most build memory configuration takes while builds have workers:
// 44 GiB, below the 47 GiB the production tier's shared-memory segment allowed and the 47.25 GiB
// it refused, which keeps about 3 GiB for the other shared-memory users of the instance at the
// same time. A build with no workers takes no shared-memory segment.
const BuildMemoryCeiling int64 = 44 << 30

// maxMemoryKB is PostgreSQL's largest maintenance_work_mem, in kB.
const maxMemoryKB = 2147483647

var memoryPattern = regexp.MustCompile(`^([0-9]+)(kB|MB|GB|TB)$`)

// memoryUnits is each unit memoryPattern takes, in kB: PostgreSQL's units are 1024-based.
var memoryUnits = map[string]int64{"kB": 1, "MB": 1 << 10, "GB": 1 << 20, "TB": 1 << 30}

// ParseMemory reads a size as PostgreSQL writes maintenance_work_mem: a whole number followed at
// once by kB, MB, GB or TB, 1024-based, at most 2147483647kB. It answers bytes.
func ParseMemory(raw string) (int64, error) {
	parts := memoryPattern.FindStringSubmatch(raw)
	if parts == nil {
		return 0, fmt.Errorf("the build memory %q is no PostgreSQL size: write a whole number and kB, MB, GB or TB, such as 44GB", raw)
	}
	number, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || number > maxMemoryKB/memoryUnits[parts[2]] {
		return 0, fmt.Errorf("the build memory %q is more than PostgreSQL's largest maintenance_work_mem, %dkB", raw, int64(maxMemoryKB))
	}
	return number * memoryUnits[parts[2]] << 10, nil
}

// ValidateBuildMemory refuses a build memory that is not positive or is more than PostgreSQL's
// largest maintenance_work_mem and, while builds have workers (workers > 0), one above
// BuildMemoryCeiling. With no workers a build takes no shared-memory segment.
func ValidateBuildMemory(bytes int64, workers int) error {
	switch {
	case bytes <= 0:
		return fmt.Errorf("the build memory is %d bytes; it must be positive", bytes)
	case bytes > maxMemoryKB<<10:
		return fmt.Errorf("the build memory is %d bytes, more than PostgreSQL's largest maintenance_work_mem, %dkB", bytes, int64(maxMemoryKB))
	case workers > 0 && bytes > BuildMemoryCeiling:
		return fmt.Errorf("the build memory is %d bytes, more than 44 GiB, with %d build workers: on the production tier a "+
			"parallel HNSW build's shared-memory segment of 47 GiB was allocated at 2 and 4 workers and one of 47.25 GiB "+
			"was refused with SQLSTATE 53100, and 44 GiB keeps about 3 GiB for the instance's other shared-memory users", bytes, workers)
	}
	return nil
}
