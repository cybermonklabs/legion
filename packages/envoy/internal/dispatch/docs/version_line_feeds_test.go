package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	// lineEndingsCallout is a callout that names its id.
	lineEndingsCallout = ":::callout{#c1 kind=\"note\" title=\"T\"}\nA note that names its id.\n:::\n"
	// lineEndingsUnnamedCallout is a callout that names no id, so a read mints one, which the
	// rendering writes on the callout's opening line.
	lineEndingsUnnamedCallout = ":::callout{kind=\"note\" title=\"U\"}\nA note that names none.\n:::\n"
	// lineEndingsVersion is a version with line feeds alone, a heading on its first line: a
	// paragraph, the two callouts and an ask block that names its id (shipBlock) follow it.
	lineEndingsVersion = "# Release notes\n\nA paragraph that says what ships.\n\n" +
		lineEndingsCallout + "\n" + lineEndingsUnnamedCallout + "\n" + shipBlock
	// lineEndingsTypedFirst is a version with line feeds alone whose first line is a typed block's
	// opening line: written with lone carriage returns, it is one line, which opens that block.
	lineEndingsTypedFirst = lineEndingsCallout + "\nA paragraph that says what ships.\n\n" +
		lineEndingsUnnamedCallout + "\n" + shipBlock
	// lineEndingsMinted stands in a rendering for an id a read minted.
	lineEndingsMinted = "00000000-0000-0000-0000-000000000000"
)

// lineEndingsNamed is each block id the versions above name: every other id a read answers is one
// it minted.
var lineEndingsNamed = []string{"c1", "ship"}

// lineEndingsStamp is the renderer stamp the versions above are read by: this build's, as a version
// this build stored carries it.
var lineEndingsStamp = pmdoc.RendererVersion

// mintedIDOpener is a minted id as a typed block's opening line writes it, `#<id>`: each id minted
// here, by VersionRenderingBlocks' name-based mint and by the process's generator, is a UUID.
var mintedIDOpener = regexp.MustCompile(`#[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// crlf is text with each line feed written as CR LF.
func crlf(text string) string { return strings.ReplaceAll(text, "\n", "\r\n") }

// loneCRs is text with each line feed written as a lone carriage return.
func loneCRs(text string) string { return strings.ReplaceAll(text, "\n", "\r") }

// lineEndingsCase is a version as a write could once store it, with carriage returns, and the
// same version with line feeds alone, which VersionRenderingBlocks and VersionAskedText read it as.
type lineEndingsCase struct {
	name, stored, lineFed string
}

// lineEndingsCases is lineEndingsVersion with CR LF line endings, and lineEndingsTypedFirst with
// lone carriage returns.
func lineEndingsCases() []lineEndingsCase {
	return []lineEndingsCase{
		{name: "crlf", stored: crlf(lineEndingsVersion), lineFed: lineEndingsVersion},
		{name: "lone cr", stored: loneCRs(lineEndingsTypedFirst), lineFed: lineEndingsTypedFirst},
	}
}

// lineEndingsBlocks is blocks as these tests compare them: each with no token, since a block's
// token covers its id; with no descendant ids, which list minted ids; and with no id where the
// version's text names none, since an id a read minted differs between two texts by design.
func lineEndingsBlocks(blocks []model.ArtifactBlock) []model.ArtifactBlock {
	compared := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		block.Token, block.DescendantIDs = "", nil
		if !slices.Contains(lineEndingsNamed, block.ID) {
			block.ID = ""
		}
		compared[index] = block
	}
	return compared
}

// mintedIDsAside is rendering with each minted id a typed block's opening line writes
// (mintedIDOpener) written as lineEndingsMinted.
func mintedIDsAside(rendering string) string {
	return mintedIDOpener.ReplaceAllLiteralString(rendering, "#"+lineEndingsMinted)
}

// requireLineFedBlocks fails t where a read with blocks of a version with carriage returns
// (gotMarkdown, got) answers other blocks than the same read of its copy with line feeds alone
// (wantMarkdown, want), or another rendering once each minted id is set aside (mintedIDsAside).
// It fails t too where want lacks an id the version names, so the comparison of ids holds them.
func requireLineFedBlocks(t *testing.T, what, gotMarkdown string, got []model.ArtifactBlock, wantMarkdown string, want []model.ArtifactBlock) {
	t.Helper()
	for _, id := range lineEndingsNamed {
		if !slices.ContainsFunc(want, func(block model.ArtifactBlock) bool { return block.ID == id }) {
			t.Fatalf("%s: the version with line feeds alone answers no block %s, which its text names: %+v", what, id, want)
		}
	}
	if gotBlocks, wantBlocks := lineEndingsBlocks(got), lineEndingsBlocks(want); !reflect.DeepEqual(gotBlocks, wantBlocks) {
		t.Errorf("%s: the blocks read, minted ids left out,\n%+v\nwant those of the version with line feeds alone\n%+v", what, gotBlocks, wantBlocks)
	}
	gotText, wantText := mintedIDsAside(gotMarkdown), mintedIDsAside(wantMarkdown)
	if gotText != wantText {
		t.Errorf("%s: the rendering reads, minted ids set aside,\n%q\nwant that of the version with line feeds alone\n%q", what, gotText, wantText)
	}
}

// A version stored with CR LF line endings, or with lone carriage returns, reads its blocks as the
// same version with line feeds alone reads them (VersionRenderingBlocks), where the parser alone
// would refuse its typed block's opening line for the carriage return it keeps: the same blocks in
// the same order, with the same types, ranges and attributes and the same id for each block whose
// text names one, and the same rendering but for the ids minted for the blocks that name none.
// Read again, it answers the same rendering and the same blocks under the same ids.
func TestAVersionWithCarriageReturnsReadsItsBlocksAsItsLineFeedCopy(t *testing.T) {
	t.Parallel()
	for _, test := range lineEndingsCases() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			what := "VersionRenderingBlocks of the " + test.name + " version"
			markdown, blocks, _, err := VersionRenderingBlocks(test.stored, &lineEndingsStamp)
			if err != nil {
				t.Fatalf("%s %q: %v, want the blocks of the version with line feeds alone", what, test.stored, err)
			}
			wantMarkdown, wantBlocks, _, err := VersionRenderingBlocks(test.lineFed, &lineEndingsStamp)
			if err != nil {
				t.Fatalf("%s, line feeds alone, %q: %v", what, test.lineFed, err)
			}
			requireLineFedBlocks(t, what, markdown, blocks, wantMarkdown, wantBlocks)
			againMarkdown, againBlocks, _, err := VersionRenderingBlocks(test.stored, &lineEndingsStamp)
			if err != nil {
				t.Fatalf("%s, read again: %v", what, err)
			}
			if againMarkdown != markdown || !reflect.DeepEqual(againBlocks, blocks) {
				t.Errorf("%s, read again, answers\n%q\n%+v\nwant the first read's\n%q\n%+v", what, againMarkdown, againBlocks, markdown, blocks)
			}
		})
	}
}

// The ids a version mints for its blocks that name none are named from its stored bytes, line
// endings and all (VersionRenderingBlocks): the first is the name-based UUID, under
// versionBlockIDNamespace, of the stored text's hex SHA-256, a line feed and 0. So a version
// stored with CR LF line endings gives its first block that names no id another id than its copy
// with line feeds alone gives the same block, and no id it mints is one that copy answers.
func TestTheBlockIDsAVersionMintsAreNamedFromItsStoredBytes(t *testing.T) {
	t.Parallel()
	crlfVersion := crlf(lineEndingsVersion)
	firstMinted := func(stored string) string {
		sum := sha256.Sum256([]byte(stored))
		return uuid.NewSHA1(versionBlockIDNamespace, []byte(hex.EncodeToString(sum[:])+"\n0")).String()
	}
	idsOf := func(what, stored string) []string {
		t.Helper()
		_, blocks, _, err := VersionRenderingBlocks(stored, &lineEndingsStamp)
		if err != nil {
			t.Fatalf("VersionRenderingBlocks of the %s version %q: %v", what, stored, err)
		}
		ids := make([]string, len(blocks))
		for index, block := range blocks {
			ids[index] = block.ID
		}
		return ids
	}
	crlfIDs, lineFedIDs := idsOf("crlf", crlfVersion), idsOf("line feeds alone", lineEndingsVersion)
	crlfFirst, lineFedFirst := firstMinted(crlfVersion), firstMinted(lineEndingsVersion)
	crlfAt, lineFedAt := slices.Index(crlfIDs, crlfFirst), slices.Index(lineFedIDs, lineFedFirst)
	if lineFedAt < 0 {
		t.Fatalf("the version with line feeds alone answers the block ids %q, want among them %s, the first id named from its bytes", lineFedIDs, lineFedFirst)
	}
	if crlfAt != lineFedAt {
		t.Errorf("the crlf version answers the block ids %q, want %s, the first id named from its stored bytes, at %d, where its copy with line feeds alone answers %s", crlfIDs, crlfFirst, lineFedAt, lineFedFirst)
	}
	for _, id := range crlfIDs {
		if !slices.Contains(lineEndingsNamed, id) && slices.Contains(lineFedIDs, id) {
			t.Errorf("the crlf version answers the minted id %s, which its copy with line feeds alone answers too (%q); want each id named from the crlf bytes", id, lineFedIDs)
		}
	}
}

// A version stored with CR LF line endings, or with lone carriage returns, reads as the text routes
// serve it (VersionAskedText) as the same version with line feeds alone reads. With its blocks it
// answers the same blocks, the same rendering but for the ids minted for the blocks that name
// none, and the same asks, and so does the CR LF version in the kept form. Without them, a version
// whose ask block holds no attribute the read takes off is served as it is stored, and the CR LF
// version whose ask block holds one is rendered again, as its copy with line feeds alone is but
// for the minted ids. Each read keeps the stored bytes, line endings and all, as its kept text.
func TestAVersionWithCarriageReturnsReadsItsTextAsItsLineFeedCopy(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := context.Background()
	held := strings.Replace(lineEndingsVersion, `multiple="false"}`, `multiple="false" state="open"}`, 1)
	if held == lineEndingsVersion {
		t.Fatalf("the ask block of %q took no state, so no read takes an attribute off it", lineEndingsVersion)
	}
	for _, test := range []struct {
		name             string
		stored, lineFed  string
		withBlocks, kept bool
		// rendered is whether the read without blocks renders the version again, having taken an
		// attribute off its ask block (servedAskTree).
		rendered bool
	}{
		{name: "crlf, with blocks", stored: crlf(lineEndingsVersion), lineFed: lineEndingsVersion, withBlocks: true},
		{name: "lone cr, with blocks", stored: loneCRs(lineEndingsTypedFirst), lineFed: lineEndingsTypedFirst, withBlocks: true},
		{name: "crlf, with blocks, kept form", stored: crlf(lineEndingsVersion), lineFed: lineEndingsVersion, withBlocks: true, kept: true},
		{name: "crlf, without blocks", stored: crlf(lineEndingsVersion), lineFed: lineEndingsVersion},
		{name: "lone cr, without blocks", stored: loneCRs(lineEndingsTypedFirst), lineFed: lineEndingsTypedFirst},
		{name: "crlf with a server-owned ask attribute, without blocks", stored: crlf(held), lineFed: held, rendered: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := service.VersionAskedText(ctx, artifactID, test.stored, &lineEndingsStamp, test.withBlocks, test.kept)
			if err != nil {
				t.Fatalf("%s: VersionAskedText(%q): %v, want the text of the version with line feeds alone", test.name, test.stored, err)
			}
			want, err := service.VersionAskedText(ctx, artifactID, test.lineFed, &lineEndingsStamp, test.withBlocks, test.kept)
			if err != nil {
				t.Fatalf("%s: VersionAskedText(%q), line feeds alone: %v", test.name, test.lineFed, err)
			}
			if got.Kept != test.stored {
				t.Errorf("%s: the kept text reads %q, want the stored bytes %q", test.name, got.Kept, test.stored)
			}
			gotAsks, wantAsks := askLines(got.Asks), askLines(want.Asks)
			if gotAsks != wantAsks || len(want.Asks) == 0 {
				t.Errorf("%s: the asks read %q, want those of the version with line feeds alone, %q, an entry for its ask block", test.name, gotAsks, wantAsks)
			}
			switch {
			case test.withBlocks:
				requireLineFedBlocks(t, test.name, got.Markdown, got.Blocks, want.Markdown, want.Blocks)
			case test.rendered:
				if len(got.Blocks) != 0 || strings.Contains(got.Markdown, "\r") || strings.Contains(got.Markdown, `state="open"`) {
					t.Errorf("%s: the text reads %q with %d blocks, want it rendered again with no state on its ask block and no blocks", test.name, got.Markdown, len(got.Blocks))
				}
				gotText, wantText := mintedIDsAside(got.Markdown), mintedIDsAside(want.Markdown)
				if gotText != wantText {
					t.Errorf("%s: the text reads, minted ids set aside,\n%q\nwant that of the version with line feeds alone\n%q", test.name, gotText, wantText)
				}
			default:
				if got.Markdown != test.stored || len(got.Blocks) != 0 {
					t.Errorf("%s: the text reads %q with %d blocks, want the stored bytes %q and no blocks", test.name, got.Markdown, len(got.Blocks), test.stored)
				}
			}
		})
	}
}

// A version read with blocks uses its stored stamp for both the formula and the grammar of the
// served text. The same paragraph bytes stamped in the base grammar stay text.
func TestAVersionAskedTextReadsFormulasByItsStoredStamp(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	const markdown = "Pay $y$ now.\n\n" + shipBlock
	for _, row := range []struct {
		name  string
		stamp int
		math  bool
	}{
		{"math stamp", pmdoc.MathRendererVersion, true},
		{"base stamp", pmdoc.RendererVersion, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := service.VersionAskedText(context.Background(), artifactID, markdown, &row.stamp, true, false)
			if err != nil {
				t.Fatalf("read the stamped version with blocks: %v", err)
			}
			if got.Math != row.math {
				t.Errorf("the served text uses math=%t, want math=%t for stamp %d: %q", got.Math, row.math, row.stamp, got.Markdown)
			}
			if !slices.ContainsFunc(got.Blocks, func(block model.ArtifactBlock) bool {
				return block.Type == "ask" && block.ID == "ship"
			}) {
				t.Fatalf("the served blocks hold no ask ship: %+v", got.Blocks)
			}
			tree, err := pmdoc.ParseRendered(got.Markdown, got.Math)
			if err != nil {
				t.Fatalf("read the served text in its own grammar: %v", err)
			}
			if len(tree.Children) == 0 || tree.Children[0].Type != "paragraph" {
				t.Fatalf("the served text holds no first paragraph: %q", got.Markdown)
			}
			var formulas int
			pmdoc.Walk(tree.Children[0], func(node *pmdoc.Node) bool {
				if node.Type == "math_inline" {
					formulas++
					if source := pmdoc.TextContent(node); source != "y" {
						t.Errorf("the served formula holds %q, want y", source)
					}
				}
				return true
			})
			wantFormulas, wantText := 0, "Pay $y$ now."
			if row.math {
				wantFormulas, wantText = 1, "Pay y now."
			}
			if text := pmdoc.TextContent(tree.Children[0]); formulas != wantFormulas || text != wantText {
				t.Errorf("the served paragraph holds %d formulas and text %q, want %d formulas and text %q",
					formulas, text, wantFormulas, wantText)
			}
		})
	}
}
