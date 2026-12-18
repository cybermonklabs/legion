//go:build testhooks

package docs

import (
	"strings"

	"github.com/reearth/ygo/crdt"
)

// equivalenceFlows are the flows each document is put through: the comment routes that write a
// margin record (api/comment_create.go, api/comment_actions.go), both after an operation of their
// own transaction left a rendering to reuse and as the transaction's first document operation,
// the record bound's refusal on each of those two paths, and a margin write on each stored tree
// outside the schema.
func equivalenceFlows() []equivalenceFlow {
	longBody := strings.Repeat("A margin record past its bound. ", maxMarginRecordBytes/32+8)
	flows := []equivalenceFlow{
		{name: "an anchored comment", refreshing: []string{"MarkQuote"}, run: func(r *flowRun) error {
			return r.anchoredComment("A new comment on this sentence.", false)
		}},
		// The browser's edit lands after the transaction's one read of the document, so it moves
		// no anchor of this transaction and its ProjectMark refreshes none; the later writes'
		// flows above and below cover a ProjectMark that refreshes.
		{name: "an anchored comment beside a browser edit", refreshing: []string{"MarkQuote"}, run: func(r *flowRun) error {
			return r.anchoredComment("A new comment written while a browser edits.", true)
		}},
		{name: "a reply", refreshing: []string{"ProjectMark"}, run: func(r *flowRun) error {
			return r.reply("A reply to the seeded comment.")
		}},
		{name: "a resolve", refreshing: []string{"ProjectMark"}, run: (*flowRun).resolve},
		{name: "a reopen", refreshing: []string{"ProjectMark"}, run: (*flowRun).reopen},
		{name: "an accepted suggestion", refreshing: []string{"AcceptSuggestion"}, run: (*flowRun).accept},
		{name: "a reply past the record bound", wantErr: ErrDocumentTooLarge, run: func(r *flowRun) error {
			return r.reply(longBody)
		}},
		{name: "an anchored comment past the record bound", wantErr: ErrDocumentTooLarge, refreshing: []string{"MarkQuote"}, run: func(r *flowRun) error {
			return r.anchoredComment(longBody, false)
		}},
	}
	for _, corruption := range OutsideSchemaCorruptionsForTest {
		flows = append(flows, equivalenceFlow{
			name: "a reply on " + corruption.Name, corrupt: corruption.Corrupt, wantErr: ErrDocSchema,
			run: func(r *flowRun) error { return r.reply("A reply to the seeded comment.") },
		})
	}
	// A mark no manifest of this build names is an element this build does not know, which a
	// newer build serving the same database can have written: a write over it is refused as
	// newer content, which no repair answers, not as a tree outside the schema.
	flows = append(flows, equivalenceFlow{
		name:    "a reply on a mark this build does not know",
		corrupt: appendTextMark(crdt.Attributes{"unknown": map[string]any{}}),
		wantErr: ErrDocNewerContent,
		run:     func(r *flowRun) error { return r.reply("A reply to the seeded comment.") },
	})
	return flows
}
