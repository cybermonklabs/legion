package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The replay's rows are written here rather than captured, since every digest a row carries is
// the digest of that row's own bytes: a fixture whose bytes and digests were written apart could
// not hold the compare's first check. replayFile writes one tree's file, filling each digest from
// the bytes beside it, as the docs test fills them (docs/edits.go, the stored token).
func replayFile(t *testing.T, name string, rows ...replayRow) string {
	t.Helper()
	return replayLines(t, name, stamped(rows)...)
}

func stamped(rows []replayRow) []replayRow {
	filled := slices.Clone(rows)
	for at, row := range filled {
		if row.VersionTokenJSON != "" && row.DocumentToken == "" {
			filled[at].DocumentToken = digestOf(row.VersionTokenJSON)
		}
		if row.OutcomeTokenJSON != "" && row.OutcomeToken == "" {
			filled[at].OutcomeToken = digestOf(row.OutcomeTokenJSON)
		}
	}
	return filled
}

func replayLines(t *testing.T, name string, rows ...replayRow) string {
	t.Helper()
	var lines strings.Builder
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("write the replay row %s %s %s: %v", row.Shape, row.Edit, row.Room, err)
		}
		lines.Write(line)
		lines.WriteByte('\n')
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(lines.String()), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// tokenJSON is a version's or a tree's TokenJSON bytes, as the replay writes them: the ids the
// edits' generator minted beside the seeded id of the corpus's unnamed callout.
func tokenJSON(edited, callout string) string {
	return `{"type":"doc","content":[{"id":"` + edited + `","type":"paragraph","text":"A paragraph."},` +
		`{"id":"` + callout + `","type":"callout","text":"A note."}]}`
}

// replayRows is one tree's two rows: a replace whose version names the minted id edited, and an
// insert that mints another id and names the first again, so one tree's file holds one id twice
// and two ids once each.
func replayRows(first, second, callout string) []replayRow {
	return []replayRow{{
		Shape:            "footnote.md",
		Edit:             "replace",
		Room:             "warm",
		VersionMade:      true,
		VersionMarkdown:  "A paragraph, edited. <!-- " + first + " -->\n",
		VersionTokenJSON: tokenJSON(first, callout),
		OutcomeChanged:   true,
		OutcomeTokenJSON: tokenJSON(first, callout),
		ReadBack:         json.RawMessage(`{"blocks":[{"id":"` + first + `"}]}`),
	}, {
		Shape:            "footnote.md",
		Edit:             "insert after a block",
		Room:             "cold",
		VersionMade:      true,
		VersionMarkdown:  "A paragraph, edited. <!-- " + first + " -->\n\nInserted. <!-- " + second + " -->\n",
		VersionTokenJSON: tokenJSON(second, callout),
		OutcomeChanged:   true,
		OutcomeTokenJSON: tokenJSON(second, callout),
		ReadBack:         json.RawMessage(`{"blocks":[{"id":"` + second + `"},{"id":"` + first + `"}]}`),
	}}
}

// The base's generator mints the lower numbers, since its insert reads the whole document back and
// mints an id for every block the markdown leaves unnamed; the head mints its own. The seeded
// callout's id is the same in both trees and is never renamed.
const seededCallout = "seed-00000003"

func TestTheReplayRenameIsABijectionOverMintedIds(t *testing.T) {
	t.Parallel()

	base := replayRows("edmint-00000001", "edmint-00000002", seededCallout)
	head := replayRows("edmint-00000007", "edmint-00000008", seededCallout)

	for _, row := range []struct {
		name    string
		head    []replayRow
		refusal string // the empty string where the compare must find the files equal
	}{{
		name: "the trees' own minted ids, renamed by order of first appearance",
		head: head,
	}, {
		name:    "two minted ids that differ at the base, one at the head",
		head:    replayRows("edmint-00000007", "edmint-00000007", seededCallout),
		refusal: "version_markdown",
	}, {
		name:    "the seeded callout's id changed",
		head:    replayRows("edmint-00000007", "edmint-00000008", "seed-00000004"),
		refusal: "version_token_json",
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", row.head...))
			switch {
			case row.refusal == "" && err != nil:
				t.Fatalf("the compare refused two files that differ only in their minted ids' numbers: %v", err)
			case row.refusal != "" && err == nil:
				t.Fatal("the compare found the files equal")
			case row.refusal != "" && !strings.Contains(err.Error(), row.refusal):
				t.Fatalf("the refusal reads %v, and it does not name %s", err, row.refusal)
			}
		})
	}

	t.Run("one minted id keeps one name across a tree's rows", func(t *testing.T) {
		t.Parallel()
		// The base names edmint-00000001 in both rows; a head that names one id in its first row
		// and another in its second is not the same run, and the compare says so.
		apart := replayRows("edmint-00000007", "edmint-00000008", seededCallout)
		apart[1].VersionMarkdown = strings.Replace(apart[1].VersionMarkdown, "edmint-00000007", "edmint-00000009", 1)
		apart[1].ReadBack = json.RawMessage(`{"blocks":[{"id":"edmint-00000008"},{"id":"edmint-00000009"}]}`)
		err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", apart...))
		if err == nil {
			t.Fatal("a head that split one minted id in two was found equal to a base that kept one")
		}
		if !strings.Contains(err.Error(), "version_markdown") {
			t.Fatalf("the refusal reads %v, and it does not name the column that differs", err)
		}
	})

	t.Run("a column that holds no id", func(t *testing.T) {
		t.Parallel()
		worded := replayRows("edmint-00000007", "edmint-00000008", seededCallout)
		worded[0].VersionMarkdown = "A paragraph, rewritten. <!-- edmint-00000007 -->\n"
		err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", worded...))
		if err == nil {
			t.Fatal("two files whose stored markdown differs were found equal")
		}
		if !strings.Contains(err.Error(), "version_markdown") {
			t.Fatalf("the refusal reads %v, and it does not name the column that differs", err)
		}
	})

	t.Run("a digest the bytes beside it do not make", func(t *testing.T) {
		t.Parallel()
		patched := replayRows("edmint-00000007", "edmint-00000008", seededCallout)
		patched[0].DocumentToken = digestOf("another document's token json")
		err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", patched...))
		if err == nil {
			t.Fatal("a row whose digest is not its bytes' was compared all the same")
		}
		if !strings.Contains(err.Error(), "document_token over version_token_json") {
			t.Fatalf("the refusal reads %v, and it does not name the digest it checked", err)
		}
	})

	t.Run("the pre-edit token in an anchor-only row's outcome token", func(t *testing.T) {
		t.Parallel()
		// An edit that only orphans a comment anchor writes no version, and its outcome's token
		// is the post-edit tree's all the same. A row carrying the pre-edit token instead is a
		// wrong digest, and the compare refuses it before any rename.
		anchorOnly := func(outcomeTokenJSON, token string) []replayRow {
			return []replayRow{{
				Shape:            "footnote.md",
				Edit:             "a batch that orphans an anchor",
				Room:             "warm",
				OutcomeChanged:   true,
				OutcomeTokenJSON: outcomeTokenJSON,
				OutcomeToken:     token,
				ReadBack:         json.RawMessage(`{"blocks":[]}`),
			}}
		}
		after := tokenJSON("edmint-00000001", seededCallout)
		before := tokenJSON("edmint-00000000", seededCallout)
		basePath := replayFile(t, "base.jsonl", anchorOnly(after, "")...)
		headPath := replayFile(t, "head.jsonl", anchorOnly(after, digestOf(before))...)
		err := replayCompare(io.Discard, basePath, headPath)
		if err == nil {
			t.Fatal("a row carrying the pre-edit token was compared all the same")
		}
		if !strings.Contains(err.Error(), "outcome_token over outcome_token_json") {
			t.Fatalf("the refusal reads %v, and it does not name the digest it checked", err)
		}
	})

	t.Run("an empty file", func(t *testing.T) {
		t.Parallel()
		err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl"))
		if err == nil {
			t.Fatal("an empty replay file was taken as evidence")
		}
		if !strings.Contains(err.Error(), "an empty file is no evidence") {
			t.Fatalf("the refusal reads %v", err)
		}
	})

	t.Run("a row the other tree does not hold", func(t *testing.T) {
		t.Parallel()
		err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", head[0]))
		if err == nil {
			t.Fatal("files of two rows and of one were found equal")
		}
		if !strings.Contains(err.Error(), "2 rows at the base and 1 at the head") {
			t.Fatalf("the refusal reads %v", err)
		}
	})
}

func TestTheReplayRenameScopesMintedIdsToTheirShape(t *testing.T) {
	t.Parallel()
	base := replayRows("edmint-00000001", "edmint-00000002", seededCallout)
	head := replayRows("edmint-00000007", "edmint-00000008", seededCallout)
	secondBase := replayRows("edmint-00000007", "edmint-00000008", seededCallout)
	secondHead := replayRows("edmint-00000008", "edmint-00000007", seededCallout)
	for index := range secondBase {
		secondBase[index].Shape = "another.md"
		secondHead[index].Shape = "another.md"
	}
	base = append(base, secondBase...)
	head = append(head, secondHead...)
	if err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", head...)); err != nil {
		t.Fatalf("independent shapes reusing numeric ids contaminated each other: %v", err)
	}
	head[3].ReadBack = json.RawMessage(`{"blocks":[{"id":"edmint-00000007"},{"id":"edmint-00000007"}]}`)
	if err := replayCompare(io.Discard, replayFile(t, "base.jsonl", base...), replayFile(t, "head.jsonl", head...)); err == nil {
		t.Fatal("a broken relationship within the second shape was found equal")
	}
}

// The docs replay writes one file for each of its tests into a directory of each tree. The compare
// reads a directory's files in name order and judges them as the one file their union would be:
// it prints what the union files print, refuses the same rows under each other's names, and names
// a changed row by its place in the union.
func TestTheReplayJudgesADirectorysFilesAsTheirUnion(t *testing.T) {
	t.Parallel()
	shaped := func(rows []replayRow) []replayRow {
		for index := range rows {
			rows[index].Shape = "another.md"
		}
		return rows
	}
	directory := func(files map[string][]replayRow) string {
		t.Helper()
		dir := t.TempDir()
		for name, rows := range files {
			if err := os.Rename(replayFile(t, name, rows...), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	baseFirst := replayRows("edmint-00000001", "edmint-00000002", seededCallout)
	baseSecond := shaped(replayRows("edmint-00000001", "edmint-00000002", seededCallout))
	headFirst := replayRows("edmint-00000007", "edmint-00000008", seededCallout)
	headSecond := shaped(replayRows("edmint-00000005", "edmint-00000006", seededCallout))
	var union, split strings.Builder
	if err := replayCompare(&union, replayFile(t, "base.jsonl", slices.Concat(baseFirst, baseSecond)...), replayFile(t, "head.jsonl", slices.Concat(headFirst, headSecond)...)); err != nil {
		t.Fatalf("the union files: %v", err)
	}
	base := directory(map[string][]replayRow{"TestA.jsonl": baseFirst, "TestB.jsonl": baseSecond})
	if err := replayCompare(&split, base, directory(map[string][]replayRow{"TestA.jsonl": headFirst, "TestB.jsonl": headSecond})); err != nil || split.String() != union.String() {
		t.Fatalf("the directories printed %q (%v), want what the union files print, %q", split.String(), err, union.String())
	}
	if err := replayCompare(io.Discard, base, directory(map[string][]replayRow{"TestA.jsonl": headSecond, "TestB.jsonl": headFirst})); err == nil || !strings.Contains(err.Error(), "in sequences that differ") {
		t.Fatalf("a head directory holding each file's rows under the other's name answered %v, want its sequences refused", err)
	}
	changed := slices.Clone(headSecond)
	changed[1].VersionMarkdown += "Changed.\n"
	if err := replayCompare(io.Discard, base, directory(map[string][]replayRow{"TestA.jsonl": headFirst, "TestB.jsonl": changed})); err == nil || !strings.Contains(err.Error(), "row 4 of 4") || !strings.Contains(err.Error(), "version_markdown") {
		t.Fatalf("a head directory whose second file changed its last row's markdown answered %v, want row 4 of 4 named in version_markdown", err)
	}
	if _, _, err := readReplay(t.TempDir()); err == nil {
		t.Fatal("a directory holding no replay file was read as a replay")
	}
}

// The generated replay's lost operations, document_blocks rows and graph_tuples rows are columns
// the compare holds the trees to, after the same rename of minted ids as every other column and
// whatever white space their JSON holds: a block the head names by another minted id than the one
// its own markdown names is no rename, and each changed column is named.
func TestTheReplayComparesTheIndexColumns(t *testing.T) {
	t.Parallel()
	indexed := func(first, second string, change func(*replayRow)) []replayRow {
		rows := replayRows(first, second, seededCallout)
		rows[0].LostOps = json.RawMessage(`[]`)
		rows[0].Blocks = json.RawMessage(`[{"id": "` + first + `", "position": 0, "parent": null}]`)
		rows[0].Tuples = json.RawMessage(`[{"from_kind":"block","from_id":"REPLAY-1/gen#` + first + `","kind":"authored_by","to_kind":"person","to_id":"alice","asserted":true}]`)
		if change != nil {
			change(&rows[0])
		}
		return rows
	}
	base := replayFile(t, "base.jsonl", indexed("edmint-00000001", "edmint-00000002", nil)...)
	if err := replayCompare(io.Discard, base, replayFile(t, "head.jsonl", indexed("edmint-00000007", "edmint-00000008", nil)...)); err != nil {
		t.Fatalf("the compare refused two files whose index columns differ only in their minted ids' numbers: %v", err)
	}
	for _, row := range []struct {
		name, column string
		change       func(*replayRow)
	}{
		{"a lost operation", "lost_ops", func(r *replayRow) { r.LostOps = json.RawMessage(`[0]`) }},
		{"a moved position", "blocks", func(r *replayRow) {
			r.Blocks = json.RawMessage(`[{"id":"edmint-00000007","position":1,"parent":null}]`)
		}},
		{"a block named by another minted id", "blocks", func(r *replayRow) {
			r.Blocks = json.RawMessage(`[{"id":"edmint-00000009","position":0,"parent":null}]`)
		}},
		{"a tuple withdrawn", "tuples", func(r *replayRow) {
			r.Tuples = json.RawMessage(`[{"from_kind":"block","from_id":"REPLAY-1/gen#edmint-00000007","kind":"authored_by","to_kind":"person","to_id":"alice","asserted":false}]`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := replayCompare(io.Discard, base, replayFile(t, "head.jsonl", indexed("edmint-00000007", "edmint-00000008", row.change)...))
			if err == nil || !strings.Contains(err.Error(), "differ in "+row.column) {
				t.Fatalf("the compare answered %v, want the column %s named", err, row.column)
			}
		})
	}
}

// The generated replay writes in each row the rules of its sequence that the row's tree broke, and
// each tree ends a sequence at a write that broke one. The compare holds every head row to the
// rules, compares a sequence the base ended only as far as that write, names minted ids without
// the head's rows past it, and at a write the base reported or refused as lost and made no version
// of skips the base's missing version, holds the head to have made one, and holds that version to
// the whole render of what the write read and wrote and to a stored token; every other sequence is
// compared as before.
func TestTheReplayEndsASequenceWhereTheBaseBreaksARule(t *testing.T) {
	t.Parallel()
	sequence := func(room string, minted ...string) []replayRow {
		var rows []replayRow
		for at, id := range minted {
			rows = append(rows, replayRow{
				Shape:            "generated/case-000",
				Edit:             "write " + strconv.Itoa(at),
				Room:             room,
				VersionMade:      true,
				VersionMarkdown:  "Lima paragraph holds pine. <!-- " + id + " -->\n",
				ReplayedMarkdown: "Lima paragraph holds pine. <!-- " + id + " -->\n",
				VersionTokenJSON: tokenJSON(id, seededCallout),
				OutcomeChanged:   true,
				OutcomeTokenJSON: tokenJSON(id, seededCallout),
				LostOps:          json.RawMessage(`[]`),
			})
		}
		return rows
	}
	head := func(change, stored func([]replayRow)) string {
		rows := append(sequence("warm", "edmint-00000001", "edmint-00000002", "edmint-00000003"),
			sequence("cold", "edmint-00000004", "edmint-00000005")...)
		if change != nil {
			change(rows)
		}
		rows = stamped(rows)
		if stored != nil {
			stored(rows)
		}
		return replayLines(t, "head.jsonl", rows...)
	}
	misplaced := func(broken ...string) []replayRow {
		rows := append(sequence("warm", "edmint-00000001"), sequence("cold", "edmint-00000002", "edmint-00000003")...)
		rows[0].Broken = broken
		return rows
	}
	lost := func(rules ...string) []replayRow {
		rows := append(sequence("warm", "edmint-00000001", "edmint-00000002"), sequence("cold", "edmint-00000003", "edmint-00000004")...)
		rows[1].Broken, rows[1].LostOps = rules, json.RawMessage(`[0]`)
		if slices.Contains(rules, "refused") {
			rows[1].VersionMade, rows[1].VersionMarkdown, rows[1].ReplayedMarkdown, rows[1].VersionTokenJSON = false, "", "", ""
			rows[1].Error = "version: the text operation 0 wrote was removed by a concurrent change to the document before this write could be versioned, so nothing was written"
		}
		return rows
	}
	const refusedOperation = "operation 1: outside Proof schema: the markdown the document would be stored as reads back otherwise (front matter reads back as a horizontal rule)"
	unversionedLoss := func() []replayRow {
		rows := lost("lost")
		rows[1].VersionMade, rows[1].VersionMarkdown, rows[1].ReplayedMarkdown, rows[1].VersionTokenJSON = false, "", "", ""
		rows[1].Error = refusedOperation + "\nversion: document service unavailable: the write's fork was released"
		return rows
	}
	refusedOperationOnly := func(rows []replayRow) { rows[1].Error = refusedOperation }
	cedar := func(rows []replayRow) {
		rows[1].VersionMarkdown = "Lima paragraph holds cedar. <!-- edmint-00000002 -->\n"
	}
	unstamped := func(rows []replayRow) { rows[1].DocumentToken = "" }
	for _, row := range []struct {
		name    string
		base    []replayRow
		change  func([]replayRow)
		stored  func([]replayRow)
		refusal string // the empty string where the compare must find the files equal
	}{
		{name: "a sequence the base ended where it did not keep a browser's typed words", base: misplaced("typed")},
		{name: "a sequence the base ended at a write it refused as lost", base: lost("lost", "refused")},
		{name: "a sequence the base ended at a write it reported as lost", base: lost("lost")},
		{name: "a sequence the base ended at a write it reported as lost and made no version of", base: unversionedLoss(), change: refusedOperationOnly},
		{name: "a row of the head that broke a rule", base: misplaced("typed"), refusal: "broke the rule typed", change: func(rows []replayRow) {
			rows[1].Broken = []string{"typed"}
		}},
		{name: "a head that broke a rule where the base broke none", base: lost("lost", "refused"), refusal: "broke the rule lost", change: func(rows []replayRow) {
			rows[3].Broken = []string{"lost"}
		}},
		{name: "a head that made no version where the base refused the write as lost", base: lost("lost", "refused"), refusal: "made no version", change: func(rows []replayRow) {
			rows[1].VersionMade, rows[1].VersionMarkdown, rows[1].VersionTokenJSON = false, "", ""
		}},
		{name: "a head that made no version where the base reported the write as lost and made none", base: unversionedLoss(), refusal: "made no version", change: func(rows []replayRow) {
			refusedOperationOnly(rows)
			rows[1].VersionMade, rows[1].VersionMarkdown, rows[1].VersionTokenJSON = false, "", ""
		}},
		{name: "a version of a write the base refused as lost that is not the whole render of what the write read and wrote", base: lost("lost", "refused"), refusal: "is not the whole render", change: cedar},
		{name: "a version of a write the base reported as lost and made none of that is not the whole render of what the write read and wrote", base: unversionedLoss(), refusal: "is not the whole render", change: func(rows []replayRow) {
			refusedOperationOnly(rows)
			cedar(rows)
		}},
		{name: "a version of a write the base refused as lost that stored no document_token", base: lost("lost", "refused"), refusal: "stored no document_token", stored: unstamped},
		{name: "a version of a write the base reported as lost and made none of that stored no document_token", base: unversionedLoss(), refusal: "stored no document_token", change: refusedOperationOnly, stored: unstamped},
		{name: "an operation's refusal in the write the base refused as lost", base: lost("lost", "refused"), refusal: "differ in error", change: func(rows []replayRow) {
			rows[1].Error = "operation 0: quote not found"
		}},
		{name: "the version of a write the base reported as lost and versioned", base: lost("lost"), refusal: "differ in version_markdown", change: cedar},
		{name: "a sequence the base ended without a broken rule", base: misplaced(), refusal: "holds 1 at the base and 3 at the head"},
		{name: "another sequence of the shape", base: misplaced("typed"), refusal: "differ in version_markdown", change: func(rows []replayRow) {
			rows[3].VersionMarkdown = "Lima paragraph holds cedar. <!-- edmint-00000004 -->\n"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := replayCompare(io.Discard, replayFile(t, "base.jsonl", row.base...), head(row.change, row.stored))
			switch {
			case row.refusal == "" && err != nil:
				t.Fatalf("the compare refused a head that keeps every rule where the base broke one: %v", err)
			case row.refusal != "" && err == nil:
				t.Fatal("the compare found the files equal")
			case row.refusal != "" && !strings.Contains(err.Error(), row.refusal):
				t.Fatalf("the refusal reads %v, and it does not say %s", err, row.refusal)
			}
		})
	}
}

func TestEqualityComparisonRejectsIncompleteOrChangedEvidence(t *testing.T) {
	t.Parallel()
	const reference = "b5f4a634ccaede719a78d22a1730c0ac410bf60a"
	const candidate = "93c426545f1d44635c5baf2558823434e438af22"
	makeRows := func() ([]equalityInput, []equalityOutput, []equalityOutput) {
		var inputs []equalityInput
		var base, head []equalityOutput
		for _, test := range equalityNames {
			input := equalityInput{Kind: "case", Test: test, Case: "fixture/1", Shape: "literal.md", Method: "ReadDocumentBlocks",
				Args: []json.RawMessage{json.RawMessage(`{"text":"literal € 😀 \ufeff","attrs":{"level":2},"marks":[{"type":"strong"}]}`)}, Source: candidate}
			inputs = append(inputs, input, equalityInput{Kind: "complete", Test: test, Count: 1, Source: candidate})
			row := equalityOutput{Test: input.Test, Case: input.Case, Shape: input.Shape, Method: input.Method, InputDigest: equalityInputDigest(input), Source: reference, Implementation: "whole-production-reference",
				Output: json.RawMessage(`[{"type":"doc","content":[{"type":"paragraph","attrs":{"blockId":"seed-1"},"content":[{"type":"text","text":"literal € 😀 \ufeff","marks":[{"type":"strong"}]}]}]},false,null]`), Decision: json.RawMessage("null")}
			base = append(base, row)
			row.Source, row.Implementation = candidate, "incremental-production"
			head = append(head, row)
		}
		return inputs, base, head
	}
	write := func(t *testing.T, name string, rows any) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		encoder := json.NewEncoder(file)
		switch rows := rows.(type) {
		case []equalityInput:
			for _, row := range rows {
				if err := encoder.Encode(row); err != nil {
					t.Fatal(err)
				}
			}
		case []equalityOutput:
			for _, row := range rows {
				if err := encoder.Encode(row); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, control := range []string{
		"equal", "missing", "extra", "duplicate", "different-input", "empty-input", "absent-output",
		"wrong-source", "same-source", "whole-self-comparison", "unexpected-refusal",
		"token-digest-mismatch", "token-attrs", "separator", "codepoint", "missing-completion", "missing-blob",
		"empty-question-sequence", "question-id", "question-copied-from", "question-order",
		"question-unavailable", "question-occurrence",
	} {
		t.Run(control, func(t *testing.T) {
			t.Parallel()
			inputs, base, head := makeRows()
			if strings.Contains(control, "question") {
				inputs[0].Method = "BlockQuestionBlocks"
				base[0].Method, head[0].Method = "BlockQuestionBlocks", "BlockQuestionBlocks"
				base[0].InputDigest, head[0].InputDigest = equalityInputDigest(inputs[0]), equalityInputDigest(inputs[0])
				base[0].Output = json.RawMessage(`[[{"ID":"first","CopiedFrom":"origin"},{"ID":"second","CopiedFrom":""}]]`)
				head[0].Output = base[0].Output
			}
			switch control {
			case "missing":
				head = head[1:]
			case "extra":
				extra := head[0]
				extra.Case = "unfrozen"
				head = append(head, extra)
			case "duplicate":
				head = append(head, head[0])
			case "different-input":
				head[0].InputDigest = digestOf("different frozen input")
			case "empty-input":
				inputs = nil
			case "absent-output":
				head[0].Output = nil
			case "wrong-source":
				head[0].Source = reference
			case "same-source":
				err := equalityCompare(io.Discard, write(t, "inputs.jsonl", inputs), write(t, "R.jsonl", base), write(t, "M.jsonl", head), reference, reference)
				if err == nil {
					t.Fatal("accepted identical reference and candidate sources")
				}
				return
			case "whole-self-comparison":
				head[0].Implementation = "whole-production-reference"
			case "unexpected-refusal":
				head[0].Output = json.RawMessage(`[null,false,["error","unexpected refusal"]]`)
			case "token-digest-mismatch":
				inputs[0].Method = "StreamedToken"
				base[0].Method, head[0].Method = "StreamedToken", "StreamedToken"
				base[0].InputDigest, head[0].InputDigest = equalityInputDigest(inputs[0]), equalityInputDigest(inputs[0])
				base[0].Output = json.RawMessage(`["` + digestOf(`{"type":"doc"}`) + `",null,"{\"type\":\"doc\"}"]`)
				head[0].Output = json.RawMessage(`["` + digestOf(`{"type":"other"}`) + `",null,"{\"type\":\"doc\"}"]`)
			case "token-attrs":
				head[0].Output = json.RawMessage(strings.Replace(string(head[0].Output), `"blockId":"seed-1"`, `"blockId":"seed-2"`, 1))
			case "separator":
				head[0].Output = json.RawMessage(strings.Replace(string(head[0].Output), "literal €", "literal  €", 1))
			case "codepoint":
				head[0].Output = json.RawMessage(strings.Replace(string(head[0].Output), "😀", "😁", 1))
			case "missing-completion":
				inputs = inputs[:len(inputs)-1]
			case "missing-blob":
				inputs[0].UpdateBlob = digestOf("absent-blob")
				base[0].InputDigest, head[0].InputDigest = equalityInputDigest(inputs[0]), equalityInputDigest(inputs[0])
			case "empty-question-sequence":
				base[0].Output, head[0].Output = json.RawMessage(`[[]]`), json.RawMessage(`[[]]`)
				base[0].Decision = json.RawMessage(`{"question_sequence_nil":false}`)
				head[0].Decision = json.RawMessage(`{"question_sequence_nil":true}`)
			case "question-id":
				head[0].Output = json.RawMessage(`[[{"ID":"changed","CopiedFrom":"origin"},{"ID":"second","CopiedFrom":""}]]`)
			case "question-copied-from":
				head[0].Output = json.RawMessage(`[[{"ID":"first","CopiedFrom":"changed"},{"ID":"second","CopiedFrom":""}]]`)
			case "question-order":
				head[0].Output = json.RawMessage(`[[{"ID":"second","CopiedFrom":""},{"ID":"first","CopiedFrom":"origin"}]]`)
			case "question-unavailable":
				base[0].Output, head[0].Output = json.RawMessage(`[[]]`), json.RawMessage(`[null]`)
			case "question-occurrence":
				head[0].Output = json.RawMessage(`[[{"ID":"first","CopiedFrom":"origin"},{"ID":"second","CopiedFrom":""},{"ID":"first","CopiedFrom":"origin"}]]`)
			}
			err := equalityCompare(io.Discard, write(t, "inputs.jsonl", inputs), write(t, "R.jsonl", base), write(t, "M.jsonl", head), reference, candidate)
			if (control == "equal" || control == "empty-question-sequence") && err != nil {
				t.Fatal(err)
			}
			if control != "equal" && control != "empty-question-sequence" && err == nil {
				t.Fatalf("accepted %s evidence", control)
			}
		})
	}
}
