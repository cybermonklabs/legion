package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IssueTreeServingCheck is a check of an issue below the one being read that serves one of its
// requirements: its address (`dispatch://check/<id>`), the key of the issue whose conversation
// holds it, the address of the node it stands under in that conversation, its words, its author,
// when it was made, its state, the revision a write of it names, each requirement it serves that
// the reader may see, and its check fields. Parent names the check's issue (`dispatch://<key>`)
// where the reader may not see the node it stands under. Under `Dispatch-Trees: 1`, TextTree is
// its words' display tree. The read leaves out a check that is gone, one the reader may not see
// and one of an issue the reader may not see.
type IssueTreeServingCheck struct {
	Address    string            `json:"address"`
	Issue      string            `json:"issue"`
	Parent     string            `json:"parent"`
	Text       string            `json:"text"`
	TextTree   DisplayTree       `json:"text_tree,omitempty"`
	Author     []model.Actor     `json:"author" nullable:"false"`
	MadeAt     *time.Time        `json:"made_at"`
	State      string            `json:"state" enum:"proposed,settled"`
	Revision   string            `json:"revision"`
	Serves     []string          `json:"serves" nullable:"false"`
	Attributes map[string]string `json:"attributes" nullable:"false"`
}
