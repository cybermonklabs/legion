package store

// MaintenanceApplicationPrefix begins the application_name of a maintenance backend.
const MaintenanceApplicationPrefix = "dispatch-maintenance:"

// MaintenanceBackend identifies a maintenance backend of this login in this database, over
// pg_stat_activity a. The prefix contains no LIKE wildcard.
const MaintenanceBackend = `a.datname = pg_catalog.current_database() and a.usename = current_user
	and a.application_name like '` + MaintenanceApplicationPrefix + `%'`
