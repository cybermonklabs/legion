package pgmigrate

// BuildSettings are the memory and parallel workers an HNSW IndexBuild runs with. The meaning graph
// builder gives each graph build the memory its row count needs (IndexBuild.Settings).
type BuildSettings struct {
	MaintenanceWorkMem string
	ParallelWorkers    int
}

const maxBuildWorkers = 8
