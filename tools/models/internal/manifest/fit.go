package manifest

// Runner is a machine a deep leg runs on: its CPUs, its memory and its job's time limit.
type Runner struct{ CPUs, MemoryGiB, LimitMinutes int }

// HostedRunner is GitHub's hosted arm64 runner, which runs the deep legs.
var HostedRunner = Runner{CPUs: 4, MemoryGiB: 15, LimitMinutes: 360}

const (
	TranspileHeapGiB = 2
	TLCOverheadGiB   = 0.25
	SetupMinutes     = 15
)

// FitResult is the fit rule's reading of one leg on one runner.
type FitResult struct {
	Jobs         int
	WorstMinutes float64
	HeapGiB      float64
	Fits         bool
	Reason       string
}

// Fit gives the largest --jobs at which the leg fits r, or the terms that break.
func Fit(m Model, depth, leg string, r Runner) FitResult {
	panic("manifest.Fit: contract stub, replaced by the fit lane")
}

// FitAt reads the leg on r at --jobs jobs alone.
func FitAt(m Model, depth, leg string, r Runner, jobs int) FitResult {
	panic("manifest.FitAt: contract stub, replaced by the fit lane")
}
