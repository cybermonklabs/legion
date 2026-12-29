package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func replayTestRow() replayRow {
	return replayRow{
		Shape: "generated/case-000", Edit: "write 0; operation 0: replace Alpha", Room: "warm",
		VersionMade: true, VersionMarkdown: "Alpha changed.\n", ReplayedMarkdown: "Alpha changed.\n",
		VersionTokenJSON: `{"type":"doc"}`, DocumentToken: digestOf(`{"type":"doc"}`),
		OutcomeChanged: true, OutcomeToken: digestOf(`{"type":"doc"}`), OutcomeTokenJSON: `{"type":"doc"}`,
		ReadBack: json.RawMessage(`[{"applied":1,"unchanged":[],"written":"Alpha changed.","added_ask_blocks":[]}]`),
		LostOps: json.RawMessage(`[]`),
		Blocks: json.RawMessage(`[{"id":"seed-00000001","position":0,"parent":null}]`),
		Tuples: json.RawMessage(`[{"from_kind":"artifact","from_id":"<document>","kind":"part_of","to_kind":"block","to_id":"seed-00000001","asserted":true}]`),
	}
}

func replayTestFile(t *testing.T, rows ...replayRow) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "replay.jsonl")
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	for _, row := range rows {
		if err := encoder.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func replayTestCompare(t *testing.T, base, head []replayRow, want string) string {
	t.Helper()
	var output bytes.Buffer
	err := replayCompare(&output, replayTestFile(t, base...), replayTestFile(t, head...))
	if want == "" {
		if err != nil {
			t.Fatalf("compare: %v", err)
		}
	} else if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("compare answered %v, want an error holding %q", err, want)
	}
	return output.String()
}

func TestReplayCompareHoldsEverySemanticColumn(t *testing.T) {
	t.Parallel()
	one, two := 1, 2
	base := replayTestRow()
	base.TasksDone, base.TasksTotal, base.TasksVersion = &one, &two, &two
	for _, row := range []struct {
		name string
		change func(*replayRow)
	}{
		{"shape", func(row *replayRow) { row.Shape += " changed" }},
		{"edit", func(row *replayRow) { row.Edit += " changed" }},
		{"room", func(row *replayRow) { row.Room = "cold" }},
		{"error", func(row *replayRow) { row.Error = "operation 0: refused" }},
		{"version_made", func(row *replayRow) { row.VersionMade = false }},
		{"version_markdown", func(row *replayRow) { row.VersionMarkdown += "wrong\n" }},
		{"replayed_markdown", func(row *replayRow) { row.ReplayedMarkdown += "wrong\n" }},
		{"version_token_json", func(row *replayRow) { row.VersionTokenJSON = `{"type":"paragraph"}`; row.DocumentToken = digestOf(row.VersionTokenJSON) }},
		{"document_token", func(row *replayRow) { row.DocumentToken = "" }},
		{"outcome_changed", func(row *replayRow) { row.OutcomeChanged = false }},
		{"outcome_token", func(row *replayRow) { row.OutcomeToken = "" }},
		{"outcome_token_json", func(row *replayRow) { row.OutcomeTokenJSON = `{"type":"paragraph"}`; row.OutcomeToken = digestOf(row.OutcomeTokenJSON) }},
		{"read_back", func(row *replayRow) { row.ReadBack = json.RawMessage(`[{"applied":0}]`) }},
		{"tasks_done", func(row *replayRow) { row.TasksDone = &two }},
		{"tasks_total", func(row *replayRow) { row.TasksTotal = &one }},
		{"tasks_version", func(row *replayRow) { row.TasksVersion = &one }},
		{"lost_ops", func(row *replayRow) { row.LostOps = json.RawMessage(`null`) }},
		{"blocks", func(row *replayRow) { row.Blocks = json.RawMessage(`[{"id":"seed-00000001","position":1,"parent":null}]`) }},
		{"tuples", func(row *replayRow) { row.Tuples = json.RawMessage(`[]`) }},
		{"broken", func(row *replayRow) { row.Broken = []string{"typed"} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			original, head := base, base
			if row.name == "outcome_token_json" {
				original.OutcomeToken, head.OutcomeToken = "", ""
			}
			row.change(&head)
			if row.name == "outcome_token_json" {
				head.OutcomeToken = ""
			}
			want := "differ in " + row.name + ":"
			switch row.name {
			case "shape", "room":
				want = "sequences that differ"
			case "version_markdown", "replayed_markdown":
				want = "is not its replayed_markdown"
			case "broken":
				want = "broke the rule"
			}
			replayTestCompare(t, []replayRow{original}, []replayRow{head}, want)
		})
	}
}

func TestReplayCompareRejectsChangedSemantics(t *testing.T) {
	t.Parallel()
	base := replayTestRow()
	head := base
	head.ReadBack = json.RawMessage(`[{"applied":1,"unchanged":[],"written":"wrong","added_ask_blocks":[]}]`)
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "read_back")
}

func TestReplayCompareChecksEachDigestBeforeRenaming(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"base", "head"} {
		for _, column := range []string{"document_token", "outcome_token"} {
			t.Run(tree+"/"+column, func(t *testing.T) {
				t.Parallel()
				base, head := replayTestRow(), replayTestRow()
				faulted := &base
				if tree == "head" { faulted = &head }
				if column == "document_token" { faulted.DocumentToken += "-" } else { faulted.OutcomeToken += "-" }
				replayTestCompare(t, []replayRow{base}, []replayRow{head}, column)
			})
		}
	}
}

func TestReplayCompareChecksTheLiteralBytesDigest(t *testing.T) {
	t.Parallel()
	row := replayTestRow()
	row.VersionTokenJSON, row.OutcomeTokenJSON = "{}\n", "{}\n"
	row.DocumentToken = "sha256:ca3d163bab055381827226140568f3bef7eaac187cebd76878e0b63e9e442356"
	row.OutcomeToken = row.DocumentToken
	replayTestCompare(t, []replayRow{row}, []replayRow{row}, "")
}

func TestReplayCompareRequiresReadStateVersionBytes(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"base", "head"} {
		t.Run(tree, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			faulted := &base
			if tree == "head" { faulted = &head }
			faulted.VersionMarkdown += "Browser text from after the read.\n"
			replayTestCompare(t, []replayRow{base}, []replayRow{head}, "replayed_markdown")
		})
	}
}

func TestReplayCompareRequiresAnEmptyReadStateRenderingToo(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.VersionMarkdown, base.ReplayedMarkdown = "", ""
	head.VersionMarkdown, head.ReplayedMarkdown = "Unexpected content.\n", ""
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "is not its replayed_markdown")
}

func TestReplayCompareRenamesMintedIDsBijectivelyWithinEachShape(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.VersionMarkdown, base.ReplayedMarkdown = "edmint-00000001 edmint-00000002 seed-00000001 browser-id\n", "edmint-00000001 edmint-00000002 seed-00000001 browser-id\n"
	head.VersionMarkdown, head.ReplayedMarkdown = "edmint-00000077 edmint-00000091 seed-00000001 browser-id\n", "edmint-00000077 edmint-00000091 seed-00000001 browser-id\n"
	base.VersionTokenJSON, base.OutcomeTokenJSON = `{"id":"edmint-00000001","next":"edmint-00000002"}`, `{"id":"edmint-00000001","next":"edmint-00000002"}`
	head.VersionTokenJSON, head.OutcomeTokenJSON = `{"id":"edmint-00000077","next":"edmint-00000091"}`, `{"id":"edmint-00000077","next":"edmint-00000091"}`
	base.DocumentToken, base.OutcomeToken = digestOf(base.VersionTokenJSON), digestOf(base.OutcomeTokenJSON)
	head.DocumentToken, head.OutcomeToken = digestOf(head.VersionTokenJSON), digestOf(head.OutcomeTokenJSON)
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "")
	head.VersionMarkdown, head.ReplayedMarkdown = "edmint-00000077 edmint-00000077 seed-00000001 browser-id\n", "edmint-00000077 edmint-00000077 seed-00000001 browser-id\n"
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "version_markdown")
}

func TestReplayCompareKeepsOneRenameAcrossWritesButNotAcrossShapes(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.VersionMarkdown, base.ReplayedMarkdown = "edmint-00000001\n", "edmint-00000001\n"
	head.VersionMarkdown, head.ReplayedMarkdown = "edmint-00000077\n", "edmint-00000077\n"
	baseNext, headNext := base, head
	baseNext.Shape, headNext.Shape = "generated/case-001", "generated/case-001"
	headNext.VersionMarkdown, headNext.ReplayedMarkdown = "edmint-00000091\n", "edmint-00000091\n"
	replayTestCompare(t, []replayRow{base, baseNext}, []replayRow{head, headNext}, "")
	baseNext.Shape, headNext.Shape = base.Shape, head.Shape
	baseNext.Edit, headNext.Edit = "write 1", "write 1"
	replayTestCompare(t, []replayRow{base, baseNext}, []replayRow{head, headNext}, "version_markdown")
}

func TestReplayCompareKeepsSeededAndBrowserIDs(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"seed-00000001", "browser-id", "stored-id"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			base.VersionMarkdown, base.ReplayedMarkdown = id+"\n", id+"\n"
			head.VersionMarkdown, head.ReplayedMarkdown = id+"-changed\n", id+"-changed\n"
			replayTestCompare(t, []replayRow{base}, []replayRow{head}, "version_markdown")
		})
	}
}

func TestReplayCompareLimitsBaseDefectExemptionsToTheTerminalWrite(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.Broken, base.LostOps = []string{"lost", "refused"}, json.RawMessage(`[0]`)
	base.Error = "operation 0: an ordinary refusal\nversion: EDIT_LOST_TO_CONCURRENT_CHANGE"
	base.VersionMade, base.VersionMarkdown, base.VersionTokenJSON, base.DocumentToken = false, "", "", ""
	base.Blocks, base.Tuples = json.RawMessage(`[]`), json.RawMessage(`[]`)
	head.Error = "operation 0: an ordinary refusal"
	next := head
	next.Edit = "write 1; operation 0: replace Bravo"
	output := replayTestCompare(t, []replayRow{base}, []replayRow{head, next}, "")
	if !strings.Contains(output, "base ended 1 sequences") { t.Fatalf("missing terminal-defect count: %s", output) }
	head.ReadBack = json.RawMessage(`[]`)
	replayTestCompare(t, []replayRow{base}, []replayRow{head, next}, "read_back")
}

func TestReplayCompareChecksAllHeadRulesAfterBaseTruncation(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.Broken = []string{"typed"}
	next := head
	next.Edit, next.Broken = "write 1", []string{"lost"}
	replayTestCompare(t, []replayRow{base}, []replayRow{head, next}, "broke the rule lost")
}

func TestReplayCompareRejectsUnapprovedOrNonterminalBaseDefects(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"unknown", "nonterminal"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			base.Broken = []string{"unknown"}
			bases, heads := []replayRow{base}, []replayRow{head}
			if kind == "nonterminal" {
				base.Broken = []string{"typed"}
				next := head
				next.Edit = "write 1"
				bases, heads = []replayRow{base, next}, []replayRow{head, next}
			}
			replayTestCompare(t, bases, heads, "broken")
		})
	}
}

func TestReplayCompareRequiresVersionOfAChangedBaseRefusedWrite(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.Broken, base.LostOps, base.Error = []string{"refused"}, json.RawMessage(`[]`), "version: EDIT_LOST_TO_CONCURRENT_CHANGE"
	base.VersionMade, base.VersionMarkdown, base.VersionTokenJSON, base.DocumentToken = false, "", "", ""
	head.VersionMade, head.VersionMarkdown, head.VersionTokenJSON, head.DocumentToken = false, "", "", ""
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "made no version")
}

func TestReplayCompareRejectsUnknownMissingAndTrailingColumns(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(replayTestRow())
	if err != nil { t.Fatal(err) }
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil { t.Fatal(err) }
	delete(fields, "replayed_markdown")
	missing, err := json.Marshal(fields)
	if err != nil { t.Fatal(err) }
	for _, line := range []string{
		strings.TrimSuffix(string(data), "}")+`,"unread_semantics":true}`,
		string(data)+` {}`,
		string(missing),
	} {
		path := filepath.Join(t.TempDir(), "replay.jsonl")
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil { t.Fatal(err) }
		if _, _, err := readReplay(path); err == nil { t.Fatalf("accepted incomplete or unread semantics: %s", line) }
	}
}

func TestReplayCompareRejectsEmptyOrUnequalSequences(t *testing.T) {
	t.Parallel()
	row := replayTestRow()
	replayTestCompare(t, nil, nil, "empty file")
	next := row
	next.Edit = "write 1"
	replayTestCompare(t, []replayRow{row}, []replayRow{row, next}, "sequence")
}

func TestVerdictAcceptsOnlyReplayComparison(t *testing.T) {
	t.Parallel()
	base := replayTestFile(t, replayTestRow())
	head := replayTestFile(t, replayTestRow())
	var output, diagnostics bytes.Buffer
	if code := run([]string{"replay-compare", base, head}, &output, &diagnostics); code != 0 || !strings.Contains(output.String(), "replay-compare:") {
		t.Fatalf("replay command exited %d, stdout %q, stderr %q", code, output.String(), diagnostics.String())
	}
	for _, args := range [][]string{nil, {"bench"}, {"outcomes"}, {"replay-compare", base}, {"replay-compare", "--wrong"}} {
		output.Reset()
		diagnostics.Reset()
		if code := run(args, &output, &diagnostics); code != 2 { t.Fatalf("%v exited %d, want usage status 2", args, code) }
	}
	if code := run([]string{"replay-compare", base, filepath.Join(t.TempDir(), "missing.jsonl")}, &output, &diagnostics); code != 1 {
		t.Fatalf("unreadable comparison exited %d, want 1", code)
	}
}
