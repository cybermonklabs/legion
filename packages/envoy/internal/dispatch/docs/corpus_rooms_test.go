package docs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// corpusRoom is one room at one commit position, as driveCorpusRooms hands it to a comparison:
// the service that holds it, the room's rendering state, the corpus document's name,
// which is the room's, its live document, and stage, what the room and the position are, for a
// failure to name.
type corpusRoom struct {
	service   *Service
	rendering *roomRendering
	room      string
	live      *crdt.Doc
	stage     string
}

// driveCorpusRooms drives one room per corpus document - every in-repo document, loaded as a room
// with its rendering state (keepRendering) - and calls compare on each: before the room's first
// transaction and after each of a series of browser edits, half of them drained by the update
// observer and half by the read that follows them, the two drainers of the room's log. It returns
// how many comparisons it made and how many documents the corpus holds. The subtests run one after
// another, one per document.
func driveCorpusRooms(t *testing.T, compare func(t *testing.T, at corpusRoom)) (comparisons, documents int) {
	t.Helper()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".md")
		t.Run(name, func(t *testing.T) {
			service := &Service{}
			markdown, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			parsed, err := pmdoc.Parse(string(markdown))
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			update, err := encodeDocumentTree(parsed)
			if err != nil {
				t.Fatalf("encode %s: %v", name, err)
			}
			live := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(live, update, nil); err != nil {
				t.Fatalf("load %s into a room: %v", name, err)
			}
			log := live.OpenUpdateLog()
			defer log.Close()
			rendering := service.keepRendering(name, live, log, nil, nil, nil)
			rendering.dropLogBase(live)
			rendering.arm(live)

			compare(t, corpusRoom{service, rendering, name, live, name + ": a room with no transaction"})
			comparisons++

			for index, edit := range []struct {
				what string
				edit func()
			}{
				{"a block appended", func() {
					editRoomDocument(t, live, appendBlocks(t, "A paragraph the read found.\n"))
				}},
				{"a table with marks appended", func() {
					editRoomDocument(t, live, appendBlocks(t, "| Column | Value |\n| --- | --- |\n| row | **cell** |\n"))
				}},
				{"a word typed", func() { typeIntoLastParagraph(t, live, "typed ") }},
				{"a character deleted", func() { deleteFromLastParagraph(t, live) }},
			} {
				edit.edit()
				if index%2 == 0 {
					rendering.observe()
				}
				compare(t, corpusRoom{service, rendering, name, live, name + ": " + edit.what})
				comparisons++
			}
		})
	}
	return comparisons, len(paths)
}
