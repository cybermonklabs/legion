//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	wholeBlockTail = "Last of all, rehearse the rollback."
	newerBlockTail = "Last of all, rehearse the restore."
)

func wholeBlockContent(issueKey, tail string) string {
	return "Read [the deploy guide](https://example.com/guide) and dispatch://" + issueKey + "/spec#b-r2 first.\n\n" +
		strings.Repeat("Then **ship** it. ", 30) + tail
}

func wordsOfWholeBlock(issueKey, tail string) string {
	return "Read the deploy guide and dispatch://" + issueKey + "/spec#b-r2 first. " + strings.Repeat("Then ship it. ", 30) + tail
}

func requireWholeBlockTree(t *testing.T, what string, tree json.RawMessage, issueKey, tail string) {
	t.Helper()
	content := wholeBlockContent(issueKey, tail)
	if before := len([]rune(strings.TrimSuffix(content, tail))); before <= refs.BlockExcerptRunes {
		t.Fatalf("the content before its tail is %d runes, too few to carry the tail past the stored excerpt", before)
	}
	want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(content, pmdoc.DisplayLatest, nil))
	if got := apitest.SameShape(t, tree); !bytes.Equal(got, want) {
		t.Errorf("%s is\n\t%s\nwant the tree of its whole content %q\n\t%s", what, got, content, want)
	}
	for _, kept := range []string{"the deploy guide", "https://example.com/guide", "dispatch://" + issueKey + "/spec#b-r2", "ship", tail} {
		if !strings.Contains(string(tree), kept) {
			t.Errorf("%s holds no %q:\n\t%s", what, kept, tree)
		}
	}
	for _, opening := range []string{"requirement{", "check{", "plan_task{", "serves", "surface"} {
		if strings.Contains(string(tree), opening) {
			t.Errorf("%s holds %q, a word of a typed block's opening line:\n\t%s", what, opening, tree)
		}
	}
}

func referenceTargetOf(t *testing.T, handler http.Handler, reference string) displaymodel.ReferenceTarget {
	t.Helper()
	members := apitest.DecodeBody[displaymodel.ReferenceTargets](t, apitest.TreesRequest(t, handler, apitest.ReferenceTargetsOf(reference), true)).Targets
	if len(members) != 1 {
		t.Fatalf("the read of %s answered %d members, want 1", reference, len(members))
	}
	return members[0]
}

// If this test fails because it is brittle, delete it.
func TestTheCoverageReadCarriesARequirementsContentWhole(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	const nested, deep, footnoted = "Nested in a quote.", "Deep in a nested list.", "In a footnote."
	issue := apitest.CreateInteractionIssue(t, handler, "TBT", "Whole requirements",
		":::requirement{#r1}\n"+wholeBlockContent("TBT-1", wholeBlockTail)+"\n:::\n\n"+
			":::requirement{#r2}\nAn answered ask leaves the list.\n:::\n\n"+
			"> :::requirement{#r3}\n> "+nested+"\n> :::\n\n"+
			"- a\n  - b\n\n    :::requirement{#r4}\n    "+deep+"\n    :::\n\n"+
			"See the note.[^1]\n\n[^1]: A note.\n\n    :::requirement{#r5}\n    "+footnoted+"\n    :::\n\n"+
			":::requirement{#r6}\nRead the note[^1] first.\n:::\n")
	if issue.Key != "TBT-1" {
		t.Fatalf("the issue is %s, want TBT-1, which the requirement's reference names", issue.Key)
	}
	target := "/api/v1/issues/" + issue.Key + "/coverage"

	requireWholeBlockTree(t, "r1's text_tree", apitest.TreeAt(t, handler, target, "requirements.0.text_tree"),
		issue.Key, wholeBlockTail)
	const plain = "An answered ask leaves the list."
	if got, want := apitest.SameShape(t, apitest.TreeAt(t, handler, target, "requirements.1.text_tree")),
		apitest.SameShape(t, pmdoc.DisplayJSONWithout(plain, pmdoc.DisplayLatest, nil)); !bytes.Equal(got, want) {
		t.Errorf("r2's text_tree is\n\t%s\nwant the tree of %q\n\t%s", got, plain, want)
	}
	quoted := apitest.StoredBlockText(t, database, issue.PrimaryArtifactID, "r3")
	if !strings.HasPrefix(quoted, ":::requirement{#r3}") {
		t.Fatalf("r3's stored text is %q, want its slice from its opening line", quoted)
	}
	for index, content := range map[int]string{2: nested, 3: deep, 4: footnoted} {
		path := "requirements." + strconv.Itoa(index) + ".text_tree"
		if got, want := apitest.SameShape(t, apitest.TreeAt(t, handler, target, path)),
			apitest.SameShape(t, pmdoc.DisplayJSONWithout(content, pmdoc.DisplayLatest, nil)); !bytes.Equal(got, want) {
			t.Errorf("%s is\n\t%s\nwant the tree of its content %q\n\t%s", path, got, content, want)
		}
	}

	coverage := apitest.DecodeBody[displaymodel.IssueCoverage](t, apitest.TreesRequest(t, handler, target, true))
	if got := apitest.RequirementOf(t, coverage, "r1").Text; got != wordsOfWholeBlock(issue.Key, wholeBlockTail) {
		t.Errorf("r1's text = %q, want its words, the link's text kept and its target dropped, %q", got, wordsOfWholeBlock(issue.Key, wholeBlockTail))
	}
	apitest.RequireFootnotedTree(t, "r6's text_tree", apitest.TreeAt(t, handler, target, "requirements.5.text_tree"),
		&apitest.FootnotedReference{Label: "1", Follows: "Read the note"}, "Read the note", " first.")
	for _, id := range []string{"r1", "r3", "r4", "r5", "r6"} {
		member := referenceTargetOf(t, handler, "dispatch://"+issue.Key+"/spec#b-"+id)
		if got := apitest.RequirementOf(t, coverage, id).TextTree; member.TextTree == nil || !bytes.Equal(got, member.TextTree) {
			t.Errorf("%s's text_tree is\n\t%s\nin the coverage read and\n\t%s\nin the batched reference read, want the same bytes",
				id, got, member.TextTree)
		}
	}
}

func TestTheCoverageReadCarriesTheFootnoteReferencesTheDocumentHolds(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	rows := []struct {
		id, content, words string
		reference          *apitest.FootnotedReference
		around             []string
	}{
		{id: "r1", content: "Read the note[^k1] first.", words: "Read the note first.",
			reference: &apitest.FootnotedReference{Label: "k1", Follows: "Read the note"},
			around:    []string{"Read the note", " first."}},
		{id: "r2", content: "[note[^k1]](https://example.com) first.", words: "note first.",
			reference: &apitest.FootnotedReference{Label: "k1", Follows: "note", FollowsLink: true},
			around:    []string{"note", " first."}},
		{id: "r3", content: "The result[^k1]: it holds.", words: "The result : it holds.",
			reference: &apitest.FootnotedReference{Label: "k1", Follows: "The result"},
			around:    []string{"The result", ": it holds."}},
		{id: "r4", content: "Read the note[^zz] first.", words: "Read the note[^zz] first.",
			around: []string{"Read the note[^zz] first."}},
		{id: "r5", content: "Read the note\\[^k1] first.", words: "Read the note[^k1] first.",
			around: []string{"Read the note[^k1] first."}},
	}
	var spec strings.Builder
	for _, row := range rows {
		spec.WriteString(":::requirement{#" + row.id + "}\n" + row.content + "\n:::\n\n")
	}
	spec.WriteString("[^k1]: The note.\n")
	issue := apitest.CreateInteractionIssue(t, handler, "TBF", "Footnoted requirements", spec.String())
	target := "/api/v1/issues/" + issue.Key + "/coverage"

	coverage := apitest.DecodeBody[displaymodel.IssueCoverage](t, apitest.TreesRequest(t, handler, target, true))
	for index, row := range rows {
		apitest.RequireFootnotedTree(t, row.id+" "+strconv.Quote(row.content),
			apitest.TreeAt(t, handler, target, "requirements."+strconv.Itoa(index)+".text_tree"), row.reference, row.around...)
		if got := apitest.RequirementOf(t, coverage, row.id).Text; got != row.words {
			t.Errorf("%s %q: text = %q, want the requirement's words, %q", row.id, row.content, got, row.words)
		}
	}
}

const callsUndefinedFootnote = "Read the note[^zz] first."

func requireCallsAsTheDocumentReadsThem(t *testing.T, defined, undefined json.RawMessage) {
	t.Helper()
	apitest.RequireFootnotedTree(t, "the block holding "+strconv.Quote(apitest.CallsDefinedFootnote), defined,
		&apitest.FootnotedReference{Label: "k1", Follows: "Read the note"}, "Read the note", " first.")
	apitest.RequireFootnotedTree(t, "the block holding "+strconv.Quote(callsUndefinedFootnote), undefined, nil, callsUndefinedFootnote)
}

func TestTheResultsReadCarriesTheFootnoteReferencesTheDocumentHolds(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TBF", "Footnoted checks", apitest.TwoRequirements)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1 surface=\"cli\" run=\"go test ./...\"}\n"+apitest.CallsDefinedFootnote+"\n:::\n\n"+
			":::check{#c2 surface=\"cli\" run=\"go test ./...\"}\n"+callsUndefinedFootnote+"\n:::\n\n"+
			apitest.FootnoteDefinedOutside)
	target := "/api/v2/issues/" + issue.Key + "/checks"
	requireCallsAsTheDocumentReadsThem(t, apitest.TreeAt(t, handler, target, "items.0.text_tree"),
		apitest.TreeAt(t, handler, target, "items.1.text_tree"))
}

// TestTheResultsReadAtAPastTimeDrawsEachChecksTextAtThatTime: a check's tree at a past time is the
// one its read gave then, for a check at the top of the document and for one in a quote, whose
// stored text holds the quote's marks, although both checks say something else now.
func TestTheResultsReadAtAPastTimeDrawsEachChecksTextAtThatTime(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TBP", "Checks at a past time", apitest.TwoRequirements)
	save := func(word string) {
		t.Helper()
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			":::check{#c1 surface=\"cli\" run=\"go test ./...\"}\nThe **"+word+"** server answers.\n\nThen the "+word+" client reads.\n:::\n\n"+
				"> :::check{#c2 surface=\"cli\" run=\"go test ./...\"}\n> The quoted **"+word+"** server answers.\n>\n> Then the quoted "+word+" client reads.\n> :::\n")
	}
	target := "/api/v1/issues/" + issue.Key + "/results"
	paths := []string{"checks.0.text_tree", "checks.1.text_tree"}
	drawn := func(target string) []string {
		t.Helper()
		trees := make([]string, len(paths))
		for index, path := range paths {
			trees[index] = string(apitest.SameShape(t, apitest.TreeAt(t, handler, target, path)))
		}
		return trees
	}

	save("earlier")
	then := drawn(target)
	cut := testserver.SettledResultsCut(t, database, served)
	save("later")
	now, past := drawn(target), drawn(testserver.WithAsOf(t, target, cut))
	for index, path := range paths {
		if !strings.Contains(then[index], "earlier") || !strings.Contains(now[index], "later") {
			t.Errorf("%s was\n\t%s\nand is\n\t%s\nwant the earlier text and then the later one", path, then[index], now[index])
		}
		if past[index] != then[index] {
			t.Errorf("%s at the past time is\n\t%s\nwant the tree the read gave then\n\t%s", path, past[index], then[index])
		}
	}
}

func TestTheReferenceTargetsReadCarriesTheFootnoteReferencesTheDocumentHolds(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	const paragraph = "A plain paragraph reads the note[^k1] too."
	issue := apitest.CreateInteractionIssue(t, handler, "TBF", "Footnoted requirements",
		":::requirement{#r1}\n"+apitest.CallsDefinedFootnote+"\n:::\n\n"+
			":::requirement{#r2}\n"+callsUndefinedFootnote+"\n:::\n\n"+
			paragraph+"\n\n"+apitest.FootnoteDefinedOutside)
	paragraphID := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)[paragraph]
	if paragraphID == "" {
		t.Fatalf("the spec lists no block for its paragraph %q", paragraph)
	}
	for _, id := range []string{"r1", "r2", paragraphID} {
		if stored := apitest.StoredBlockText(t, database, issue.PrimaryArtifactID, id); strings.Contains(stored, "]:") {
			t.Fatalf("%s's stored text %q holds a footnote definition, want the call alone", id, stored)
		}
	}
	read := apitest.DecodeBody[displaymodel.ReferenceTargets](t, apitest.TreesRequest(t, handler, apitest.ReferenceTargetsOf(
		"dispatch://"+issue.Key+"/spec#b-r1", "dispatch://"+issue.Key+"/spec#b-r2",
		"dispatch://"+issue.Key+"/spec#b-"+text.EncodeBlockID(paragraphID)), true)).Targets
	if len(read) != 3 || read[0].TextTree == nil || read[1].TextTree == nil || read[2].TextTree == nil {
		t.Fatalf("the read answered %#v, want r1, r2 and the paragraph, each with a text_tree", read)
	}
	requireCallsAsTheDocumentReadsThem(t, json.RawMessage(read[0].TextTree), json.RawMessage(read[1].TextTree))
	apitest.RequireFootnotedTree(t, "the paragraph "+strconv.Quote(paragraph), json.RawMessage(read[2].TextTree),
		&apitest.FootnotedReference{Label: "k1", Follows: "A plain paragraph reads the note"}, "A plain paragraph reads the note", " too.")
}

type blockInContainers struct {
	name, opener, prefix, bare string
	code, follows              string
	typed, ambiguous           bool
	items                      []string
}

func (row blockInContainers) Stored() string {
	return strings.ReplaceAll(row.bare, "\n", "\n"+row.prefix)
}

func listOf(words, row string, names ...string) (items []string, bare string) {
	items = make([]string, len(names))
	for index, name := range names {
		items[index] = "The " + words + " item " + name + " of " + row + "."
	}
	return items, "- " + strings.Join(items, "\n- ")
}

func listInAListItem(words, row, name string) blockInContainers {
	items, bare := listOf(words, row, "b", "c")
	return blockInContainers{name: name, opener: "- The " + words + " outer item of " + row + ".\n  ", prefix: "  ",
		items: items, bare: bare}
}

func blocksInContainers(words string) []blockInContainers {
	line := func(row string) string { return "The " + words + " fence of " + row + " writes [^1] in its code." }
	fenced := func(line string) string { return "```\n" + line + "\n```" }
	requirement := "The " + words + " requirement calls"
	quoted, quotedList := listOf(words, "row 8", "x", "y")
	quotedCode := "> " + line("row 12")
	return []blockInContainers{
		{name: "row 1: a fenced code block in a list item",
			opener: "10. The " + words + " item holds code.\n\n    ", prefix: "    ",
			code: line("row 1"), bare: fenced(line("row 1"))},
		{name: "row 2: a fenced code block in a quote", opener: "> ", prefix: "> ",
			code: line("row 2"), bare: fenced(line("row 2"))},
		{name: "row 3: a paragraph of two lines in a quote", opener: "> ", prefix: "> ",
			follows: "Its second line calls",
			bare:    "The " + words + " quote opens with these words.\\\nIts second line calls[^1] the note."},
		{name: "row 4: a fenced code block in a list nested in a list item",
			opener: "- The " + words + " outer item.\n\n  - The " + words + " inner item.\n\n    ", prefix: "    ",
			code: line("row 4"), bare: fenced(line("row 4"))},
		{name: "row 5: a paragraph of two lines at the top level, the control",
			follows: "Its next line calls",
			bare:    "The " + words + " paragraph opens with these words.\\\nIts next line calls[^1] the note."},
		{name: "row 6: a requirement in a quote", opener: "> ", prefix: "> ", typed: true,
			follows: requirement, bare: ":::requirement{#r6}\n" + requirement + "[^1] the note.\n:::"},
		listInAListItem(words, "row 7", "row 7: a list nested in a list item"),
		{name: "row 8: a list in a quote", opener: "> ", prefix: "> ", items: quoted, bare: quotedList},
		{name: "row 12: an ambiguous block, a fenced code block in a quote whose bytes the code block before it holds after another lead",
			opener: "> ````\n> > ```\n> " + quotedCode + "\n> ```\n> ````\n>\n> ", prefix: "> ", ambiguous: true,
			code: quotedCode, bare: fenced(quotedCode)},
	}
}

type placedBlocks struct {
	rows          []blockInContainers
	document      model.Artifact
	blocks, twins []string
}

func uploadBlocksInContainers(t *testing.T, handler http.Handler, database *store.Store, key, words string, rows []blockInContainers) placedBlocks {
	t.Helper()
	placed := placedBlocks{rows: rows}
	written, bare := make([]string, len(placed.rows)), make([]string, len(placed.rows))
	for index, row := range placed.rows {
		written[index], bare[index] = row.opener+row.Stored(), row.bare
	}
	const note = "\n\n[^1]: The note.\n"
	placed.document = testserver.UploadIssueDocument(t, handler, key, words+"-in-containers.md", strings.Join(written, "\n\n")+note)
	twins := testserver.UploadIssueDocument(t, handler, key, words+"-at-the-top-level.md",
		strings.Join(bare, "\n\nThe "+words+" twins go on.\n\n")+note)
	ids, twinIDs := testserver.BlockIDsByText(t, handler, placed.document.ID), testserver.BlockIDsByText(t, handler, twins.ID)
	for _, row := range placed.rows {
		id, twin := ids[row.Stored()], twinIDs[row.bare]
		if id == "" || twin == "" {
			t.Fatalf("%s: the documents list the blocks %v and %v, want %q in the first and %q in the second",
				row.name, ids, twinIDs, row.Stored(), row.bare)
		}
		if stored := apitest.StoredBlockText(t, database, placed.document.ID, id); stored != row.Stored() {
			t.Fatalf("%s: the block's stored text is %q, want %q, its lines after the first carrying its containers' prefix %q",
				row.name, stored, row.Stored(), row.prefix)
		}
		if stored := apitest.StoredBlockText(t, database, twins.ID, twin); stored != row.bare {
			t.Fatalf("%s: the twin's stored text is %q, want %q", row.name, stored, row.bare)
		}
		placed.blocks = append(placed.blocks, refs.BlockRef("dispatch://"+key+"/artifact/"+placed.document.Slug, id))
		placed.twins = append(placed.twins, refs.BlockRef("dispatch://"+key+"/artifact/"+twins.Slug, twin))
	}
	return placed
}

func requireTreeWithoutPrefix(t *testing.T, what string, row blockInContainers, got, twin json.RawMessage, content bool) {
	t.Helper()
	if !bytes.Equal(got, twin) {
		t.Errorf("%s of the block stored as %q is\n\t%s\nwant the one the same read answers for its twin %q\n\t%s",
			what, row.Stored(), got, row.bare, twin)
	}
	var root apitest.FootnotedTreeNode
	if err := json.Unmarshal(got, &root); err != nil {
		t.Fatalf("decode the tree %s: %v", got, err)
	}
	switch {
	case row.code != "":
		if want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(row.bare, pmdoc.DisplayLatest, nil)); !bytes.Equal(apitest.SameShape(t, got), want) {
			t.Errorf("%s is\n\t%s\nwant the tree of the code block written with no prefix %q\n\t%s", what, got, row.bare, want)
		}
		if code := apitest.ReadFootnotedTree(t, got).Text; len(root.Content) != 1 || root.Content[0].Type != "code_block" || code != row.code {
			t.Errorf("%s holds the text %q, want one code block whose code is %q alone:\n\t%s", what, code, row.code, got)
		}
		apitest.RequireFootnotedTree(t, what, got, nil, row.code)
	case row.typed && !content:
	case row.items != nil:
		if len(root.Content) != 1 || root.Content[0].Type != "bullet_list" || len(root.Content[0].Content) != len(row.items) {
			t.Errorf("%s is\n\t%s\nwant one bullet list of the %d items %q", what, got, len(row.items), row.items)
			break
		}
		for index, item := range root.Content[0].Content {
			alone := len(item.Content) == 1 && item.Content[0].Type == "paragraph"
			var words strings.Builder
			if alone {
				for _, inline := range item.Content[0].Content {
					words.WriteString(inline.Text)
				}
			}
			if item.Type != "list_item" || !alone || words.String() != row.items[index] {
				t.Errorf("%s holds as its item %d\n\t%+v\nwant a list item holding the paragraph %q alone, with no list and no quote in it:\n\t%s",
					what, index+1, item, row.items[index], got)
			}
		}
	default:
		if len(root.Content) != 1 || root.Content[0].Type != "paragraph" {
			t.Errorf("%s is\n\t%s\nwant one paragraph", what, got)
		}
		apitest.RequireFootnotedTree(t, what, got, &apitest.FootnotedReference{Label: "1", Follows: row.follows}, row.follows, " the note.")
		for _, opening := range []string{":::", "requirement{"} {
			if strings.Contains(string(got), opening) {
				t.Errorf("%s holds %q, of a directive line or a closing fence:\n\t%s", what, opening, got)
			}
		}
	}
}

func requireAmbiguousBlocks(t *testing.T, handler http.Handler, database *store.Store, placed placedBlocks) {
	t.Helper()
	ids := testserver.BlockIDsByText(t, handler, placed.document.ID)
	for _, row := range placed.rows {
		if !row.ambiguous {
			continue
		}
		block := refs.DocumentBlock{ArtifactID: placed.document.ID, BlockID: ids[row.Stored()]}
		text := apitest.StoredBlockText(t, database, block.ArtifactID, block.BlockID)
		outermost, err := refs.OutermostContainers(context.Background(), database.Pool, []refs.DocumentBlock{block})
		if err != nil {
			t.Fatalf("%s: read the block's outermost container: %v", row.name, err)
		}
		outer, held := outermost.Of(block)
		if text != row.Stored() || !held || outer != row.opener+text {
			t.Fatalf("%s: the block's stored text is %q and its outermost container's %q (held %t), want %q and %q",
				row.name, text, outer, held, row.Stored(), row.opener+row.Stored())
		}
		var starts []int
		var leads, prefixes []string
		for from := 1; from <= len(outer)-len(text); {
			found := strings.Index(outer[from:], text)
			if found < 0 {
				break
			}
			start := from + found
			lead := outer[graphkit.LineStartForTest(outer, start):start]
			if prefix, allowed := graphkit.ContainerPrefixForTest(lead); allowed {
				starts, leads, prefixes = append(starts, start), append(leads, lead), append(prefixes, prefix)
			}
			from = start + 1
		}
		last := len(starts) - 1
		if last < 1 || starts[last] != len(row.opener) || prefixes[last] != row.prefix || prefixes[0] == row.prefix {
			t.Fatalf("%s: the block's text stands in its outermost container at the starts %v, after the leads %q, which write the prefixes %q; want two or more, the last at %d, the block's own, writing %q, and the first writing another prefix",
				row.name, starts, leads, prefixes, len(row.opener), row.prefix)
		}
		if placedAt, _ := placedPrefix(outer, text); placedAt != prefixes[0] {
			t.Fatalf("%s: placedPrefix answers %q, want %q, the prefix the lead %q of the first start writes",
				row.name, placedAt, prefixes[0], leads[0])
		}
		if first, own := core.WithoutPrefixForTest(text, prefixes[0]), core.WithoutPrefixForTest(text, row.prefix); first == own {
			t.Fatalf("%s: the block's text taken off with %q is %q, as with its own prefix %q; want another text",
				row.name, prefixes[0], first, row.prefix)
		}
		markdown := apitest.VersionText(t, database, placed.document.ID, 1)
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatalf("%s: parse the document's markdown %q: %v", row.name, markdown, err)
		}
		if rendering, _, err := pmdoc.RenderWithBlockOffsets(tree); err != nil || rendering != markdown {
			t.Fatalf("%s: the rendering of the document's parse is %q (%v), want its markdown %q", row.name, rendering, err, markdown)
		}
	}
}

func TestTheReferenceTargetsReadDrawsABlockInAListItemOrAQuoteAsItsDocumentDoes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "TBO")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "TBO")
	placed := uploadBlocksInContainers(t, handler, database, issue.Key, "kittiwake", blocksInContainers("kittiwake"))
	requireAmbiguousBlocks(t, handler, database, placed)

	for _, state := range []string{"ready", "rebuild-marked"} {
		t.Run(state, func(t *testing.T) {
			if state == "rebuild-marked" {
				apitest.SeedExec(t, database, "mark documents for a block index rebuild", refs.RebuildMarkStatement, refs.BlockIndexMarkingRule)
				if indexed := apitest.BlockIndexVersion(t, database, placed.document.ID); indexed != nil {
					t.Fatalf("the rebuild mark left the block index at version %d, want no version", *indexed)
				}
			}
			read := apitest.DecodeBody[displaymodel.ReferenceTargets](t, apitest.TreesRequest(t, handler,
				apitest.ReferenceTargetsOf(slices.Concat(placed.blocks, placed.twins)...), true)).Targets
			if len(read) != 2*len(placed.rows) {
				t.Fatalf("the read answered %d members, want one for each of the %d blocks and one for each twin", len(read), len(placed.rows))
			}
			for index, row := range placed.rows {
				member, twin := read[index], read[len(placed.rows)+index]
				if member.TextTree == nil || twin.TextTree == nil {
					t.Fatalf("%s: the members %#v and %#v, want each with a text_tree", row.name, member, twin)
				}
				t.Run(row.name, func(t *testing.T) {
					requireTreeWithoutPrefix(t, "the member's text_tree", row, json.RawMessage(member.TextTree), json.RawMessage(twin.TextTree), true)
				})
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestATypedBlockInAListItemWhoseRowRecordsNoContainerReadsAsTheCoverageReadDoes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	const content = "The guillemot requirement opens on this line.\\\nIts second line stands four columns in."
	indented := ":::requirement{#r1}\n    " + strings.ReplaceAll(content, "\n", "\n    ") + "\n    :::"
	issue := apitest.CreateInteractionIssue(t, handler, "TBG", "Unrecorded containers",
		"10. The guillemot item holds a requirement.\n\n    "+indented+"\n")
	if stored := apitest.StoredBlockText(t, database, issue.PrimaryArtifactID, "r1"); stored != indented {
		t.Fatalf("r1's stored text is %q, want %q, its lines after the first four columns in", stored, indented)
	}
	ctx := context.Background()
	row := func() (parent, kind, address string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(parent_block_id, ''), coalesce(node_kind, ''), coalesce(node_address, '')
			from document_blocks where artifact_id = $1 and block_id = $2
		`, issue.PrimaryArtifactID, "r1").Scan(&parent, &kind, &address); err != nil {
			t.Fatalf("read r1's row of document_blocks: %v", err)
		}
		return parent, kind, address
	}
	parent, kind, address := row()
	if parent == "" || kind == "" || address == "" {
		t.Fatalf("r1's row records the container %q and the node %q at %q, want the list that holds it and its node",
			parent, kind, address)
	}
	unset, err := database.Pool.Exec(ctx, `update document_blocks set parent_block_id = null where artifact_id = $1 and block_id = $2`,
		issue.PrimaryArtifactID, "r1")
	if err != nil || unset.RowsAffected() != 1 {
		t.Fatalf("set r1's parent_block_id to null: %d rows, %v, want 1 row", unset.RowsAffected(), err)
	}
	if after, afterKind, afterAddress := row(); after != "" || afterKind != kind || afterAddress != address {
		t.Fatalf("r1's row records the container %q and the node %q at %q, want none and the node %q at %q it recorded",
			after, afterKind, afterAddress, kind, address)
	}

	coverage := apitest.DecodeBody[displaymodel.IssueCoverage](t, apitest.TreesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/coverage", true))
	covered := json.RawMessage(apitest.RequirementOf(t, coverage, "r1").TextTree)
	if want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(content, pmdoc.DisplayLatest, nil)); covered == nil || !bytes.Equal(apitest.SameShape(t, covered), want) {
		t.Errorf("the coverage read's text_tree of r1 is\n\t%s\nwant the tree of its content %q\n\t%s", covered, content, want)
	}
	member := referenceTargetOf(t, handler, "dispatch://"+issue.Key+"/spec#b-r1")
	if member.TextTree == nil || !bytes.Equal(member.TextTree, covered) {
		t.Errorf("the batched reference read's text_tree of r1, whose row records no container, is\n\t%s\nwant the coverage read's, the tree of its content %q:\n\t%s",
			member.TextTree, content, covered)
	}
}

func TestTheReferenceTargetsReadReadsTheNotesOfAtMostSixteenDocuments(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "TBL")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "TBL")
	paragraphs := make([]string, 18)
	references := make([]string, len(paragraphs))
	for index := range paragraphs {
		words := "Batched document " + strconv.Itoa(index)
		paragraph := words + " reads no note."
		markdown := paragraph + "\n"
		if index > 0 {
			paragraph = words + " reads the note[^k1] first."
			markdown = paragraph + "\n\n[^k1]: The note of " + words + ".\n"
		}
		document := testserver.UploadIssueDocument(t, handler, issue.Key, "batched-"+strconv.Itoa(index)+".md", markdown)
		id := testserver.BlockIDsByText(t, handler, document.ID)[paragraph]
		if id == "" {
			t.Fatalf("document %d lists no block for its paragraph %q", index, paragraph)
		}
		if stored := apitest.StoredBlockText(t, database, document.ID, id); strings.Contains(stored, "]:") {
			t.Fatalf("document %d's paragraph's stored text %q holds a footnote definition, want the call alone", index, stored)
		}
		paragraphs[index] = paragraph
		references[index] = refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+document.Slug, id)
	}
	target := apitest.ReferenceTargetsOf(references...)

	first := apitest.TreesRequest(t, handler, target, true)
	read := apitest.DecodeBody[displaymodel.ReferenceTargets](t, first).Targets
	if len(read) != len(paragraphs) {
		t.Fatalf("the read answered %d members, want one for each of the %d documents' paragraphs", len(read), len(paragraphs))
	}
	for index, member := range read {
		what := "document " + strconv.Itoa(index) + "'s paragraph " + strconv.Quote(paragraphs[index])
		if member.TextTree == nil {
			t.Fatalf("%s: the member %#v carries no text_tree", what, member)
		}
		tree, words := json.RawMessage(member.TextTree), "Batched document "+strconv.Itoa(index)+" reads the note"
		switch {
		case index == 0:
			apitest.RequireFootnotedTree(t, what, tree, nil, paragraphs[index])
		case index <= 16:
			apitest.RequireFootnotedTree(t, what, tree, &apitest.FootnotedReference{Label: "k1", Follows: words}, words, " first.")
		default:
			apitest.RequireFootnotedTree(t, what+", the seventeenth document that calls a note", tree, nil, paragraphs[index])
		}
	}

	again := apitest.TreesRequest(t, handler, target, true)
	if etag, repeated := first.Header().Get("ETag"), again.Header().Get("ETag"); etag == "" || repeated != etag {
		t.Errorf("the request sent again carries the ETag %q, and the first %q, want the first's tag again", repeated, etag)
	}
	repeated := apitest.DecodeBody[displaymodel.ReferenceTargets](t, again).Targets
	if len(repeated) != len(read) {
		t.Fatalf("the request sent again answered %d members, want the %d of the first", len(repeated), len(read))
	}
	for index := range read {
		if !bytes.Equal(repeated[index].TextTree, read[index].TextTree) {
			t.Errorf("document %d's paragraph: the request sent again answers the tree\n\t%s\nwant the first's\n\t%s",
				index, repeated[index].TextTree, read[index].TextTree)
		}
	}
}

func TestTheResultsReadCarriesAChecksContentWhole(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TBT", "Whole checks", apitest.TwoRequirements)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n"+wholeBlockContent(issue.Key, wholeBlockTail)+"\n:::\n")
	target := "/api/v2/issues/" + issue.Key + "/checks"

	requireWholeBlockTree(t, "k1's text_tree", apitest.TreeAt(t, handler, target, "items.0.text_tree"),
		issue.Key, wholeBlockTail)

	read := apitest.DecodeBody[core.PageForTest[displaymodel.CheckBlock]](t, apitest.TreesRequest(t, handler, target, true))
	if got := apitest.CheckOf(t, apitest.IssueResults{Checks: read.Items}, "k1").Text; got != wordsOfWholeBlock(issue.Key, wholeBlockTail) {
		t.Errorf("k1's text = %q, want its words, the link's text kept and its target dropped, %q", got, wordsOfWholeBlock(issue.Key, wholeBlockTail))
	}
}

func TestTheReferenceTargetsReadCarriesATypedBlocksContentWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &testserver.RoundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    traced,
		Identity: apitest.HeaderIdentity(database),
		Settle:   time.Hour,
	})
	apitest.CreateReferenceAPIProject(t, handler, "TBT")
	issue := apitest.CreateSpecIssue(t, handler, "TBT", apitest.TwoRequirements)
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md",
		"A paragraph of the plan.\n\n"+
			":::plan_task{#t1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\"}\n"+wholeBlockContent(issue.Key, wholeBlockTail)+"\n:::\n")
	planRef := "dispatch://" + issue.Key + "/artifact/" + plan.Artifact.Slug
	paragraphID := testserver.BlockIDsByText(t, handler, plan.Artifact.ID)["A paragraph of the plan."]
	if paragraphID == "" {
		t.Fatalf("the plan lists no block for its paragraph")
	}
	notes := make([]string, 20)
	for index := range notes {
		notes[index] = "Note " + strconv.Itoa(index+1) + " of the twenty."
	}
	const quotedWords, listed = "Nested in a quote.", "Nested in a list."
	const deep, footnoted = "Deep in a nested list.", "In a footnote."
	const numbered = "Nested in item 10.\n\nIts second paragraph."
	notesDocument := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md",
		"> :::requirement{#q1}\n> "+quotedWords+"\n> :::\n\n"+
			"- An item:\n\n  :::requirement{#l1}\n  "+listed+"\n  :::\n\n"+
			"10. An item:\n\n    :::requirement{#l10}\n    "+strings.ReplaceAll(numbered, "\n\n", "\n\n    ")+"\n    :::\n\n"+
			"- a\n  - b\n\n    :::requirement{#r2}\n    "+deep+"\n    :::\n\n"+
			"See the note.[^1]\n\n[^1]: A note.\n\n    :::requirement{#f1}\n    "+footnoted+"\n    :::\n\n"+
			strings.Join(notes, "\n\n")+"\n")
	notesRef := "dispatch://" + issue.Key + "/artifact/" + notesDocument.Artifact.Slug
	quoted := apitest.StoredBlockText(t, database, notesDocument.Artifact.ID, "q1")
	if !strings.HasPrefix(quoted, ":::requirement{#q1}") {
		t.Fatalf("the quoted requirement's stored text is %q, want its slice from its opening line", quoted)
	}
	if stored := apitest.StoredBlockText(t, database, notesDocument.Artifact.ID, "l1"); !strings.Contains(stored, "requirement{") {
		t.Fatalf("the listed requirement's stored text is %q, want its opening line in it", stored)
	}
	if stored := apitest.StoredBlockText(t, database, notesDocument.Artifact.ID, "l10"); !strings.Contains(stored, "\n    Nested in item 10.") {
		t.Fatalf("the requirement in item 10 has the stored text %q, want its lines four spaces in", stored)
	}
	for id, content := range map[string]string{"r2": deep, "f1": footnoted} {
		if stored := apitest.StoredBlockText(t, database, notesDocument.Artifact.ID, id); !strings.Contains(stored, "requirement{") ||
			!strings.Contains(stored, "\n    "+content) {
			t.Fatalf("the requirement %s has the stored text %q, want its opening line and its lines four spaces in", id, stored)
		}
	}
	const commentBlock = "Its second block, with [a link](https://example.com/second)."
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "A comment's first block.\n\n"+commentBlock)
	const nestedCallout = "::::callout{}\n:::callout{}\nInner words.\n:::\n::::"
	nested := apitest.CreateReferenceAPIComment(t, handler, issue.Key, nestedCallout)
	const ruledCallout = ":::callout{}\n---\n\nAfter a rule.\n\n---\n\nTail.\n:::"
	ruled := apitest.CreateReferenceAPIComment(t, handler, issue.Key, ruledCallout)
	const indentedFence = ":::callout{}\nText of the callout.\n  :::"
	fenced := apitest.CreateReferenceAPIComment(t, handler, issue.Key, indentedFence)
	const threeSpaceFence = ":::callout{}\nText of the callout, its fence three spaces in.\n   :::"
	fencedThree := apitest.CreateReferenceAPIComment(t, handler, issue.Key, threeSpaceFence)
	const notAHeading = "  Intro\n\n    # Not a heading"
	codeLine := apitest.CreateReferenceAPIComment(t, handler, issue.Key, ":::callout{}\n"+notAHeading+"\n  :::")
	const messageBlock = "A message's second block, with dispatch://TBT-1 in it."
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message's first block.\n\n" + messageBlock}, "alice")
	const indentedOpener = "Indented opener."
	indentedBody := "Intro.\n\n  :::callout{}\n  " + indentedOpener + "\n  :::"
	indentedComment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, indentedBody)
	indentedMessage := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": indentedBody}, "alice")
	ask := testserver.ReadPartAsk(t, handler, apitest.CreatePartAsk(t, handler, issue.Key, "Which day do we ship?",
		map[string]string{"label": "Monday", "description": "Ship at the start of the week."},
		map[string]string{"label": "Tuesday"}).ID)
	if len(ask.Options) == 0 || ask.Options[0].ID == "" {
		t.Fatalf("the ask answers options %#v, want a part id on its first", ask.Options)
	}
	part := askPartText(t, database, ask.ID, ask.Options[0].ID, ask.Revision)
	if part == nil || !strings.Contains(*part, "Ship at the start of the week.") {
		t.Fatalf("the ask's first option part holds %v, want its label and description", part)
	}

	references := []string{
		planRef + "#b-t1",
		planRef + "#b-" + text.EncodeBlockID(paragraphID),
		"dispatch://" + issue.Key + "/comment/" + comment.ID + "#b-b2",
		"dispatch://" + issue.Key + "/message/" + message.ID + "#b-b2",
		"dispatch://" + issue.Key,
		apitest.AskPartRef(issue.Key, ask.ID, ask.Options[0].ID),
		notesRef + "#b-q1",
		notesRef + "#b-l1",
		notesRef + "#b-l10",
		"dispatch://" + issue.Key + "/comment/" + nested.ID + "#b-b1",
		"dispatch://" + issue.Key + "/comment/" + ruled.ID + "#b-b1",
		notesRef + "#b-r2",
		notesRef + "#b-f1",
		"dispatch://" + issue.Key + "/comment/" + fenced.ID + "#b-b1",
		"dispatch://" + issue.Key + "/comment/" + fencedThree.ID + "#b-b1",
		"dispatch://" + issue.Key + "/comment/" + codeLine.ID + "#b-b1",
		"dispatch://" + issue.Key + "/comment/" + indentedComment.ID + "#b-b2",
		"dispatch://" + issue.Key + "/message/" + indentedMessage.ID + "#b-b2",
	}
	target := apitest.ReferenceTargetsOf(references...)
	plain := apitest.TreesRequest(t, handler, target, false)
	bare := apitest.DecodeBody[displaymodel.ReferenceTargets](t, plain).Targets
	read := apitest.DecodeBody[displaymodel.ReferenceTargets](t, apitest.TreesRequest(t, handler, target, true)).Targets
	if len(bare) != len(references) || len(read) != len(references) {
		t.Fatalf("the reads answered %d and %d members, want %d each", len(bare), len(read), len(references))
	}
	for _, member := range apitest.DecodeBody[struct {
		Targets []map[string]json.RawMessage `json:"targets"`
	}](t, plain).Targets {
		if tree, held := member["text_tree"]; held {
			t.Errorf("without the header %s carries the key text_tree: %s", member["ref"], tree)
		}
	}
	for index, member := range bare {
		if member.Gone || member.Name != read[index].Name || member.Kind != read[index].Kind {
			t.Errorf("%s answers %#v without the header and %#v with it, want one name and one kind, and neither gone",
				member.Ref, member, read[index])
		}
	}

	task := read[0]
	if !strings.Contains(task.Name, "plan_task") {
		t.Errorf("the plan task's name = %q, want the stored excerpt, which opens with its directive line", task.Name)
	}
	if runes := len([]rune(task.Name)); runes > refs.BlockExcerptRunes || strings.Contains(task.Name, wholeBlockTail) {
		t.Errorf("the plan task's name is %d runes and reads %q, want at most %d without the tail",
			runes, task.Name, refs.BlockExcerptRunes)
	}
	requireWholeBlockTree(t, "the plan task's text_tree", json.RawMessage(task.TextTree), issue.Key, wholeBlockTail)
	for index, content := range map[int]string{
		1: "A paragraph of the plan.", 2: commentBlock, 3: messageBlock, 5: *part, 6: quotedWords, 7: listed,
		8: numbered, 9: ":::callout{}\nInner words.\n:::", 10: "***\n\nAfter a rule.\n\n---\n\nTail.",
		11: deep, 12: footnoted, 13: "Text of the callout.", 14: "Text of the callout, its fence three spaces in.",
		15: notAHeading,
	} {
		want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(content, pmdoc.DisplayLatest, nil))
		if read[index].TextTree == nil {
			t.Errorf("%s carries no text_tree, want the tree of %q", read[index].Ref, content)
			continue
		}
		if got := apitest.SameShape(t, json.RawMessage(read[index].TextTree)); !bytes.Equal(got, want) {
			t.Errorf("%s: text_tree is\n\t%s\nwant the tree of %q\n\t%s", read[index].Ref, got, content, want)
		}
	}
	if read[4].Kind != "issue" || read[4].TextTree != nil {
		t.Errorf("the issue answers %#v, want no text_tree: only a block carries one", read[4])
	}
	if read[5].Kind != "block" {
		t.Errorf("the ask's part answers the kind %q, want block", read[5].Kind)
	}
	if strings.Contains(string(read[7].TextTree), "requirement{") {
		t.Errorf("the listed requirement's text_tree holds its opening line:\n\t%s", read[7].TextTree)
	}
	if tree := string(read[8].TextTree); strings.Contains(tree, "code_block") || strings.Count(tree, `"paragraph"`) != 2 {
		t.Errorf("the requirement in item 10 answers the text_tree\n\t%s\nwant its content as two paragraphs, not a code block", tree)
	}
	if tree := string(read[15].TextTree); !strings.Contains(tree, `"code_block"`) || strings.Contains(tree, `"heading"`) {
		t.Errorf("the comment's block with a line four spaces in answers the text_tree\n\t%s\nwant that line as a code block, not a heading", tree)
	}
	for _, member := range read[16:] {
		if member.TextTree == nil {
			t.Errorf("%s carries no text_tree, want the tree of %q", member.Ref, indentedOpener)
			continue
		}
		want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(indentedOpener, pmdoc.DisplayLatest, nil))
		if got := apitest.SameShape(t, json.RawMessage(member.TextTree)); !bytes.Equal(got, want) {
			t.Errorf("%s: text_tree is\n\t%s\nwant the tree of %q\n\t%s", member.Ref, got, indentedOpener, want)
		}
	}

	nestedTarget := apitest.ReferenceTargetsOf(references[9])
	firstRead, secondRead := apitest.TreesRequest(t, handler, nestedTarget, true), apitest.TreesRequest(t, handler, nestedTarget, true)
	first := apitest.DecodeBody[displaymodel.ReferenceTargets](t, firstRead).Targets
	second := apitest.DecodeBody[displaymodel.ReferenceTargets](t, secondRead).Targets
	if len(first) != 1 || len(second) != 1 || first[0].TextTree == nil {
		t.Fatalf("the reads of the nested callout answered %#v and %#v, want one member with a text_tree each", first, second)
	}
	if !bytes.Equal(first[0].TextTree, second[0].TextTree) {
		t.Errorf("two reads of the nested callout answered the text_trees\n\t%s\nand\n\t%s\nwant the same bytes",
			first[0].TextTree, second[0].TextTree)
	}
	if strings.Contains(string(first[0].TextTree), pmdoc.BlockIDAttr) {
		t.Errorf("the nested callout's text_tree holds a block id the comment never wrote:\n\t%s", first[0].TextTree)
	}
	etag := firstRead.Header().Get("ETag")
	if etag == "" || secondRead.Header().Get("ETag") != etag {
		t.Errorf("two reads of the nested callout carry the ETags %q and %q, want one tag", etag, secondRead.Header().Get("ETag"))
	}
	if unchanged := testserver.ListRead(t, handler, nestedTarget, apitest.ListReadOptions{Trees: true, Etag: etag}); unchanged.Code != http.StatusNotModified {
		t.Errorf("the nested callout's first tag sent back answered status=%d body=%q, want 304", unchanged.Code, unchanged.Body.String())
	}

	ids := testserver.BlockIDsByText(t, handler, notesDocument.Artifact.ID)
	twenty := make([]string, len(notes))
	for index, note := range notes {
		if ids[note] == "" {
			t.Fatalf("the notes list no block for %q", note)
		}
		twenty[index] = notesRef + "#b-" + text.EncodeBlockID(ids[note])
	}
	statementsOf := func(set []string) []string {
		t.Helper()
		target := apitest.ReferenceTargetsOf(set...)
		apitest.TreesRequest(t, handler, target, true)
		testserver.AwaitBackgroundWrites(t, served)
		counter.Take()
		countedTreesRead(t, handler, target)
		return counter.Take()
	}
	counts := map[int][]string{2: statementsOf(twenty[:2]), 20: statementsOf(twenty)}
	if len(counts[2]) != len(counts[20]) {
		t.Errorf("a set of 2 blocks of one document made %d statements and a set of 20 made %d, want as many:\n%s\n\n%s",
			len(counts[2]), len(counts[20]), strings.Join(apitest.RoundTripLines(counts[2]), "\n"), strings.Join(apitest.RoundTripLines(counts[20]), "\n"))
	}
	short := make([]string, len(notes))
	for index, note := range notes {
		short[index] = notesRef + "#b-" + text.EncodeBlockID(ids[note][:8])
	}
	shortCounts := map[int][]string{2: statementsOf(short[:2]), 20: statementsOf(short)}
	if len(shortCounts[2]) != len(shortCounts[20]) {
		t.Errorf("a set of 2 short block references of one document made %d statements and a set of 20 made %d, want as many:\n%s\n\n%s",
			len(shortCounts[2]), len(shortCounts[20]), strings.Join(apitest.RoundTripLines(shortCounts[2]), "\n"), strings.Join(apitest.RoundTripLines(shortCounts[20]), "\n"))
	}

	edited := testserver.EditIssueDocument(t, handler, issue.Key, plan.Artifact.Slug, []map[string]any{
		{"op": "replace", "find": wholeBlockTail, "with": newerBlockTail},
	})
	if edited.Number <= plan.Version.Number {
		t.Fatalf("the edit wrote version %d, want one after the upload's %d", edited.Number, plan.Version.Number)
	}
	pinned := referenceTargetOf(t, handler, planRef+"#b-t1@v"+strconv.Itoa(plan.Version.Number))
	if pinned.Gone || pinned.Kind != "block" {
		t.Fatalf("the plan task pinned to version %d answers %#v, want the block", plan.Version.Number, pinned)
	}
	requireWholeBlockTree(t, "the pinned plan task's text_tree", json.RawMessage(pinned.TextTree), issue.Key, newerBlockTail)
	if strings.Contains(string(pinned.TextTree), wholeBlockTail) {
		t.Errorf("the pinned plan task's text_tree holds the tail of the version it is pinned to:\n\t%s", pinned.TextTree)
	}
}

func TestTheReferenceTargetsETagCoversABlocksWholeText(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "TBT")
	issue := apitest.CreateSpecIssue(t, handler, "TBT", apitest.TwoRequirements)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md",
		":::plan_task{#t1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\"}\n"+wholeBlockContent(issue.Key, wholeBlockTail)+"\n:::\n")
	target := apitest.ReferenceTargetsOf("dispatch://" + issue.Key + "/artifact/plan-md#b-t1")
	conditional := func(etag string) *httptest.ResponseRecorder {
		t.Helper()
		return testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: etag})
	}

	first := apitest.TreesRequest(t, handler, target, true)
	etag := first.Header().Get("ETag")
	before := apitest.DecodeBody[displaymodel.ReferenceTargets](t, first).Targets
	if len(before) != 1 || before[0].Gone {
		t.Fatalf("the read answered %#v, want the plan task", before)
	}
	requireWholeBlockTree(t, "the plan task's text_tree", json.RawMessage(before[0].TextTree), issue.Key, wholeBlockTail)
	if strings.Contains(before[0].Name, wholeBlockTail) {
		t.Fatalf("the task's name %q holds its tail, so the fixture decides nothing about a change past the excerpt", before[0].Name)
	}
	bare := apitest.TreesRequest(t, handler, target, false).Header().Get("ETag")
	if bare == "" || bare == etag {
		t.Errorf("the read without trees carries the ETag %q and the read with them %q, want two tags for two bodies", bare, etag)
	}
	if crossed := conditional(bare); crossed.Code != http.StatusOK || crossed.Body.Len() == 0 {
		t.Errorf("the tag of the read without trees, sent with the header, answered status=%d body=%q, want 200 with a body",
			crossed.Code, crossed.Body.String())
	}
	if unchanged := conditional(etag); unchanged.Code != http.StatusNotModified || unchanged.Body.Len() != 0 {
		t.Fatalf("the unchanged set answered status=%d body=%q, want 304", unchanged.Code, unchanged.Body.String())
	}

	testserver.EditIssueDocument(t, handler, issue.Key, "plan-md", []map[string]any{
		{"op": "replace", "find": wholeBlockTail, "with": newerBlockTail},
	})
	changed := conditional(etag)
	if changed.Code != http.StatusOK || changed.Header().Get("ETag") == etag {
		t.Fatalf("the set whose block changed past its excerpt answered status=%d etag=%q (was %q), want the new answer under a new tag",
			changed.Code, changed.Header().Get("ETag"), etag)
	}
	after := apitest.DecodeBody[displaymodel.ReferenceTargets](t, changed).Targets
	if len(after) != 1 || after[0].Name != before[0].Name {
		t.Fatalf("the changed set answered %#v, want the name %q unchanged", after, before[0].Name)
	}
	requireWholeBlockTree(t, "the changed block's text_tree", json.RawMessage(after[0].TextTree), issue.Key, newerBlockTail)
	if strings.Contains(string(after[0].TextTree), wholeBlockTail) {
		t.Errorf("the changed block's text_tree is\n\t%s\nwant its new tail alone", after[0].TextTree)
	}
}
