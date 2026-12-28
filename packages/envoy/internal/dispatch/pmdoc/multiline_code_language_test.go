package pmdoc

// A code block language whose later line the renderer moves into the code (codeBlockLineFeeds),
// held equal to the block it normalizes to: its rendering, its block reads at their place, its
// followers' reads, the edit verdicts beside it and the refusals of followers the whole parse
// refuses.
//
// This file imports the contained-verbatim helpers and readingRefusals directly, so job.sh's
// copySkipped excludes it from comparison checkouts without those implementation symbols.

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// TestMultilineCodeLanguageEqualsItsNormalizedBlock compares the original browser input with
// an independently built code block whose language is one backtick and whose code starts with
// the language's later line. Every admitted placement and follower is checked, including followers
// the whole parser refuses. The malformed language remains a writer candidate; only its narrowed
// classification changes when its rendering, reads and edit verdicts agree exactly.
func TestMultilineCodeLanguageEqualsItsNormalizedBlock(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	verdict := headPrimitive[func(*Node, *Layout, *Node, []BlockRun) error](t, probe, "MisreadVerdict")
	token := headPrimitive[func(*crdt.Doc, *crdt.YXmlFragment, []int, []*Node) (string, error)](t, probe, "StreamedToken")
	s := &narrowedSoundness{
		agentSplice: headPrimitive[func(string, []BlockOffset, *Layout, []BlockRun, func(int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)](t, probe, "AgentSplice"),
	}
	assertRefusal := func(t *testing.T, what string, got, want error) {
		t.Helper()
		if !sameRefusal(got, want) {
			t.Fatalf("%s: got %v; want the same error text and schema classification as %v", what, got, want)
		}
	}
	assertNodes := func(t *testing.T, what string, got, want []*Node) {
		t.Helper()
		if !document(got...).Equal(document(want...)) {
			t.Fatalf("%s: got\n%s\nwant\n%s", what, readerDump(document(got...)), readerDump(document(want...)))
		}
		gotJSON, gotErr := EncodeTokenJSON(document(got...), nil)
		wantJSON, wantErr := EncodeTokenJSON(document(want...), nil)
		assertRefusal(t, what+" token", gotErr, wantErr)
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Fatalf("%s: parsed token bytes differ", what)
		}
	}
	renders, parses, followers, refusals, verdicts, tokens := 0, 0, 0, 0, 0, 0
	check := func(t *testing.T, original, normalized *Node, writer int) (editCostRendering, editCostRendering) {
		t.Helper()
		got := renderingOf(t, original)
		want := renderingOf(t, normalized)
		renders++
		if got.markdown != want.markdown || !reflect.DeepEqual(got.offsets, want.offsets) || !layoutsAlike(t, got.layout, want.layout, got.markdown, original) {
			t.Fatalf("original and normalized whole renders differ: %q, %+v, %+v; want %q, %+v, %+v",
				got.markdown, got.offsets, got.layout, want.markdown, want.offsets, want.layout)
		}
		if difference := active.Load().readDifference(asWritten(normalized), asWritten(original), skip{}); difference != "" {
			t.Fatalf("independently normalized blocks differ from the written input: %s", difference)
		}
		whole, wholeErr := ParseRendering(got.markdown)
		normalRead, normalErr := ParseRendering(want.markdown)
		assertRefusal(t, "whole parse", wholeErr, normalErr)
		if wholeErr == nil {
			assertNodes(t, "whole parse", whole.Children, normalRead.Children)
		} else {
			refusals++
		}
		groups, groupsErr := renderingBlocks(got.markdown, got.layout)
		assertRefusal(t, "whole parse grouped by block", groupsErr, wholeErr)
		selections := [][]int{indexes(len(got.layout.ends))}
		for index := range got.layout.ends {
			selections = append(selections, []int{index})
		}
		wholePath, normalWholePath := headWholePath(got, original), headWholePath(want, normalized)
		if wholePath != normalWholePath {
			t.Fatalf("the server takes the whole path for the original with %q and for the normalized block with %q", wholePath, normalWholePath)
		}
		for _, touched := range selections {
			for _, index := range touched {
				nodes, stands, err := readTouchedBlock(got.markdown, got.layout, index)
				normalNodes, normalStands, normalErr := readTouchedBlock(want.markdown, want.layout, index)
				assertRefusal(t, fmt.Sprintf("original and normalized block %d", index), err, normalErr)
				if stands != normalStands {
					t.Fatalf("block %d: the layout's records say it reads at its place in the original %v, in the normalized %v", index, stands, normalStands)
				}
				if wholeErr != nil || !stands {
					if wholePath == "" {
						t.Fatalf("block %d: the whole parse refuses (%v) or the layout's records say it does not read at its place (reads there: %v), and the server's verdicts decide the document from its blocks", index, wholeErr, stands)
					}
					continue
				}
				assertRefusal(t, fmt.Sprintf("block %d", index), err, nil)
				assertNodes(t, "block-local and whole parse", nodes, groups[index])
				assertNodes(t, "original and normalized block parses", nodes, normalNodes)
			}
			parses++
		}
		if writer >= 0 {
			if VerbatimTextCause(original.Children[writer], writer == 0) == "" ||
				VerbatimTextCause(asWritten(original).Children[writer], writer == 0) == "" {
				t.Fatal("the original multiline language lost its writer-candidate status")
			}
			if wholeErr == nil {
				if difference := active.Load().readDifference(blockAlone(asWritten(normalized).Children[writer]), blocksAlone(groups[writer]), skip{}); difference != "" {
					t.Fatalf("normalized writer block does not read back: %s", difference)
				}
			}
			if next := got.layout.followerOf(writer); next >= 0 {
				value := got.markdown[got.layout.start(next):got.layout.ends[next]]
				standIns := blockStandIns(value, got.layout.footnoteKeys())
				alone, measure := active.Load().readRenderingBlock(value, false, standIns)
				err := measure.read
				expected, _, _, expectedErr := active.Load().readBlockAtItsPlace(value, false, standIns)
				assertRefusal(t, "server and independent original follower", err, expectedErr)
				if expectedErr == nil {
					assertNodes(t, "server and independent original follower", alone, expected)
				}
				normalValue := want.markdown[want.layout.start(next):want.layout.ends[next]]
				normalStandIns := blockStandIns(normalValue, want.layout.footnoteKeys())
				normalAlone, normalMeasure := active.Load().readRenderingBlock(normalValue, false, normalStandIns)
				normalErr := normalMeasure.read
				normalExpected, _, _, normalExpectedErr := active.Load().readBlockAtItsPlace(normalValue, false, normalStandIns)
				assertRefusal(t, "server and independent normalized follower", normalErr, normalExpectedErr)
				if normalExpectedErr == nil {
					assertNodes(t, "server and independent normalized follower", normalAlone, normalExpected)
				}
				assertRefusal(t, "original and normalized follower", err, normalErr)
				if err == nil {
					assertNodes(t, "original and normalized follower", alone, normalAlone)
				}
				if wholeErr == nil {
					assertRefusal(t, "follower in a readable document", err, nil)
					assertNodes(t, "follower alone and whole parse", alone, groups[next])
				}
				followers++
			}
		}
		assertRefusal(t, "whole document verdict", RefuseMisreadDocument(original), RefuseMisreadDocument(normalized))
		return got, want
	}
	nextBlocks := narrowedNextBlocks()
	for _, refusal := range readingRefusals() {
		value := refusal.markdown
		nextBlocks = append(nextBlocks, struct {
			name  string
			block func() *Node
		}{"refusal: " + refusal.name, func() *Node { return readingRefusalFixture(value) }})
	}
	rows, inapplicable := 0, 0
	for _, place := range narrowedPlaces() {
		for _, next := range nextBlocks {
			if place.last && next.block != nil {
				continue
			}
			for _, code := range []string{"x := 1", "code"} {
				t.Run(place.name+"/"+next.name+"/"+code, func(t *testing.T) {
					original, normalized := document(), document()
					if !place.first {
						original.Children = append(original.Children, paragraph("An intro paragraph."))
						normalized.Children = append(normalized.Children, paragraph("An intro paragraph."))
					}
					writer := len(original.Children)
					original.Children = append(original.Children, place.hold(codeBlockOf("`\n~~~", code)))
					normalized.Children = append(normalized.Children, place.hold(codeBlockOf("`", "~~~\n"+code)))
					if next.block != nil {
						original.Children = append(original.Children, next.block())
						normalized.Children = append(normalized.Children, next.block())
					}
					assertRefusal(t, "placement validation", original.Validate(), normalized.Validate())
					if !place.admits(narrowedWriter{inline: false}) {
						if original.Validate() == nil {
							t.Fatal("the schema admits a placement listed as inapplicable")
						}
						inapplicable++
						return
					}
					rows++
					before, normalBefore := check(t, original, normalized, writer)
					live, fragment := yjsDocument(t, original)
					checkToken := func(touched []int, blocks []*Node) {
						got, err := token(live, fragment, touched, blocks)
						want, wantErr := wholeStreamedToken(live, fragment, touched, blocks)
						assertRefusal(t, "streamed and whole token", err, wantErr)
						if got != want {
							t.Fatalf("streamed token %q; whole token %q", got, want)
						}
						tokens++
					}
					checkToken(nil, nil)
					changes, normalChanges := corpusWrites(t, original), corpusWrites(t, normalized)
					for index, block := range original.Children {
						if edited(block) != nil {
							changes = append(changes, editedAt(t, original, index))
							normalChanges = append(normalChanges, editedAt(t, normalized, index))
						}
					}
					// Deleting the writer is the docs repair fixture, not just an edit beside it.
					changes = append(changes, newBlockChanger(original, "deleted", "writer repaired").keep(writer).remove().done())
					normalChanges = append(normalChanges, newBlockChanger(normalized, "deleted", "writer repaired").keep(writer).remove().done())
					for index, change := range changes {
						// Removing the only block is outside the schema on both sides.
						if len(change.next.Children) == 0 {
							continue
						}
						normalChange := normalChanges[index]
						afterWriter := writer
						if change.kind == "deleted" {
							afterWriter = -1
						}
						check(t, change.next, normalChange.next, afterWriter)
						want := wholeMisreadVerdict(original, before.layout, change.next, change.runs)
						got := verdict(original, before.layout, change.next, change.runs)
						assertRefusal(t, change.name+" verdict", got, want)
						normalWant := wholeMisreadVerdict(normalized, normalBefore.layout, normalChange.next, normalChange.runs)
						normalGot := verdict(normalized, normalBefore.layout, normalChange.next, normalChange.runs)
						assertRefusal(t, change.name+" normalized verdict", normalGot, normalWant)
						assertRefusal(t, change.name+" original and normalized verdicts", got, normalGot)
						verdicts++
						ok, why := s.splice(t, change.name, before, change)
						normalOK, normalWhy := s.splice(t, change.name+" normalized", normalBefore, normalChange)
						if ok != normalOK || why != normalWhy {
							t.Fatalf("%s: splice decision %v (%q), normalized %v (%q)", change.name, ok, why, normalOK, normalWhy)
						}
						touched := touchedBlocks(change)
						if len(change.next.Children) == len(original.Children) {
							blocks := make([]*Node, len(touched))
							for at, block := range touched {
								blocks[at] = change.next.Children[block]
							}
							checkToken(touched, blocks)
						}
					}
				})
			}
		}
	}
	if rows == 0 || refusals == 0 || followers == 0 || verdicts == 0 || tokens == 0 {
		t.Fatal("the equality matrix did not exercise every oracle, including refusals")
	}
	t.Logf("placements/followers: %d applicable, %d inapplicable; renders %d, block parses %d, followers %d, refused parses %d, verdicts %d, tokens %d; splice comparisons %d (%d spliced, %d declined)",
		rows, inapplicable, renders, parses, followers, refusals, verdicts, tokens, s.edits, s.spliced, s.declined)
}
