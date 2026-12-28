package pgmigrate

// BuildSettings are the memory and parallel workers an HNSW IndexBuild runs with. The meaning graph
// builder gives each graph build the memory its row count needs (IndexBuild.Settings).
type BuildSettings struct {
	MaintenanceWorkMem string // a PostgreSQL size; "" keeps indexBuildSettings' rule
	ParallelWorkers    int    // max_parallel_maintenance_workers, 0 to 8
}

const maxBuildWorkers = 8
