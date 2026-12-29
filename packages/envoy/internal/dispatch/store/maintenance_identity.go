package store

// MaintenanceIndexBuildApplication is the application_name of each session in which the store
// builds, drops or renames an index. The session takes it once it holds its advisory key and closes
// its connection at its end, so no pool hands out a connection that has it.
//
// The reads that wait for each open transaction that may write an event pass over a session that has
// it and one of indexBuildKeys (textVersionsOpenWritersQuery), so nothing that writes an event may
// be sent on such a session.
const MaintenanceIndexBuildApplication = "dispatch-maintenance:index-build"
