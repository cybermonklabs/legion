package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// versionRow is a version row a test writes: its markdown, nil for a row that stores none, and its
// renderer stamp, nil for none.
type versionRow struct {
	markdown *string
	stamp    *int
}

// askVersion is the markdown of a version holding ask block q asking question, with the options
// Yes and No, followed by rest.
func askVersion(question, rest string) *string {
	markdown := ":::ask{#q urgency=\"med\"}\n" + question + "\n\n- Yes\n- No\n:::\n" + rest
	return &markdown
}

// writeVersions replaces the versions of document artifactID with versions, numbered from 1.
func writeVersions(t *testing.T, database *store.Store, artifactID string, versions ...versionRow) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `delete from artifact_versions where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("delete the document's versions: %v", err)
	}
	for index, version := range versions {
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version)
			values ($1, $2, $3, '[{"kind":"user","id":"alice"}]', $4)
		`, artifactID, index+1, version.markdown, version.stamp); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
	}
}

// settlementSources is the editedSources one settlement over the document's stored versions reads
// the sources of its reconciled edits through, in a transaction rolled back when the test ends.
func settlementSources(t *testing.T, database *store.Store, artifactID string) *editedSources {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the settlement's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	before, err := latestVersion(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	return &editedSources{tx: tx, artifactID: artifactID, before: before}
}

// keptSources is what read keeps of previous, the wording of ask block blockID an edit replaced.
// The test fails where the read is an error, which would abandon the settlement.
func keptSources(t *testing.T, read *editedSources, blockID string, previous model.AskEditPrevious) *model.AskEditSources {
	t.Helper()
	sources, err := read.of(context.Background(), blockID, previous)
	if err != nil {
		t.Fatalf("the settlement's read of the replaced wording's sources failed: %v", err)
	}
	return sources
}

// settledEditSources is what a settlement keeps of previous, the wording of ask block q an edit
// replaced, over the document's stored versions, and the editedSources that read it.
func settledEditSources(t *testing.T, database *store.Store, artifactID string, previous model.AskEditPrevious) (*model.AskEditSources, *editedSources) {
	t.Helper()
	read := settlementSources(t, database, artifactID)
	return keptSources(t, read, "q", previous), read
}

var yesNo = []model.AskOption{{Label: "Yes"}, {Label: "No"}}

// markdownsRead is how many of the versions before the latest read carried their markdown.
func markdownsRead(read *editedSources) int {
	count := 0
	for _, version := range read.older {
		if version.markdown != nil {
			count++
		}
	}
	return count
}

// A version whose renderer stamp does not read math parses with every dollar as text, so it holds
// no formula to keep: a settlement over a document whose versions are all of such stamps reads the
// markdown of none of the versions before the latest and parses none, the latest included, and
// completes.
func TestASettledEditOverBaseStampedVersionsParsesNoVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	base := pmdoc.RendererVersion
	artifactID := createDocument(t, database, "before")
	writeVersions(t, database, artifactID,
		versionRow{markdown: askVersion("What is $x$?", "")},
		versionRow{markdown: askVersion("What is $x$?", ""), stamp: &base},
		versionRow{markdown: askVersion("So what is $x$?", ""), stamp: &base})

	sources, read := settledEditSources(t, database, artifactID, model.AskEditPrevious{Question: "What is $x$?", Options: yesNo})
	if sources != nil || read.parses != 0 || markdownsRead(read) != 0 {
		t.Fatalf("over base-stamped versions the settlement kept %+v, parsed %d versions and read the markdown of %d before the latest; want nothing kept, read or parsed",
			sources, read.parses, markdownsRead(read))
	}
}

// Over versions stamped in the math grammar, one that stores no markdown and one that does not
// parse keep no source: the settlement completes and keeps the source of the newest version before
// them that holds the replaced wording. The unparsed version spells the question otherwise, so a
// source taken from it would be told apart.
func TestASettledEditKeepsNoSourceFromAVersionThatDoesNotLoadOrParse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	math := pmdoc.MathRendererVersion
	artifactID := createDocument(t, database, "before")
	writeVersions(t, database, artifactID,
		versionRow{markdown: askVersion("What is $x$?", ""), stamp: &math},
		versionRow{stamp: &math},
		versionRow{markdown: askVersion("What **is** $x$?", "\n:::not_a_document_block{#literal}\n"), stamp: &math},
		versionRow{markdown: askVersion("So what is $x$?", ""), stamp: &math})

	sources, read := settledEditSources(t, database, artifactID, model.AskEditPrevious{Question: "What is x?", Options: yesNo})
	question := sources.QuestionSource()
	if question == nil || question.Markdown != "What is $x$?" || !question.Math || sources.Options != nil {
		t.Fatalf("the settlement kept %+v (question %+v), want the first version's question source What is $x$? in the math grammar alone", sources, question)
	}
	if read.parses != 3 || markdownsRead(read) != 2 {
		t.Fatalf("the settlement parsed %d versions and read the markdown of %d before the latest, want 3 parsed (the latest, the unparsed one, the first) and 2 read",
			read.parses, markdownsRead(read))
	}
}

// The replaced wording is what the document showed just before the edit. A base-stamped version
// that showed it, the latest or one before it, showed it with no formula, so the settlement keeps
// no source from a math-stamped version before that one, and parses no base-stamped version it
// need not; with that version math-stamped, or holding the new wording, the source is kept.
func TestASettledEditKeepsNoSourceFromBeforeAVersionThatShowedTheWordingWithoutAFormula(t *testing.T) {
	t.Parallel()
	math, base := pmdoc.MathRendererVersion, pmdoc.RendererVersion
	for _, c := range []struct {
		name     string
		versions []versionRow
		source   string
		parses   int
	}{
		{name: "a base-stamped version before the latest", versions: []versionRow{
			{markdown: askVersion("What is $x$?", ""), stamp: &math},
			{markdown: askVersion("What is x?", ""), stamp: &base},
			{markdown: askVersion("So what is x?", ""), stamp: &base},
		}},
		{name: "the same version math-stamped", versions: []versionRow{
			{markdown: askVersion("What is $x$?", ""), stamp: &math},
			{markdown: askVersion("What **is** $x$?", ""), stamp: &math},
			{markdown: askVersion("So what is x?", ""), stamp: &base},
		}, source: "What **is** $x$?", parses: 2},
		{name: "a base-stamped latest holding the wording", versions: []versionRow{
			{markdown: askVersion("What is $x$?", ""), stamp: &math},
			{markdown: askVersion("What is x?", ""), stamp: &base},
		}, parses: 2},
		{name: "a base-stamped latest holding the new wording", versions: []versionRow{
			{markdown: askVersion("What is $x$?", ""), stamp: &math},
			{markdown: askVersion("So what is x?", ""), stamp: &base},
		}, source: "What is $x$?", parses: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			writeVersions(t, database, artifactID, c.versions...)

			sources, read := settledEditSources(t, database, artifactID, model.AskEditPrevious{Question: "What is x?", Options: yesNo})
			kept := questionMarkdown(sources)
			if kept != c.source || read.parses != c.parses {
				t.Fatalf("the settlement kept the question source %q (%+v) and parsed %d versions, want %q and %d",
					kept, sources, read.parses, c.source, c.parses)
			}
		})
	}
}

// twoAskVersion is the markdown of a version holding ask block q asking first and ask block r
// asking second, each with the options Yes and No.
func twoAskVersion(first, second string) *string {
	markdown := ":::ask{#q urgency=\"med\"}\n" + first + "\n\n- Yes\n- No\n:::\n\n" +
		":::ask{#r urgency=\"med\"}\n" + second + "\n\n- Yes\n- No\n:::\n"
	return &markdown
}

// questionMarkdown is the question source sources keeps, "" for none.
func questionMarkdown(sources *model.AskEditSources) string {
	if question := sources.QuestionSource(); question != nil {
		return question.Markdown
	}
	return ""
}

// Two edits one settlement reconciles share each version's parse: the second edit walks past the
// version the first one took its source from, to the first version, and the settlement still
// parses each of the three versions once. Alone in a settlement of its own, the second edit parses
// all three, so a settlement that parsed again for it would count more.
func TestTwoEditsOneSettlementReconcilesParseEachVersionOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	math := pmdoc.MathRendererVersion
	artifactID := createDocument(t, database, "before")
	writeVersions(t, database, artifactID,
		versionRow{markdown: twoAskVersion("What is $x$?", "Where is $y$?"), stamp: &math},
		versionRow{markdown: twoAskVersion("What is $x$?", "Where now is $y$?"), stamp: &math},
		versionRow{markdown: twoAskVersion("So what is $x$?", "So where is $y$?"), stamp: &math})
	first := model.AskEditPrevious{Question: "What is x?", Options: yesNo}
	second := model.AskEditPrevious{Question: "Where is y?", Options: yesNo}

	settlement := settlementSources(t, database, artifactID)
	if kept := questionMarkdown(keptSources(t, settlement, "q", first)); kept != "What is $x$?" || settlement.parses != 2 {
		t.Fatalf("the first edit kept %q and parsed %d versions, want What is $x$? and 2 (the latest and the second)", kept, settlement.parses)
	}
	if kept := questionMarkdown(keptSources(t, settlement, "r", second)); kept != "Where is $y$?" || settlement.parses != 3 {
		t.Fatalf("with the second edit the settlement kept %q and parsed %d versions, want Where is $y$? and 3, one for each version", kept, settlement.parses)
	}

	alone := settlementSources(t, database, artifactID)
	if kept := questionMarkdown(keptSources(t, alone, "r", second)); kept != "Where is $y$?" || alone.parses != 3 {
		t.Fatalf("the second edit alone kept %q and parsed %d versions, want Where is $y$? and 3", kept, alone.parses)
	}
}
