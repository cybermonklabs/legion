//go:build testhooks

package docs

import (
	"github.com/reearth/ygo/crdt"
)

func invalidSchemaMarginFlows() []equivalenceFlow {
	flows := make([]equivalenceFlow, 0, len(OutsideSchemaCorruptionsForTest)+1)
	for _, corruption := range OutsideSchemaCorruptionsForTest {
		flows = append(flows, equivalenceFlow{
			name: "a reply on " + corruption.Name, corrupt: corruption.Corrupt, wantErr: ErrDocSchema,
			run: func(r *flowRun) error { return r.reply("A reply to the seeded comment.") },
		})
	}
	flows = append(flows, equivalenceFlow{
		name:    "a reply on a mark this build does not know",
		corrupt: appendTextMark(crdt.Attributes{"unknown": map[string]any{}}),
		wantErr: ErrDocNewerContent,
		run:     func(r *flowRun) error { return r.reply("A reply to the seeded comment.") },
	})
	return flows
}
