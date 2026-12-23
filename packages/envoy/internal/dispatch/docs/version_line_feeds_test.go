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
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	lineEndingsCallout        = ":::callout{#c1 kind=\"note\" title=\"T\"}\nA note that names its id.\n:::\n"
	lineEndingsUnnamedCallout = ":::callout{kind=\"note\" title=\"U\"}\nA note that names none.\n:::\n"
	lineEndingsVersion        = "# Release notes\n\nA paragraph that says what ships.\n\n" +
		lineEndingsCallout + "\n" + lineEndingsUnnamedCallout + "\n" + shipBlock
	lineEndingsTypedFirst = lineEndingsCallout + "\nA paragraph that says what ships.\n\n" +
		lineEndingsUnnamedCallout + "\n" + shipBlock
	lineEndingsMinted = "00000000-0000-0000-0000-000000000000"
)

var lineEndingsNamed = []string{"c1", "ship"}

var mintedIDOpener = regexp.MustCompile(`#[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func crlf(text string) string { return strings.ReplaceAll(text, "\n", "\r\n") }

func loneCRs(text string) string { return strings.ReplaceAll(text, "\n", "\r") }

type lineEndingsCase struct {
	name, stored, lineFed string
}

func lineEndingsCases() []lineEndingsCase {
	return []lineEndingsCase{
		{name: "crlf", stored: crlf(lineEndingsVersion), lineFed: lineEndingsVersion},
		{name: "lone cr", stored: loneCRs(lineEndingsTypedFirst), lineFed: lineEndingsTypedFirst},
	}
}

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

func mintedIDsAside(rendering string) string {
	return mintedIDOpener.ReplaceAllLiteralString(rendering, "#"+lineEndingsMinted)
}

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
			markdown, blocks, err := VersionRenderingBlocks(versions.Stored{Text: test.stored})
			if err != nil {
				t.Fatalf("%s %q: %v, want the blocks of the version with line feeds alone", what, test.stored, err)
			}
			wantMarkdown, wantBlocks, err := VersionRenderingBlocks(versions.Stored{Text: test.lineFed})
			if err != nil {
				t.Fatalf("%s, line feeds alone, %q: %v", what, test.lineFed, err)
			}
			requireLineFedBlocks(t, what, markdown, blocks, wantMarkdown, wantBlocks)
			againMarkdown, againBlocks, err := VersionRenderingBlocks(versions.Stored{Text: test.stored})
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
// If this test fails because it is brittle, delete it.
func TestTheBlockIDsAVersionMintsAreNamedFromItsStoredBytes(t *testing.T) {
	t.Parallel()
	crlfVersion := crlf(lineEndingsVersion)
	firstMinted := func(stored string) string {
		sum := sha256.Sum256([]byte(stored))
		return uuid.NewSHA1(versionBlockIDNamespace, []byte(hex.EncodeToString(sum[:])+"\n0")).String()
	}
	idsOf := func(what, stored string) []string {
		t.Helper()
		_, blocks, err := VersionRenderingBlocks(versions.Stored{Text: stored})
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
		rendered         bool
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
			got, err := service.VersionAskedText(ctx, artifactID, versions.Stored{Text: test.stored}, test.withBlocks, test.kept)
			if err != nil {
				t.Fatalf("%s: VersionAskedText(%q): %v, want the text of the version with line feeds alone", test.name, test.stored, err)
			}
			want, err := service.VersionAskedText(ctx, artifactID, versions.Stored{Text: test.lineFed}, test.withBlocks, test.kept)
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
