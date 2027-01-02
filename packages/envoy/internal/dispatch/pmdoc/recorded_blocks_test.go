package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/recordedblocks"
)

var updateRecorded = flag.Bool("update-recorded", false, "write the blocks of each recorded text anew")

const mostRecordedBytes = 1 << 20

func TestTheRecordedBlocksAreTheReadersBlocks(t *testing.T) {
	if *updateRecorded {
		writeRecorded(t, slices.Clone(recordedblocks.Texts(t)))
		return
	}
	var texts []string
	for _, text := range recordedblocks.Texts(t) {
		texts = append(texts, text.Markdown)
	}
	for markdown := range fixtureBlocks(t) {
		texts = append(texts, markdown)
	}
	for _, markdown := range texts {
		want, err := parseUnstamped(markdown, NewWriteBudget())
		if err != nil {
			t.Errorf("parse %.200q: %v", markdown, err)
			continue
		}
		if got := recordedWithoutIDs(t, markdown); !got.EqualWithBlockIDs(want) {
			recorded, recordedErr := got.JSON()
			read, readErr := want.JSON()
			t.Errorf("the blocks recorded for %.200q are not the ones that the reader reads\nrecorded: %s\n    read: %s\n%v", markdown, recorded, read, errors.Join(recordedErr, readErr))
		}
	}
}

func writeRecorded(t *testing.T, texts []recordedblocks.Text) {
	t.Helper()
	fixtures := fixtureBlocks(t)
	slices.SortFunc(texts, func(a, b recordedblocks.Text) int { return strings.Compare(a.Markdown, b.Markdown) })
	var file bytes.Buffer
	file.WriteString("[")
	for _, text := range texts {
		doc, err := parseUnstamped(text.Markdown, NewWriteBudget())
		if err != nil {
			t.Errorf("parse %.200q: %v", text.Markdown, err)
			continue
		}
		if text.Blocks, err = doc.JSON(); err != nil {
			t.Errorf("encode the blocks of %.200q: %v", text.Markdown, err)
			continue
		}
		if got, err := (JSONTreeDecoder{}).FromJSON(text.Blocks); err != nil || !got.EqualWithBlockIDs(doc) {
			t.Errorf("the blocks of %.200q do not come back equal from JSON (%v), so a test cannot record them", text.Markdown, err)
			continue
		}
		if fixture := fixtures[text.Markdown]; fixture != nil {
			if blocks, err := decodedWithoutIDs(t, text.Markdown, fixture).JSON(); err == nil && bytes.Equal(blocks, text.Blocks) {
				continue
			}
		}
		if file.Len() > 1 {
			file.WriteString(",")
		}
		file.WriteString("\n")
		encoder := json.NewEncoder(&file)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(text); err != nil {
			t.Fatal(err)
		}
		file.Truncate(file.Len() - 1)
	}
	if t.Failed() {
		return
	}
	file.WriteString("\n]\n")
	if file.Len() > mostRecordedBytes {
		t.Fatalf("the recorded blocks take %d bytes, more than %d: draw blocks in the test instead", file.Len(), mostRecordedBytes)
	}
	if err := os.WriteFile(filepath.Join("recordedblocks", "testdata", "recorded.json"), file.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

var readFixtureBlocks = sync.OnceValues(func() (map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures.json"))
	if err != nil {
		return nil, err
	}
	var fixtures []struct {
		Markdown string          `json:"markdown"`
		PMJSON   json.RawMessage `json:"pm_json"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		return nil, err
	}
	blocks := make(map[string]json.RawMessage, len(fixtures))
	for _, fixture := range fixtures {
		blocks[fixture.Markdown] = fixture.PMJSON
	}
	return blocks, nil
})

func fixtureBlocks(t testing.TB) map[string]json.RawMessage {
	t.Helper()
	blocks, err := readFixtureBlocks()
	if err != nil {
		t.Fatalf("read the blocks of the fixtures: %v", err)
	}
	return blocks
}

var countedBlockID = regexp.MustCompile(`^b-[0-9]{6}$`)

func recordedWithoutIDs(t testing.TB, markdown string) *Node {
	t.Helper()
	blocks := fixtureBlocks(t)[markdown]
	if blocks == nil || recordedblocks.Holds(t, markdown) {
		blocks = recordedblocks.JSON(t, markdown)
	}
	return decodedWithoutIDs(t, markdown, blocks)
}

func decodedWithoutIDs(t testing.TB, markdown string, blocks []byte) *Node {
	t.Helper()
	doc, err := (JSONTreeDecoder{}).FromJSON(blocks)
	if err != nil {
		t.Fatalf("decode the blocks recorded for %.200q: %v", markdown, err)
	}
	Walk(doc, func(node *Node) bool {
		if countedBlockID.MatchString(node.ID()) {
			node.Attrs = node.Attrs.withoutID()
		}
		return true
	})
	return doc
}

func recordedWithIDs(t testing.TB, markdown string, mint func() string) *Node {
	t.Helper()
	doc := recordedWithoutIDs(t, markdown)
	ensureBlockIDs(doc, mint)
	return doc
}

func recorded(t testing.TB, markdown string) *Node {
	t.Helper()
	doc := recordedWithoutIDs(t, markdown)
	EnsureBlockIDs(doc)
	return doc
}

func requireBlocks(t testing.TB, what string, got *Node, markdown string) {
	t.Helper()
	want := recordedWithoutIDs(t, markdown)
	if got.Equal(want) && keepsIDsOf(got, want) {
		return
	}
	blocks, err := got.JSON()
	t.Errorf("%s holds the blocks %s (%v), want those of %q", what, blocks, err, markdown)
}

func keepsIDsOf(got, want *Node) bool {
	for index, child := range want.Children {
		if child.ID() != "" && got.Children[index].ID() != child.ID() || !keepsIDsOf(got.Children[index], child) {
			return false
		}
	}
	return true
}
