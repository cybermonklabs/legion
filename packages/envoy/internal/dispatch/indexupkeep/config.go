package indexupkeep

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
)

// Config is the upkeep's configuration.
type Config struct {
	Tables             []namedtables.Match
	CPUBar             float64
	BuildWorkers       int
	BuildMemory        string
	BuildMemoryBytes   int64
	BytesPerElement    int64
	NewIndexRatio      float64
	WALRatio           float64
	GrowthRatio        float64
	RestartWindow      time.Duration
	OverdueAge         time.Duration
	FailingAge         time.Duration
	Interval           time.Duration
	RebuildWait        time.Duration
	OptionWait         time.Duration
	FreezeThreshold    int64
	NearLimit          int64
	ExtraRetired       []string
	CleanupVacuumBound time.Duration
}

const BuildMemoryCeiling int64 = 0

func ParseMemory(raw string) (int64, error) { return 0, nil }

func ValidateBuildMemory(bytes int64) error { return nil }
