package store

// MaintenanceApplicationPrefix begins the application_name of every maintenance backend of this
// server: the freeze's VACUUM, a rebuild, the cycle's cleanup vacuum, a server-side index build,
// a leftover's drop and the meaning vector prewarm pass's own transactions. A repair gate leaves
// out a backend whose name begins with it (MaintenanceBackend); the lock watch's give-way cancels
// one that also holds the maintenance key, which the pass never takes.
const MaintenanceApplicationPrefix = "dispatch-maintenance:"

const (
	MaintenanceFreezeApplication       = MaintenanceApplicationPrefix + "freeze"
	MaintenanceReindexApplication      = MaintenanceApplicationPrefix + "reindex"
	MaintenanceCleanupApplication      = MaintenanceApplicationPrefix + "cleanup"
	MaintenanceIndexBuildApplication   = MaintenanceApplicationPrefix + "index-build"
	MaintenanceLeftoverDropApplication = MaintenanceApplicationPrefix + "leftover-drop"
	// MeaningVectorPassApplicationName names the meaning vector prewarm pass's own transactions:
	// its partition and row prewarms, and its marks, deletes and wants of a dirty partition's rows
	// (CleanMeaningVectorPartition). None of them writes an embeddings row or a copy, so the owner
	// repair's wait for older transactions leaves them out as it leaves out every maintenance
	// backend (meaningVectorRepairWaitsFor).
	MeaningVectorPassApplicationName = MaintenanceApplicationPrefix + "meaning-vector-pass"
)

// MaintenanceBackend is the condition, over pg_stat_activity a, of a maintenance backend of this
// login in this database. The prefix holds no LIKE wildcard.
const MaintenanceBackend = `a.datname = pg_catalog.current_database() and a.usename = current_user
	and a.application_name like '` + MaintenanceApplicationPrefix + `%'`
