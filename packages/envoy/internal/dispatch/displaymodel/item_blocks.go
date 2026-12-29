package displaymodel

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ItemBlocks struct {
	Item     model.GraphNode `json:"item"`
	Revision *int            `json:"revision,omitempty"`
	Indexed  bool            `json:"indexed"`
	Blocks   []ItemBlock     `json:"blocks"`
}

type ItemBlock struct {
	ID              string      `json:"id"`
	Type            string      `json:"type"`
	Text            string      `json:"text"`
	TextTree        DisplayTree `json:"text_tree,omitempty"`
	Ref             string      `json:"ref,omitempty"`
	From            int         `json:"from"`
	To              int         `json:"to"`
	ChangedRevision *int        `json:"changed_revision,omitempty"`
	ChangedAt       *time.Time  `json:"changed_at,omitempty"`
	Embedding       string      `json:"embedding"`
}
