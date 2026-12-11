package graphstore

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// KindFolder and SupertagFolder name a folder node of an issue. Folders hold a UUID id,
// belong to the issue's project, and carry fixed visibility project.
const (
	KindFolder     = "folder"
	SupertagFolder = "folder"
)

// Folder relation tuple kinds. Folders never use part_of, which WriteState walks on gone
// writes and which the stale-lens sweep walks.
const (
	TupleFolderOf = "folder_of"
	TupleInFolder = "in_folder"
)

// AttributeName is the name attribute stored on a folder node and stated as a value tuple.
const AttributeName = "name"

// FolderNode builds a live project-visible folder node carrying name, dated at and signed by who.
// Changed stays false so a write inside a going run never states changed_by_run on a folder,
// keeping folders invisible to graph_edges.
func FolderNode(id, project, name string, who model.Actor, at time.Time) Node {
	return Node{
		Kind:        KindFolder,
		ID:          id,
		Supertag:    SupertagFolder,
		Visibility:  VisibilityProject,
		State:       StateLive,
		Project:     project,
		Attributes:  FolderAttributes{Name: name},
		MadeAt:      at,
		MadeBy:      who,
		SourceEvent: NoEvent,
	}
}
