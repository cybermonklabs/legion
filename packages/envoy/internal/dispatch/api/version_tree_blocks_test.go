package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// versionTreeFixtureDir is where the Legion daemon's tests read the version answers of the
// markdown they hand their stand-ins of Dispatch's client (packages/daemon's dispatchtest
// RecordedBlocks), from this package.
var versionTreeFixtureDir = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-version-trees")

// versionTreeFixture is one of those answers: the markdown, and the tree and typed blocks a
// version answer carries for it under Dispatch-Trees: 1.
type versionTreeFixture struct {
	Markdown     string                     `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree   `json:"markdown_tree,omitempty"`
	TypedBlocks  *[]model.VersionTypedBlock `json:"typed_blocks,omitempty"`
}

// TestTheVersionTreeFixturesAreThisBuildsAnswers holds each version answer the daemon's tests
// read (packages/contracts/fixtures/dispatch-version-trees) to this build's answer for its
// markdown: the tree the version route serves and the typed blocks read from it. Under -update it
// writes each file's answer, a file the daemon's tests recorded with its markdown alone among them.
func TestTheVersionTreeFixturesAreThisBuildsAnswers(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join(versionTreeFixtureDir, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("read the version fixtures: %v, %d files; want at least one", err, len(paths))
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var held versionTreeFixture
			if err := json.Unmarshal(data, &held); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			answer := versionTreeFixture{Markdown: held.Markdown,
				MarkdownTree: displaymodel.DisplayTree(pmdoc.DisplayJSON(held.Markdown, pmdoc.DisplayVersion))}
			answer.TypedBlocks = versionTreeBlocks(context.Background(), held.Markdown, answer.MarkdownTree,
				pmdoc.DisplayExact(pmdoc.TextSum(held.Markdown), held.Markdown))
			want, err := json.MarshalIndent(answer, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, '\n')
			if *updateFixtures {
				if err := os.WriteFile(path, want, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			if !bytes.Equal(data, want) {
				t.Fatalf("%s is\n%s\nwant this build's answer\n%s\n(rewrite it with -update)", path, data, want)
			}
		})
	}
}

// aVersionText is a document version as Dispatch stores one: requirement blocks, checks whose
// `serves` names blocks of an issue's primary document, of another of its documents and of a
// project's document, pinned and unpinned, a block id that holds a character a reference
// percent-encodes, a check repeating an earlier check's id, a check nested in a callout, and the
// paragraphs and headings around them, which are no typed blocks.
const aVersionText = "# The design\n\n" +
	"A paragraph before any block.\n\n" +
	":::requirement{#r1-ancestor}\n**R1.** The first requirement.\n:::\n\n" +
	":::requirement{#r:2}\nThe second requirement, its id holding a colon.\n:::\n\n" +
	`:::check{#k1 serves="dispatch://LEGION-1/spec#b-r1-ancestor dispatch://LEGION-1/artifact/plan-md#b-t1@v3" surface="api"}` + "\n" +
	"The first check.\n:::\n\n" +
	`:::check{#k2 serves="dispatch://LEGION-1/spec#b-r%3A2@v7" surface="cli"}` + "\n" +
	"The second check, serving a block whose id is percent-encoded, at version 7.\n:::\n\n" +
	`:::check{#k1 serves="dispatch://LEGION-1/spec#b-r9"}` + "\n" +
	"A check repeating the first one's id.\n:::\n\n" +
	"::::callout{#c1}\n" +
	`:::check{#k3 serves="dispatch://ACME/artifact/roadmap#b-goal"}` + "\n" +
	"A check nested in a callout, serving a project's document.\n:::\n" +
	"::::\n\n" +
	":::check{#k4}\nA check that serves nothing.\n:::\n\n" +
	"A closing paragraph.\n"

// typedBlocksOf is what a version answer carries beside the tree it serves of markdown.
func typedBlocksOf(markdown string) *[]model.VersionTypedBlock {
	return versionTreeBlocks(context.Background(), markdown, displaymodel.DisplayTree(pmdoc.DisplayJSON(markdown, pmdoc.DisplayVersion)),
		pmdoc.DisplayExact(pmdoc.TextSum(markdown), markdown))
}

// A version's typed blocks are read from the tree its answer serves, in document order, each with
// its id, its type and the references its `block[]` attributes hold, each decoded into the issue
// or project, the document, the block id and the pin. The paragraphs and the heading are no
// typed blocks, the check repeating k1's id is not listed (the block index takes the first holder
// of an id), and the callout holding a check lends it none of the check's references; a plan
// task's two `block[]` attributes are read by name, `needs` before `serves`.
func TestAVersionAnswersTheTypedBlocksOfTheTreeItServes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, markdown string
		want           []model.VersionTypedBlock
	}{
		{"a design", aVersionText, []model.VersionTypedBlock{
			{ID: "r1-ancestor", Type: "requirement"},
			{ID: "r:2", Type: "requirement"},
			{ID: "k1", Type: "check", Refs: []model.VersionBlockRef{
				{Attribute: "serves", Text: "dispatch://LEGION-1/spec#b-r1-ancestor", Issue: "LEGION-1", Primary: true, Block: "r1-ancestor"},
				{Attribute: "serves", Text: "dispatch://LEGION-1/artifact/plan-md#b-t1@v3", Issue: "LEGION-1", Slug: "plan-md", Block: "t1", Pin: 3},
			}},
			{ID: "k2", Type: "check", Refs: []model.VersionBlockRef{
				{Attribute: "serves", Text: "dispatch://LEGION-1/spec#b-r%3A2@v7", Issue: "LEGION-1", Primary: true, Block: "r:2", Pin: 7},
			}},
			{ID: "c1", Type: "callout"},
			{ID: "k3", Type: "check", Refs: []model.VersionBlockRef{
				{Attribute: "serves", Text: "dispatch://ACME/artifact/roadmap#b-goal", Project: "ACME", Slug: "roadmap", Block: "goal"},
			}},
			{ID: "k4", Type: "check"},
		}},
		{"two typed blocks that name no id", ":::requirement{}\nNo id here.\n:::\n\n:::requirement{}\nNor here.\n:::\n",
			[]model.VersionTypedBlock{{ID: "", Type: "requirement"}, {ID: "", Type: "requirement"}}},
		{"a requirement repeating an earlier one's id", ":::requirement{#r1}\nNamed once.\n:::\n\n:::requirement{#r1}\nNamed again.\n:::\n\n" +
			":::requirement{#r9}\nAnother.\n:::\n", []model.VersionTypedBlock{{ID: "r1", Type: "requirement"}, {ID: "r9", Type: "requirement"}}},
		{"a plan task", `:::plan_task{#t2 serves="dispatch://LEGION-1/spec#b-r1 dispatch://LEGION-1/spec#b-r2" needs="dispatch://LEGION-1/artifact/plan-md#b-t1"}` + "\n" +
			"Build the second part.\n:::\n", []model.VersionTypedBlock{{ID: "t2", Type: "plan_task", Refs: []model.VersionBlockRef{
			{Attribute: "needs", Text: "dispatch://LEGION-1/artifact/plan-md#b-t1", Issue: "LEGION-1", Slug: "plan-md", Block: "t1"},
			{Attribute: "serves", Text: "dispatch://LEGION-1/spec#b-r1", Issue: "LEGION-1", Primary: true, Block: "r1"},
			{Attribute: "serves", Text: "dispatch://LEGION-1/spec#b-r2", Issue: "LEGION-1", Primary: true, Block: "r2"},
		}}}},
		{"a text with no typed block", "# A heading\n\n- a list item\n", []model.VersionTypedBlock{}},
		{"the empty text, which has no tree", "", []model.VersionTypedBlock{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := typedBlocksOf(tc.markdown)
			if got == nil || !reflect.DeepEqual(*got, tc.want) {
				t.Fatalf("typed blocks = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// A tree the process could not build, or one that does not decode, leaves typed_blocks out
// rather than answering an empty list a client would read as a version with no typed block.
func TestAVersionWhoseTreeIsMissingAnswersNoTypedBlocks(t *testing.T) {
	t.Parallel()
	if got := versionTreeBlocks(context.Background(), "Some text.\n", nil, true); got != nil {
		t.Fatalf("typed blocks of a text with no tree = %#v, want none", *got)
	}
	if got := versionTreeBlocks(context.Background(), "Some text.\n", displaymodel.DisplayTree(`{"type":"no_such_node"}`), true); got != nil {
		t.Fatalf("typed blocks of a tree that does not decode = %#v, want none", *got)
	}
}

// A version part of which the strict read refuses is drawn with that part as its literal
// characters, so its tree lists fewer typed blocks than its text writes. A version read with
// Dispatch-Trees: 1 carries that tree and leaves typed_blocks out, so the daemon reads the version
// as one with no block facts (dispatchblocks.ErrNoBlockFacts) rather than as one holding only the
// blocks the tree still draws. Each refused text holds a block the strict read takes beside the
// one it refuses. A version the strict read takes whole lists its blocks, a read with no
// Dispatch-Trees carries neither member, and the empty version lists none.
func TestAVersionReadLeavesTypedBlocksOutWhereTheStrictReadRefusesPartOfIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "checks.md", "First version.\n")
	versions := []struct {
		name, markdown string
		want           *[]model.VersionTypedBlock
	}{
		{"an ask with attributes its type does not declare", ":::requirement{#r1}\nKept.\n:::\n\n" +
			":::ask{#a1 to=\"sami@theorem.dev\" status=\"open\"}\nA question.\n:::\n", nil},
		{"a plan task no fence closes", ":::plan_task{#u1 steps=\"implementer\"}\nFirst task.\n:::\n\n" +
			":::plan_task{#u2 steps=\"implementer\"}\nNo fence closes this task.\n", nil},
		{"a directive of no type the schema holds", ":::nosuchblock\nDrawn as its characters.\n:::\n\n" +
			":::requirement{#r2}\nKept.\n:::\n", nil},
		{"a requirement repeating an earlier one's id", ":::requirement{#r1}\nNamed once.\n:::\n\n" +
			":::requirement{#r1}\nNamed again.\n:::\n\n:::requirement{#r9}\nAnother.\n:::\n",
			&[]model.VersionTypedBlock{{ID: "r1", Type: "requirement"}, {ID: "r9", Type: "requirement"}}},
		{"the empty text", "", &[]model.VersionTypedBlock{}},
	}
	for index, version := range versions {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
		`, document.ID, index+2, version.markdown); err != nil {
			t.Fatalf("store %s: %v", version.name, err)
		}
	}
	for index, version := range versions {
		t.Run(version.name, func(t *testing.T) {
			target := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", document.ID, index+2)
			var read artifactVersionText
			if err := json.Unmarshal(treesRequest(t, handler, target, true).Body.Bytes(), &read); err != nil {
				t.Fatalf("decode GET %s: %v", target, err)
			}
			if !reflect.DeepEqual(read.TypedBlocks, version.want) {
				t.Errorf("typed_blocks = %s, want %s", describeTypedBlocks(read.TypedBlocks), describeTypedBlocks(version.want))
			}
			if version.markdown != "" && len(read.MarkdownTree) == 0 {
				t.Errorf("a read with trees carries no markdown_tree")
			}
			var plain map[string]json.RawMessage
			if err := json.Unmarshal(treesRequest(t, handler, target, false).Body.Bytes(), &plain); err != nil {
				t.Fatalf("decode GET %s: %v", target, err)
			}
			if _, listed := plain["typed_blocks"]; listed {
				t.Errorf("a read with no Dispatch-Trees carries typed_blocks %s", plain["typed_blocks"])
			}
		})
	}
}

// describeTypedBlocks is blocks as a failure message names them: absent, or their JSON.
func describeTypedBlocks(blocks *[]model.VersionTypedBlock) string {
	if blocks == nil {
		return "absent"
	}
	data, err := json.Marshal(*blocks)
	if err != nil {
		return err.Error()
	}
	return string(data)
}
