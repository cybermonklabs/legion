package model

// ArchitectureSourceEventPayload is `settings.architecture_source.updated`: a project's architecture
// source as a save left it, or as it stood when it was removed.
type ArchitectureSourceEventPayload struct {
	Source  ArchitectureSource `json:"source"`
	Deleted bool               `json:"deleted"`
}

// ArchitectureSyncedEventPayload is `architecture.synced`: the commit a source's component notes were
// imported from, and how many components they hold.
type ArchitectureSyncedEventPayload struct {
	Repo       string `json:"repo"`
	Branch     string `json:"branch"`
	Commit     string `json:"commit"`
	Components int    `json:"components"`
}

// ArchitectureSyncFailedEventPayload is `architecture.sync_failed`: why a source could not be imported.
type ArchitectureSyncFailedEventPayload struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Error  string `json:"error"`
}

// ArchitectureSourceUpdated binds settings.architecture_source.updated writers and readers to its
// payload type.
var ArchitectureSourceUpdated = declareEventPayload[ArchitectureSourceEventPayload]("settings.architecture_source.updated")

// ArchitectureSynced binds architecture.synced writers and readers to its payload type.
var ArchitectureSynced = declareEventPayload[ArchitectureSyncedEventPayload]("architecture.synced")

// ArchitectureSyncFailed binds architecture.sync_failed writers and readers to its payload type.
var ArchitectureSyncFailed = declareEventPayload[ArchitectureSyncFailedEventPayload]("architecture.sync_failed")
