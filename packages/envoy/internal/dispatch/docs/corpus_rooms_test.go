package docs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type corpusRoom struct {
	service   *Service
	rendering *roomRendering
	room      string
	live      *crdt.Doc
	stage     string
}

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
			rendering := benchmarkRendering(t, service, name, live)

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
