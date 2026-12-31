package displaymodel

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ReferenceTarget struct {
	Ref          string              `json:"ref"`
	Kind         string              `json:"kind"`
	Name         string              `json:"name"`
	Gone         bool                `json:"gone"`
	Status       string              `json:"status,omitempty" closedset:"issue_status" description:"the issue's status, for a member naming an issue that is not gone"`
	Ambiguous    bool                `json:"ambiguous,omitempty"`
	EditedAt     *time.Time          `json:"edited_at,omitempty"`
	DeletedAt    *time.Time          `json:"deleted_at,omitempty"`
	DeletedBy    *model.Actor        `json:"deleted_by,omitempty"`
	Author       *model.Actor        `json:"author,omitempty"`
	AskPart      string              `json:"ask_part,omitempty" enum:"question,option,answer"`
	DocumentName string              `json:"document_name,omitempty"`
	TextTree     DisplayTree         `json:"text_tree,omitempty"`
	NameTree     DisplayTree         `json:"name_tree,omitempty"`
	Pin          *ReferenceTargetPin `json:"pin,omitempty" description:"the historical text of a document block at the requested version; text_tree still describes its current text"`
}

type ReferenceTargetPin struct {
	Text     string      `json:"text"`
	TextTree DisplayTree `json:"text_tree,omitempty"`
}

type ReferenceTargets struct {
	Targets []ReferenceTarget `json:"targets"`
}
