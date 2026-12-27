package store

// BuildFloor is the build floor this build stores for its server process (server_processes) and
// for the dashboard build it publishes (dashboard_builds). A row whose build stores none holds the
// column's default, 0.
const BuildFloor = 1
