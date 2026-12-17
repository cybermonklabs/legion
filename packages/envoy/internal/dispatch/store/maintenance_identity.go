package store

// MaintenanceApplicationPrefix begins the application_name of every maintenance backend of this
// server.
const MaintenanceApplicationPrefix = ""

const (
	MaintenanceFreezeApplication       = MaintenanceApplicationPrefix
	MaintenanceReindexApplication      = MaintenanceApplicationPrefix
	MaintenanceCleanupApplication      = MaintenanceApplicationPrefix
	MaintenanceIndexBuildApplication   = MaintenanceApplicationPrefix
	MaintenanceLeftoverDropApplication = MaintenanceApplicationPrefix
)

// MaintenanceBackend is the condition, over pg_stat_activity a, of a maintenance backend.
const MaintenanceBackend = ``
