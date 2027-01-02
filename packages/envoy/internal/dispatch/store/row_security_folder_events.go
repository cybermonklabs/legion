package store

import "slices"

// folderEventTypes are the events of a write of an issue's folders. Each is its issue's, and names only that issue's
// folders and documents. A file older than folderEventsMigration renders the registry without them (beforeFolderEvents).
var folderEventTypes = []string{"artifact.placed", "folder.created", "folder.moved", "folder.removed", "folder.renamed"}

const folderEventsMigration = "20270102131604_events_folder_judged"

func judgedBeforeFolderEvents() []string {
	return slices.DeleteFunc(slices.Clone(judgedEventTypes), func(kind string) bool { return slices.Contains(folderEventTypes, kind) })
}
