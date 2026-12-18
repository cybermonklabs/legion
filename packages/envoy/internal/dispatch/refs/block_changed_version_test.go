package refs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// writeStoredVersion writes version number of the document as the version write stores it: its
// markdown, under the database's clock at the statement (clock_timestamp, so two versions one
// transaction writes read two times), and answers that time.
func writeStoredVersion(t *testing.T, tx pgx.Tx, artifact string, number int, markdown string) time.Time {
	t.Helper()
	var at time.Time
	if err := tx.QueryRow(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		values ($1::uuid, $2, $3, '[{"kind":"user","id":"alice"}]', clock_timestamp())
		returning created_at
	`, artifact, number, markdown).Scan(&at); err != nil {
		t.Fatalf("write version %d: %v", number, err)
	}
	return at
}

// blockChanges is every block row's changed_version and changed_at (blockChange), by block id,
// read in the fixture's transaction.
func blockChanges(t *testing.T, tx pgx.Tx, artifact string) map[string]blockChange {
	t.Helper()
	rows, err := tx.Query(context.Background(), `
		select block_id, changed_version, changed_at from document_blocks where artifact_id = $1::uuid
	`, artifact)
	if err != nil {
		t.Fatalf("read the block rows: %v", err)
	}
	defer rows.Close()
	changes := map[string]blockChange{}
	for rows.Next() {
		var id string
		var change blockChange
		if err := rows.Scan(&id, &change.version, &change.at); err != nil {
			t.Fatalf("read a block row: %v", err)
		}
		changes[id] = change
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block rows: %v", err)
	}
	return changes
}

// One block-index pass can cover more than one version: a document past the deferral bound, or
// versions a build before wrote during the roll, is indexed by the reconciliation at its latest
// owed version alone (docs' indexOwedDocument). A block's text-change time is read off its row
// (c-spec-tie), so the row dates the change to the version that made it,
// and not to the version the pass indexed. Version 1 is indexed; version 2 rewrites b1, version 3
// leaves b1 alone and rewrites b2, and one pass indexes version 3. b1's row then reads version 2
// and version 2's time, and its text is recorded at version 2, which is the text read at version
// 3; b2's reads version 3 and its time. A pass that took every changed block's version from the
// version it indexed dates b1's rewrite to version 3.
func TestAPassOverSeveralVersionsDatesATextChangeToTheVersionThatMadeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "spec-md")
	first, firstBlocks := documentOf([]part{{"b1", "paragraph", "One."}, {"b2", "paragraph", "Two."}})
	firstAt := writeStoredVersion(t, tx, artifact, 1, first)
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 1, firstAt, first, firstBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 1: %v", err)
	}
	second, _ := documentOf([]part{{"b1", "paragraph", "One, rewritten."}, {"b2", "paragraph", "Two."}})
	secondAt := writeStoredVersion(t, tx, artifact, 2, second)
	third, thirdBlocks := documentOf([]part{{"b1", "paragraph", "One, rewritten."}, {"b2", "paragraph", "Two, rewritten."}})
	thirdAt := writeStoredVersion(t, tx, artifact, 3, third)
	if !secondAt.Before(thirdAt) {
		t.Fatalf("version 2 was written at %s and version 3 at %s, want two times of the database's clock in order", secondAt, thirdAt)
	}
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 3, thirdAt, third, thirdBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 3 in one pass over versions 2 and 3: won %t, %v", won, err)
	}

	changes := blockChanges(t, tx, artifact)
	if got := changes["b1"]; got.version != 2 || !got.at.Equal(secondAt) {
		t.Errorf("b1, which version 2 rewrote and version 3 left alone, changed at version %d, %s, want version 2, %s",
			got.version, got.at, secondAt)
	}
	if got := changes["b2"]; got.version != 3 || !got.at.Equal(thirdAt) {
		t.Errorf("b2, which version 3 rewrote, changed at version %d, %s, want version 3, %s", got.version, got.at, thirdAt)
	}
	var recorded int
	var text string
	if err := tx.QueryRow(ctx, `
		select version, text from document_block_texts
		where artifact_id = $1::uuid and block_id = 'b1' and version <= 3
		order by version desc limit 1
	`, artifact).Scan(&recorded, &text); err != nil {
		t.Fatalf("read b1's text at version 3: %v", err)
	}
	if recorded != 2 || text != "One, rewritten." {
		t.Errorf("b1's text at version 3 is the row of version %d holding %q, want version 2's, %q", recorded, text, "One, rewritten.")
	}
}

// One pass over owed versions dates a text holding `$` only through versions stamped in the
// indexed version's grammar, and a text with none through every version (textSince). Versions 2,
// 4 and 5 are stamped in the math grammar and version 3 by no renderer, the base grammar: b1, the
// formula a from version 4, dates to 4; b2, `$b$` from version 2, dates to 4, since version 3 ends
// its run; b3, `Plain.` from version 2, dates to 2.
func TestADeferredPassDatesADollarTextOnlyThroughVersionsOfItsGrammar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "spec-md")
	first, firstBlocks := documentOf([]part{{"b1", "paragraph", "One."}, {"b2", "paragraph", "Two."}, {"b3", "paragraph", "Three."}})
	firstAt := writeStoredVersion(t, tx, artifact, 1, first)
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 1, firstAt, first, firstBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 1: %v", err)
	}
	earlier, _ := documentOf([]part{{"b1", "paragraph", "One, rewritten."}, {"b2", "paragraph", "$b$"}, {"b3", "paragraph", "Plain."}})
	secondAt := writeStoredVersion(t, tx, artifact, 2, earlier)
	writeStoredVersion(t, tx, artifact, 3, earlier)
	later, laterBlocks := documentOf([]part{{"b1", "paragraph", "$a$"}, {"b2", "paragraph", "$b$"}, {"b3", "paragraph", "Plain."}})
	fourthAt := writeStoredVersion(t, tx, artifact, 4, later)
	fifthAt := writeStoredVersion(t, tx, artifact, 5, later)
	if _, err := tx.Exec(ctx, `
		update artifact_versions set renderer_version = 100 where artifact_id = $1 and number in (2, 4, 5)
	`, artifact); err != nil {
		t.Fatalf("stamp versions 2, 4 and 5 in the math grammar: %v", err)
	}
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 5, fifthAt, later, laterBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 5 in one pass over versions 2 to 5: won %t, %v", won, err)
	}

	changes := blockChanges(t, tx, artifact)
	for _, want := range []struct {
		id      string
		version int
		at      time.Time
		what    string
	}{
		{"b1", 4, fourthAt, "the formula a, which versions 4 and 5 hold"},
		{"b2", 4, fourthAt, "the formula b at versions 4 and 5, literal $b$ at version 3 and the formula b at version 2"},
		{"b3", 2, secondAt, "Plain., which versions 2 to 5 hold in either grammar"},
	} {
		if got := changes[want.id]; got.version != want.version || !got.at.Equal(want.at) {
			t.Errorf("%s, %s, changed at version %d, %s, want version %d, %s", want.id, want.what, got.version, got.at, want.version, want.at)
		}
	}
}

// A build that creates math cuts a version stamped in the base grammar in that grammar, its own,
// not in the math grammar it writes, so a dollar-bearing text of it reads apart from the same bytes
// of a math-grammar version: one pass on such a build dates `Costs $5.`, stamped in the base
// grammar at version 2 and in the math grammar at version 3, to version 3 (textSince).
func TestADeferredPassOnABuildCreatingMathReadsAVersionByItsStamp(t *testing.T) {
	// Not parallel: it makes the process create math (pmdoc.CreateStagedForTest), which every
	// parse and render in the process reads.
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "spec-md")
	first, firstBlocks := documentOf([]part{{"b1", "paragraph", "Before."}})
	firstAt := writeStoredVersion(t, tx, artifact, 1, first)
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 1, firstAt, first, firstBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 1: %v", err)
	}
	priced, pricedBlocks := documentOf([]part{{"b1", "paragraph", "Costs $5."}})
	writeStoredVersion(t, tx, artifact, 2, priced)
	thirdAt := writeStoredVersion(t, tx, artifact, 3, priced)
	if _, err := tx.Exec(ctx, `
		update artifact_versions set renderer_version = case when number = 3 then 100 else 4 end where artifact_id = $1
	`, artifact); err != nil {
		t.Fatalf("stamp version 3 in the math grammar and the others in the base grammar: %v", err)
	}
	defer pmdoc.CreateStagedForTest()()
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 3, thirdAt, priced, pricedBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 3 in one pass over versions 2 and 3 on a build that creates math: won %t, %v", won, err)
	}
	if got := blockChanges(t, tx, artifact)["b1"]; got.version != 3 || !got.at.Equal(thirdAt) {
		t.Errorf("b1, `Costs $5.` stamped in the base grammar at version 2 and in the math grammar at version 3, changed at version %d, %s, want version 3, %s",
			got.version, got.at, thirdAt)
	}
}

// A deferred pass dates a block by each stored version's grammar, not its markdown bytes alone.
// Version 2 holds literal $x$ and version 3 holds formula x in the same bytes. The first formula
// is version 3, even when neither version was indexed before the pass.
func TestMathBlockIndexDatesADeferredFormulaByEachVersionsGrammar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "spec-md")
	first, firstBlocks := documentOf([]part{{"b1", "paragraph", "Before."}})
	firstAt := writeStoredVersion(t, tx, artifact, 1, first)
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 1, firstAt, first, firstBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatal(err)
	}
	second, _ := documentOf([]part{{"b1", "paragraph", "$x$"}})
	writeStoredVersion(t, tx, artifact, 2, second)
	third, thirdBlocks := documentOf([]part{{"b1", "paragraph", "$x$"}})
	thirdAt := writeStoredVersion(t, tx, artifact, 3, third)
	if _, err := tx.Exec(ctx, `update artifact_versions set renderer_version = case when number = 3 then 100 else 4 end where artifact_id = $1`, artifact); err != nil {
		t.Fatal(err)
	}
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 3, thirdAt, third, thirdBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 3: won=%t err=%v", won, err)
	}
	changes := blockChanges(t, tx, artifact)
	if got := changes["b1"]; got.version != 3 {
		t.Fatalf("formula x at version 3 is dated to version %d, which stores literal $x$ in the base grammar; want 3", got.version)
	}
}

// A newer math writer escapes literal dollars even in a document holding no formula. The block
// index cuts that version in the math grammar its stamp reads, so its paragraph is `\$x\$`, never
// the formula `$x$` a later version holds: the literal dollars must not date that formula back to
// their version, and dollar-free text still dates back.
func TestDeferredFormulaDatingChecksTheRerendersGrammar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "spec-md")
	first, firstBlocks := documentOf([]part{{"formula", "paragraph", "Before."}, {"plain", "paragraph", "Before too."}})
	firstAt := writeStoredVersion(t, tx, artifact, 1, first)
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 1, firstAt, first, firstBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatal(err)
	}
	literal, _ := documentOf([]part{{"formula", "paragraph", `\$x\$`}, {"plain", "paragraph", "Plain."}})
	secondAt := writeStoredVersion(t, tx, artifact, 2, literal)
	formula, blocks := documentOf([]part{{"formula", "paragraph", "$x$"}, {"plain", "paragraph", "Plain."}})
	thirdAt := writeStoredVersion(t, tx, artifact, 3, formula)
	if _, err := tx.Exec(ctx, `
		update artifact_versions set renderer_version = $2 where artifact_id = $1 and number in (2, 3)
	`, artifact, pmdoc.MathRendererVersion+1); err != nil {
		t.Fatal(err)
	}
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 3, thirdAt, formula, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index the formula after a literal-dollar version: won %t, %v", won, err)
	}
	changes := blockChanges(t, tx, artifact)
	if got := changes["formula"]; got.version != 3 || !got.at.Equal(thirdAt) {
		t.Fatalf("formula x is dated at version %d, %s; want version 3, %s, never the earlier literal dollars", got.version, got.at, thirdAt)
	}
	if got := changes["plain"]; got.version != 2 || !got.at.Equal(secondAt) {
		t.Fatalf("dollar-free text is dated at version %d, %s; want version 2, %s", got.version, got.at, secondAt)
	}
	var version int
	var body string
	if err := tx.QueryRow(ctx, `
		select version, text from document_block_texts
		where artifact_id = $1 and block_id = 'formula' order by version desc limit 1
	`, artifact).Scan(&version, &body); err != nil {
		t.Fatal(err)
	}
	if version != 3 || body != "$x$" {
		t.Fatalf("the formula's text row is version %d, %q; want version 3 holding $x$", version, body)
	}
}
