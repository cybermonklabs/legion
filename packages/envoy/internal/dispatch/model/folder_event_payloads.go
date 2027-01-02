package model

import "time"

// These declarations bind the writers and readers of the events of an issue's folders to their payload types.
var (
	FolderCreated  = declareEventPayload[FolderCreatedEventPayload]("folder.created")
	FolderRenamed  = declareEventPayload[FolderRenamedEventPayload]("folder.renamed")
	FolderMoved    = declareEventPayload[FolderMovedEventPayload]("folder.moved")
	FolderRemoved  = declareEventPayload[FolderRemovedEventPayload]("folder.removed")
	ArtifactPlaced = declareEventPayload[ArtifactPlacedEventPayload]("artifact.placed")
)

// FolderEventTypes are the types of the events that a write of an issue's folders appends: each is the issue's, and quiet.
var FolderEventTypes = []string{
	ArtifactPlaced.Type(), FolderCreated.Type(), FolderMoved.Type(), FolderRemoved.Type(), FolderRenamed.Type(),
}

// Folder is one folder of an issue's documents: its name, the folder it is filed in (none at the top of the list), and
// the ids of the live documents filed directly in it.
type Folder struct {
	ID        string    `json:"id"`
	IssueKey  string    `json:"issue_key"`
	Project   string    `json:"project"`
	Name      string    `json:"name"`
	ParentID  *string   `json:"parent_id"`
	Documents []string  `json:"documents" nullable:"false"`
	CreatedBy Actor     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// FolderCreatedEventPayload is the payload of folder.created: the new folder.
type FolderCreatedEventPayload struct {
	Folder Folder `json:"folder"`
}

// FolderRenamedEventPayload is the payload of folder.renamed: the folder under its new name, and the name it left.
type FolderRenamedEventPayload struct {
	Folder       Folder `json:"folder"`
	PreviousName string `json:"previous_name"`
}

// FolderMovedEventPayload is the payload of folder.moved: the folder in its new place, and the folder it left, null
// where it stood at the top.
type FolderMovedEventPayload struct {
	Folder           Folder  `json:"folder"`
	PreviousParentID *string `json:"previous_parent_id"`
}

// FolderRemovedEventPayload is the payload of folder.removed: the folder as it stood, the folder its documents and folders
// moved up to (null for the top), and the ids of those folders and documents.
type FolderRemovedEventPayload struct {
	Folder         Folder   `json:"folder"`
	ParentID       *string  `json:"parent_id"`
	MovedFolders   []string `json:"moved_folders" nullable:"false"`
	MovedDocuments []string `json:"moved_documents" nullable:"false"`
}

// ArtifactPlacedEventPayload is the payload of artifact.placed: the document, the folder it is filed in now (null for the
// top), and the folder it left.
type ArtifactPlacedEventPayload struct {
	ArtifactID       string  `json:"artifact_id"`
	Slug             string  `json:"slug"`
	FolderID         *string `json:"folder_id"`
	PreviousFolderID *string `json:"previous_folder_id"`
}
