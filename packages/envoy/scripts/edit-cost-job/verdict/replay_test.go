package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The replay's rows are written here rather than captured, since every digest a row carries is
// the digest of that row's own bytes: a fixture whose bytes and digests were written apart could
// not hold the compare's first check. replayFile writes one tree's file, filling each digest from
// the bytes beside it, as the docs test fills them (docs/edits.go, the stored token).
func replayFile(t *testing.T, name string, rows ...replayRow) string {
	t.Helper()
	var lines strings.Builder
	for _, row := range rows {
		if row.VersionTokenJSON != "" && row.DocumentToken == "" {
			row.DocumentToken = digestOf(row.VersionTokenJSON)
		}
		if row.OutcomeTokenJSON != "" && row.OutcomeToken == "" {
			row.OutcomeToken = digestOf(row.OutcomeTokenJSON)
		}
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
