package indexupkeep

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

type Statement string

const (
	StatementRebuild       Statement = "rebuild"
	StatementCleanup       Statement = "cleanup"
	StatementCleanupVacuum Statement = "cleanup_vacuum"
)

type Guard string

const (
	GuardPause       Guard = "pause"
	GuardFreezing    Guard = "freezing"
	GuardOtherBuilds Guard = "other_builds"
	GuardGauge       Guard = "gauge"
	GuardLoad        Guard = "load"
	GuardDisk        Guard = "disk"
)

type GuardInput struct {
	Statement       Statement
	Paused          bool
	OldestAge       int64
	OldestName      string
	FreezeThreshold int64
	OtherBuilds     int
	Reading         *dbgauge.Reading
	GaugeErr        error
	Now             time.Time
	CPUBar          float64
	StatementCores  float64
	IndexBytes      int64
	NewIndexRatio   float64
	WALRatio        float64
	GrowthRatio     float64
}

type Admission struct {
	Admitted bool
	Guard    Guard
	Reading  map[string]any
}

func Admit(in GuardInput) Admission { return Admission{} }

func describe(a Admission) string { return "" }
