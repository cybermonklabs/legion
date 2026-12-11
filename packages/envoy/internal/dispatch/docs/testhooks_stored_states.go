package docs

import (
	"context"
	"encoding/json"
	"strconv"
)

// The test hooks of the two readings of a document's stored state beside TreesAtVersions
// (stored_states.go, dispatch://INFRA-7453, the plan's section 18): the parse of the stored
// version markdown at a cursor, and the fold of the whole stored history. The diagnostic of
// `envoy-dispatch agent-edit-share` reads a document through both, and
// docs/stored_states_test.go holds them to a seeded history through these two methods, found by
// reflection, so no file of that test names a symbol only the head has.

// storedStateForTest is one state as the hooks of this file answer it.
type storedStateForTest struct {
	Cursor       int64  `json:"cursor"`
	Markdown     string `json:"markdown"`
	FromMarkdown bool   `json:"from_markdown"`
	Refused      string `json:"refused"`
}

// StoredMarkdownTreesForTest is MarkdownTreesAtVersions over cursors, in the order asked for, as
// JSON:
//
//	[
//	  {"cursor": 3, "markdown": "# Spec\n", "from_markdown": true, "refused": ""},
//	  {"cursor": 9, "markdown": "", "from_markdown": false, "refused": ""}
//	]
//
// cursor is the stored update asked for; markdown is the render of the tree the stored markdown
// of the version standing at that cursor parsed to, and the empty string where no tree came
// back; from_markdown says a version stood there, which is every cursor whose markdown was
// read; refused is pmdoc's refusal of that markdown, and the empty string where it refused
// nothing. A cursor no version stands at comes back with no markdown and no refusal.
//
// A failure to read the document is answered the same way: every cursor asked for comes back
// refused, naming that failure.
func (s *Service) StoredMarkdownTreesForTest(artifactID string, cursors []int64) []byte {
	states, err := MarkdownTreesAtVersions(context.Background(), s.store.Pool, artifactID, cursors)
	if err != nil {
		return encodeStoredStatesForTest(refusedStoredStatesForTest(cursors, err))
	}
	return encodeStoredStatesForTest(storedStatesForTest(states))
}

// CurrentStoredTreeForTest is CurrentStoredTree of the document, as the one-state JSON array
// StoredMarkdownTreesForTest answers: cursor is the newest stored update the fold reached, 0
// where the document holds none; markdown is the render of the tree it folded to; from_markdown
// is false, since the fold reads no version's markdown; and refused carries the refusal of an
// update the fold could not apply.
func (s *Service) CurrentStoredTreeForTest(artifactID string) []byte {
	state, err := CurrentStoredTree(context.Background(), s.store.Pool, artifactID)
	if err != nil {
		return encodeStoredStatesForTest(refusedStoredStatesForTest([]int64{state.Cursor}, err))
	}
	return encodeStoredStatesForTest(storedStatesForTest([]StoredTree{state}))
}

// storedStatesForTest is each state with its tree rendered, as the hooks answer it: a state with
// no tree comes back with no markdown, and one whose render the reader refuses carries that
// refusal in place of it.
func storedStatesForTest(states []StoredTree) []storedStateForTest {
	answers := make([]storedStateForTest, len(states))
	for at, state := range states {
		answers[at] = storedStateForTest{Cursor: state.Cursor, FromMarkdown: state.FromMarkdown, Refused: state.Refused}
		if state.Tree == nil {
			continue
		}
		markdown, err := documentMarkdown(state.Tree)
		if err != nil {
			answers[at].Refused = err.Error()
			continue
		}
		answers[at].Markdown = markdown
	}
	return answers
}

// refusedStoredStatesForTest is every cursor asked for refused by the one failure to read the
// document.
func refusedStoredStatesForTest(cursors []int64, err error) []storedStateForTest {
	answers := make([]storedStateForTest, len(cursors))
	for at, cursor := range cursors {
		answers[at] = storedStateForTest{Cursor: cursor, Refused: err.Error()}
	}
	return answers
}

// encodeStoredStatesForTest is the JSON of the states, and of the failure to encode them where
// there is one.
func encodeStoredStatesForTest(states []storedStateForTest) []byte {
	encoded, err := json.Marshal(states)
	if err != nil {
		return []byte(`[{"cursor":0,"markdown":"","from_markdown":false,"refused":` + strconv.Quote(err.Error()) + `}]`)
	}
	return encoded
}
