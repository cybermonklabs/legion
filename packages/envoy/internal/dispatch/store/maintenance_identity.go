package store

// MaintenanceApplicationPrefix begins the application_name of every maintenance backend of this
// server: the freeze's VACUUM, a rebuild, the cycle's cleanup vacuum, a server-side index build and
// a leftover's drop. A repair gate leaves out a backend whose name begins with it; the lock watch's
// give-way cancels one that also holds the maintenance key.
const MaintenanceApplicationPrefix = "dispatch-maintenance:"

const (
	MaintenanceFreezeApplication       = MaintenanceApplicationPrefix + "freeze"
	MaintenanceReindexApplication      = MaintenanceApplicationPrefix + "reindex"
	MaintenanceCleanupApplication      = MaintenanceApplicationPrefix + "cleanup"
	MaintenanceIndexBuildApplication   = MaintenanceApplicationPrefix + "index-build"
	MaintenanceLeftoverDropApplication = MaintenanceApplicationPrefix + "leftover-drop"
)

// MaintenanceBackend is the condition, over pg_stat_activity a, of a maintenance backend of this
// login in this database. The prefix holds no LIKE wildcard.
const MaintenanceBackend = `a.datname = pg_catalog.current_database() and a.usename = current_user
	and a.application_name like '` + MaintenanceApplicationPrefix + `%'`
