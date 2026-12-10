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

// OwnCreateEventSQL is the id of the artifacts row a's own create event, the artifact.created whose
// payload names the row, or null for a row that has none: a document no create recorded an event
// of (an issue's spec, which issue.created records, a conversation's file, whose owner records no
// event) and one made before Dispatch recorded artifact.created. An issue's document's event is its
// issue's, and a project's document's is its own (events.artifact_id), each read by the index that
// keys that owner's events (the events table's unique (issue_key, seq) and (artifact_id, seq)),
// whose rows hold every event, published or not.
func OwnCreateEventSQL(a string) string {
	return `(case when ` + a + `.issue_key is not null then (
			select e.id from events e
			where e.issue_key = ` + a + `.issue_key and e.type = 'artifact.created' and e.payload->'artifact'->>'id' = ` + a + `.id::text
			order by e.id limit 1)
		else (
			select e.id from events e
			where e.artifact_id = ` + a + `.id and e.type = 'artifact.created'
			order by e.id limit 1)
		end)`
}
