package graphstore

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// KindFolder is the kind and the type of a folder of an issue's documents. A folder stands under its issue by part_of.
// A document or a folder filed in a folder holds one filed_in tuple to it (TupleFiledIn), and one at the top of the
// list holds none: the issue stays the one parent of each document, as its part_of says.
const (
	KindFolder   = "folder"
	TupleFiledIn = "filed_in"
)

// FolderAttributes is what a folder's row carries: its name.
type FolderAttributes struct {
	Name string `json:"name"`
}

func (FolderAttributes) HasSupertag(name string) bool { return name == KindFolder }

// FolderNode is the node of the folder id in project, named name, in state. A write of it states its whole row, so a
// rename writes the new name and a removal the state gone.
func FolderNode(id, project, name, state string, who model.Actor, at time.Time) Node {
	return Node{
		Type: TypeFolder, ID: id,
		Visibility: VisibilityProject, State: state, Project: project,
		Attributes: FolderAttributes{Name: name},
		MadeAt:     at, MadeBy: who, SourceEvent: NoEvent,
	}
}

// FiledIn is the tuple that files the node fromKind/fromID in the folder folderID, or takes it out where asserted is
// false.
func FiledIn(fromKind, fromID, folderID string, asserted bool, who model.Actor, at time.Time) Tuple {
	return Tuple{
		FromKind: fromKind, FromID: fromID, Kind: LinkFiledIn, ToKind: KindFolder, ToID: folderID,
		At: at, Who: who, SourceEvent: NoEvent, Asserted: asserted,
	}
}
