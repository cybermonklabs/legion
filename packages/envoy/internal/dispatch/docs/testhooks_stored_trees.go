package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The test hook of the stored states a document's versions stand at.
// `envoy-dispatch agent-edit-share` reads those states through
// TreesAtVersions. Its tests call this hook by reflection so the comparison checkout can
// compile them without importing the stored-tree API.

// storedTreeForTest is one version's state as StoredTreesForTest answers it.
type storedTreeForTest struct {
	Version      int    `json:"version"`
	Markdown     string `json:"markdown"`
	FromMarkdown bool   `json:"from_markdown"`
	Refused      string `json:"refused"`
}

// StoredTreesForTest is TreesAtVersions over artifactID's versions, in the order asked for, as
// JSON:
//
//	[
//	  {"version": 1, "markdown": "# Spec\n", "from_markdown": false, "refused": ""},
//	  {"version": 2, "markdown": "", "from_markdown": true, "refused": "block HTML is not accepted by Proof"}
//	]
//
// versions are the document's own version numbers. The state of a version is TreesAtVersions at
// the cursor that version records (storedTreeCursors): the fold of the stored updates through it,
// and the parse of the stored markdown standing there where the fold does not reach it - a
// version a compaction left below the base, and one written before any update of the document
// was stored, which records no cursor at all.
//
// version is the number asked for; markdown is the render of the tree its state folded to, and
// the empty string where it folded to none; from_markdown says the state was read back from the
// stored markdown of the version standing there rather than folded from the stored history, which
// is what a version a compaction left below the base comes back as; refused is the refusal of
// that state, and the empty string where nothing was refused. A refused state carries no tree, so
// its markdown is empty and its refusal is not.
//
// A failure to read the document is answered the same way: every number asked for comes back
// refused, naming that failure.
func (s *Service) StoredTreesForTest(artifactID string, versions []int) []byte {
	states, err := s.storedTreesForTest(context.Background(), artifactID, versions)
	if err != nil {
		states = make([]storedTreeForTest, len(versions))
		for at, version := range versions {
			states[at] = storedTreeForTest{Version: version, Refused: err.Error()}
		}
	}
	encoded, err := json.Marshal(states)
	if err != nil {
		return []byte(`[{"version":0,"markdown":"","from_markdown":false,"refused":` + strconv.Quote(err.Error()) + `}]`)
	}
	return encoded
}

// storedTreesForTest reads the state each version asked for stands at and renders its tree, as
// that version stored it. A number the document has no version of comes back refused, naming it:
// the states are the versions', and nothing else names one.
func (s *Service) storedTreesForTest(ctx context.Context, artifactID string, versions []int) ([]storedTreeForTest, error) {
	recorded, err := s.storedTreeCursors(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	answers := make([]storedTreeForTest, len(versions))
	cursors := make([]int64, 0, len(versions))
	asked := make([]int, 0, len(versions))
	for index, version := range versions {
		answers[index].Version = version
		cursor, held := recorded[version]
		if !held {
			answers[index].Refused = fmt.Sprintf("the document has no version %d", version)
			continue
		}
		cursors = append(cursors, cursor)
		asked = append(asked, index)
	}
	states, err := TreesAtVersions(ctx, s.store.Pool, artifactID, cursors)
	if err != nil {
		return nil, err
	}
	schema := pmdoc.CurrentSchemaContext()
	for at, state := range states {
		index := asked[at]
		answers[index].FromMarkdown, answers[index].Refused = state.FromMarkdown, state.Refused
		if state.Tree == nil {
			continue
		}
		markdown, _, err := documentMarkdownForSchema(schema, state.Tree)
		if err != nil {
			answers[index].Refused = err.Error()
			continue
		}
		answers[index].Markdown = markdown
	}
	return answers, nil
}

// storedTreeCursors is the cursor each version of the document records
// (artifact_versions.doc_update_version), by the version's number. A version written before any
// update of the document was stored - the row alone, holding markdown - records none, which is
// the cursor 0 no fold reaches. Its state is read from the earliest version at that cursor.
func (s *Service) storedTreeCursors(ctx context.Context, artifactID string) (map[int]int64, error) {
	recorded := make(map[int]int64)
	rows, err := s.store.Pool.Query(ctx, `
		select number, doc_update_version from artifact_versions where artifact_id = $1 order by number
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the document's versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var cursor int64
		if err := rows.Scan(&number, &cursor); err != nil {
			return nil, fmt.Errorf("scan a document version: %w", err)
		}
		recorded[number] = cursor
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's versions: %w", err)
	}
	return recorded, nil
}
