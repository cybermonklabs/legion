package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IssueTreeServingCheck is a check of an issue below the one being read that serves one of its
// requirements: its address, the key of the issue that holds it, the address of the node it stands
// under, its words, its author, when it was made, its state, the revision a write of it names, each
// requirement it serves that the reader may see, and its check fields. Under `Dispatch-Trees: 1`,
// TextTree is its words' display tree. The read leaves out a check that is gone, one the reader may
// not see and one of an issue the reader may not see.
//
// A check of an issue's conversation has the address `dispatch://check/<id>`; Parent is the address
// of the node it stands under in that conversation, or its issue (`dispatch://<key>`) where the reader
// may not see that node. A check block of an issue's Verification document has its canonical block
// address (`dispatch://<key>/artifact/<slug>#b-<id>`), the one the checks read gives it; Parent is
// the block it stands in, or its issue where it stands in none or the reader may not see that block.
// Its state is its block's node state, live where the store holds none, its revision is "", and its
// check fields are those the checks read gives it: when, and each of surface, run,
// negative_control, ci_check, ci_repo, subject, program and branches that it names.
type IssueTreeServingCheck struct {
	Address    string            `json:"address"`
	Issue      string            `json:"issue"`
	Parent     string            `json:"parent"`
	Text       string            `json:"text"`
	TextTree   DisplayTree       `json:"text_tree,omitempty"`
	Author     []model.Actor     `json:"author" nullable:"false"`
	MadeAt     *time.Time        `json:"made_at"`
	State      string            `json:"state" enum:"live,proposed,settled,overtaken"`
	Revision   string            `json:"revision"`
	Serves     []string          `json:"serves" nullable:"false"`
	Attributes map[string]string `json:"attributes" nullable:"false"`
}
