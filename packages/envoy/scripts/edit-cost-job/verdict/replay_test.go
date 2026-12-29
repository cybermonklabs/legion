package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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
		LostOps:  json.RawMessage(`[]`),
		Blocks:   json.RawMessage(`[{"id":"seed-00000001","position":0,"parent":null}]`),
		Tuples:   json.RawMessage(`[{"from_kind":"artifact","from_id":"<document>","kind":"part_of","to_kind":"block","to_id":"seed-00000001","asserted":true}]`),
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
	err := replayCompare(&output, replayTestFile(t, base...), replayTestFile(t, head...), false)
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
		name   string
		change func(*replayRow)
	}{
		{"shape", func(row *replayRow) { row.Shape += " changed" }},
		{"edit", func(row *replayRow) { row.Edit += " changed" }},
		{"room", func(row *replayRow) { row.Room = "cold" }},
		{"error", func(row *replayRow) { row.Error = "operation 0: refused" }},
		{"version_made", func(row *replayRow) { row.VersionMade = false }},
		{"version_markdown", func(row *replayRow) { row.VersionMarkdown += "wrong\n" }},
		{"replayed_markdown", func(row *replayRow) { row.ReplayedMarkdown += "wrong\n" }},
		{"version_token_json", func(row *replayRow) {
			row.VersionTokenJSON = `{"type":"paragraph"}`
			row.DocumentToken = digestOf(row.VersionTokenJSON)
		}},
		{"document_token", func(row *replayRow) { row.DocumentToken = "" }},
		{"outcome_changed", func(row *replayRow) { row.OutcomeChanged = false }},
		{"outcome_token", func(row *replayRow) { row.OutcomeToken = "" }},
		{"outcome_token_json", func(row *replayRow) {
			row.OutcomeTokenJSON = `{"type":"paragraph"}`
			row.OutcomeToken = digestOf(row.OutcomeTokenJSON)
		}},
		{"read_back", func(row *replayRow) { row.ReadBack = json.RawMessage(`[{"applied":0}]`) }},
		{"tasks_done", func(row *replayRow) { row.TasksDone = &two }},
		{"tasks_total", func(row *replayRow) { row.TasksTotal = &one }},
		{"tasks_version", func(row *replayRow) { row.TasksVersion = &one }},
		{"lost_ops", func(row *replayRow) { row.LostOps = json.RawMessage(`null`) }},
		{"blocks", func(row *replayRow) {
			row.Blocks = json.RawMessage(`[{"id":"seed-00000001","position":1,"parent":null}]`)
		}},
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
				if tree == "head" {
					faulted = &head
				}
				if column == "document_token" {
					faulted.DocumentToken += "-"
				} else {
					faulted.OutcomeToken += "-"
				}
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
			if tree == "head" {
				faulted = &head
			}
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
	if !strings.Contains(output, "base ended 1 sequences") {
		t.Fatalf("missing terminal-defect count: %s", output)
	}
	head.ReadBack = json.RawMessage(`[]`)
	replayTestCompare(t, []replayRow{base}, []replayRow{head, next}, "read_back")
}

func TestReplayCompareIgnoresHeadRulesAfterBaseTruncation(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"broken", "document_token", "outcome_token", "replayed_markdown"} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			base.Broken = []string{"typed"}
			next := head
			next.Edit = "write 1"
			switch rule {
			case "broken":
				next.Broken = []string{"lost"}
			case "document_token":
				next.DocumentToken += "-"
			case "outcome_token":
				next.OutcomeToken += "-"
			case "replayed_markdown":
				next.VersionMarkdown += "Browser text from after the read.\n"
			}
			replayTestCompare(t, []replayRow{base}, []replayRow{head, next}, "")
			baseNext := head
			baseNext.Edit = next.Edit
			want := rule
			if rule == "broken" {
				want = "broke the rule lost"
			}
			replayTestCompare(t, []replayRow{head, baseNext}, []replayRow{head, next}, want)
		})
	}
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
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "replayed_markdown")
	missing, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		strings.TrimSuffix(string(data), "}") + `,"unread_semantics":true}`,
		string(data) + ` {}`,
		string(missing),
	} {
		path := filepath.Join(t.TempDir(), "replay.jsonl")
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readReplay(path); err == nil {
			t.Fatalf("accepted incomplete or unread semantics: %s", line)
		}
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
		if code := run(args, &output, &diagnostics); code != 2 {
			t.Fatalf("%v exited %d, want usage status 2", args, code)
		}
	}
	if code := run([]string{"replay-compare", base, filepath.Join(t.TempDir(), "missing.jsonl")}, &output, &diagnostics); code != 1 {
		t.Fatalf("unreadable comparison exited %d, want 1", code)
	}
}

func TestReplayCompareContinuesAfterAReportedLoss(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.Broken, base.LostOps = []string{"lost"}, json.RawMessage(`[0]`)
	next := head
	next.Edit = "write 1"
	output := replayTestCompare(t, []replayRow{base, next}, []replayRow{head, next}, "")
	if !strings.Contains(output, "base ended 0 sequences") {
		t.Fatalf("a reported loss ended the sequence: %s", output)
	}
	replayTestCompare(t, []replayRow{base}, []replayRow{head, next}, "sequence")
	baseNext := head
	baseNext.Edit = "write 1"
	next.ReadBack = json.RawMessage(`[]`)
	replayTestCompare(t, []replayRow{base, baseNext}, []replayRow{head, next}, "read_back")
}

func TestReplayCompareExemptsOnlyTheBasesStoredDefect(t *testing.T) {
	t.Parallel()
	one, two := 1, 2
	base, head := replayTestRow(), replayTestRow()
	base.Broken = []string{"stored"}
	base.VersionMarkdown = "Browser text from after the read.\n"
	base.VersionTokenJSON = `{"wrong":"version"}`
	base.DocumentToken = digestOf(base.VersionTokenJSON)
	base.Blocks, base.Tuples = json.RawMessage(`[]`), json.RawMessage(`[]`)
	base.TasksDone, base.TasksTotal, base.TasksVersion = &two, &two, &two
	head.TasksDone, head.TasksTotal, head.TasksVersion = &one, &one, &one
	next := head
	next.Edit = "write 1"
	output := replayTestCompare(t, []replayRow{base}, []replayRow{head, next}, "")
	if !strings.Contains(output, "and 1 at a write") {
		t.Fatalf("missing stored-defect stop count: %s", output)
	}
	for _, column := range []string{"version_made", "replayed_markdown", "outcome_token", "outcome_token_json", "read_back", "lost_ops", "error"} {
		t.Run(column, func(t *testing.T) {
			t.Parallel()
			faulted := head
			switch column {
			case "version_made":
				faulted.VersionMade = false
			case "replayed_markdown":
				faulted.ReplayedMarkdown += "Other read state.\n"
				faulted.VersionMarkdown = faulted.ReplayedMarkdown
			case "outcome_token":
				faulted.OutcomeToken = ""
			case "outcome_token_json":
				faulted.OutcomeTokenJSON = `{"wrong":"operation"}`
				faulted.OutcomeToken = digestOf(faulted.OutcomeTokenJSON)
			case "read_back":
				faulted.ReadBack = json.RawMessage(`[]`)
			case "lost_ops":
				faulted.LostOps = json.RawMessage(`[0]`)
			case "error":
				faulted.Error = "operation 0: another refusal"
			}
			want := "differ in " + column + ":"
			if column == "outcome_token_json" {
				want = "differ in outcome_token:"
			}
			replayTestCompare(t, []replayRow{base}, []replayRow{faulted}, want)
		})
	}
	for _, column := range []string{"document_token", "outcome_token", "replayed_markdown"} {
		t.Run("head/"+column, func(t *testing.T) {
			t.Parallel()
			faulted := head
			faulted.Broken = []string{"stored"}
			switch column {
			case "document_token":
				faulted.DocumentToken += "-"
			case "outcome_token":
				faulted.OutcomeToken += "-"
			case "replayed_markdown":
				faulted.VersionMarkdown += "Wrong stored version.\n"
			}
			replayTestCompare(t, []replayRow{base}, []replayRow{faulted}, column)
		})
	}
	badBase := base
	badBase.OutcomeToken += "-"
	replayTestCompare(t, []replayRow{badBase}, []replayRow{head}, "outcome_token")
}

func TestReplayCompareStillComparesVersionMadeForAStoredRefusal(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.Broken = []string{"stored", "refused"}
	base.VersionMade, base.VersionMarkdown, base.VersionTokenJSON, base.DocumentToken = false, "", "", ""
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "version_made")
}

func TestReplayCompareKeepsTypedAndReportedLossColumns(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"typed", "lost"} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			base.Broken = []string{rule}
			head.Blocks = json.RawMessage(`[]`)
			replayTestCompare(t, []replayRow{base}, []replayRow{head}, "blocks")
			head = replayTestRow()
			head.LostOps = json.RawMessage(`[0]`)
			if rule == "typed" {
				replayTestCompare(t, []replayRow{base}, []replayRow{head}, "lost_ops")
			} else {
				replayTestCompare(t, []replayRow{base}, []replayRow{head}, "")
			}
		})
	}
}

func TestReplayCompareRejectsNonterminalStoredAndRefusedDefects(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"stored", "refused"} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			base.Broken = []string{rule}
			next := head
			next.Edit = "write 1"
			replayTestCompare(t, []replayRow{base, next}, []replayRow{head, next}, "nonterminal broken rule")
		})
	}
}

func TestReplayCompareRenamesOnlyComparedColumnValues(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"stored", "refused"} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			base.Broken = []string{rule}
			base.ReplayedMarkdown, head.ReplayedMarkdown = "edmint-00000001\n", "edmint-00000077\n"
			base.VersionMarkdown, head.VersionMarkdown = "edmint-00000002\n", head.ReplayedMarkdown
			base.VersionTokenJSON, head.VersionTokenJSON = `{"id":"edmint-00000003"}`, `{"id":"edmint-00000091"}`
			base.DocumentToken, head.DocumentToken = digestOf(base.VersionTokenJSON), digestOf(head.VersionTokenJSON)
			base.Blocks, head.Blocks = json.RawMessage(`[{"id":"edmint-00000004"}]`), json.RawMessage(`[{"id":"edmint-00000092"}]`)
			base.Tuples, head.Tuples = json.RawMessage(`[{"to_id":"edmint-00000005"}]`), json.RawMessage(`[{"to_id":"edmint-00000093"}]`)
			if rule == "refused" {
				base.VersionMade, base.VersionMarkdown, base.VersionTokenJSON, base.DocumentToken = false, "", "", ""
				base.Error = "version: could not store edmint-00000006"
			}
			baseCold, headCold := replayTestRow(), replayTestRow()
			baseCold.Room, headCold.Room = "cold", "cold"
			baseCold.VersionMarkdown, baseCold.ReplayedMarkdown = "edmint-00000007\n", "edmint-00000007\n"
			headCold.VersionMarkdown, headCold.ReplayedMarkdown = "edmint-00000094\n", "edmint-00000094\n"
			replayTestCompare(t, []replayRow{base, baseCold}, []replayRow{head, headCold}, "")
		})
	}
}

func TestReplayCompareAcceptsAndNamesEqualBreaksOnlyWithTheFlag(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, rule, want string
		flag             bool
		change           func(*replayRow)
	}{
		{name: "strict", rule: "lost", want: "broke the rule lost"},
		{name: "equal loss", rule: "lost", flag: true},
		{name: "equal typed", rule: "typed", flag: true},
		{name: "equal stored", rule: "stored", flag: true},
		{name: "equal refused", rule: "refused", flag: true},
		{name: "different rules", rule: "lost", flag: true, want: "broke the rule", change: func(row *replayRow) { row.Broken = []string{"typed"} }},
		{name: "extra rule", rule: "lost", flag: true, want: "broke the rule", change: func(row *replayRow) { row.Broken = []string{"lost", "typed"} }},
		{name: "different loss verdict", rule: "lost", flag: true, change: func(row *replayRow) { row.LostOps = json.RawMessage(`[0]`) }},
		{name: "different stored answer", rule: "stored", flag: true, change: func(row *replayRow) {
			row.VersionMarkdown += "Browser text from after the read.\n"
			row.ReplayedMarkdown = row.VersionMarkdown
		}, want: "differ in version_markdown"},
		{name: "different answer", rule: "lost", flag: true, want: "differ in read_back", change: func(row *replayRow) { row.ReadBack = json.RawMessage(`[]`) }},
		{name: "equal stored rules keep head version digest", rule: "stored", flag: true, want: "document_token over version_token_json", change: func(row *replayRow) { row.DocumentToken += "-" }},
		{name: "equal stored rules keep outcome digest", rule: "stored", flag: true, want: "outcome_token over outcome_token_json", change: func(row *replayRow) { row.OutcomeToken += "-" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := replayTestRow(), replayTestRow()
			base.Broken, head.Broken = []string{row.rule}, []string{row.rule}
			if row.rule == "refused" {
				base.VersionMade, base.VersionMarkdown, base.VersionTokenJSON, base.DocumentToken = false, "", "", ""
				head = base
			}
			if row.change != nil {
				row.change(&head)
			}
			args := []string{"replay-compare"}
			if row.flag {
				args = append(args, "--allow-equal-breaks")
			}
			args = append(args, replayTestFile(t, base), replayTestFile(t, head))
			var output, diagnostics bytes.Buffer
			code := run(args, &output, &diagnostics)
			if row.want != "" {
				if code != 1 || !strings.Contains(diagnostics.String(), row.want) {
					t.Fatalf("exited %d, stdout %q, stderr %q; want status 1 holding %q", code, output.String(), diagnostics.String(), row.want)
				}
				if strings.Contains(output.String(), "equal broken rules") {
					t.Fatalf("named unequal answers as equal: %s", output.String())
				}
				return
			}
			if code != 0 || !strings.Contains(output.String(), "equal broken rules "+row.rule+": "+base.Shape+" "+base.Edit+" "+base.Room) {
				t.Fatalf("exited %d, stdout %q, stderr %q; want the equal broken row named", code, output.String(), diagnostics.String())
			}
		})
	}
}

func TestReplayCompareAcceptsEqualStoredStateOnlyWithTheFlag(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"equal", "base only", "head only", "different stored markdown", "different version bytes", "different read state"} {
		for _, allow := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/allow=%t", scenario, allow), func(t *testing.T) {
				t.Parallel()
				base := replayTestRow()
				base.Broken = []string{"stored"}
				base.VersionMarkdown = "Browser text from after the read.\n"
				base.VersionTokenJSON = `{"type":"doc","text":"actual stored state"}`
				base.DocumentToken = digestOf(base.VersionTokenJSON)
				base.ReplayedTokenJSON = `{"type":"doc"}`
				head := base
				switch scenario {
				case "base only":
					head.Broken = nil
					head.VersionMarkdown = head.ReplayedMarkdown
					head.VersionTokenJSON = head.ReplayedTokenJSON
					head.DocumentToken = digestOf(head.VersionTokenJSON)
				case "head only":
					base.Broken = nil
					base.VersionMarkdown = base.ReplayedMarkdown
					base.VersionTokenJSON = base.ReplayedTokenJSON
					base.DocumentToken = digestOf(base.VersionTokenJSON)
				case "different stored markdown":
					head.VersionMarkdown += "Another stored answer.\n"
				case "different version bytes":
					head.VersionTokenJSON = `{"type":"doc","text":"another actual state"}`
					head.DocumentToken = digestOf(head.VersionTokenJSON)
				case "different read state":
					head.ReplayedTokenJSON = `{"type":"doc","text":"another read state"}`
				}
				args := []string{"replay-compare"}
				if allow {
					args = append(args, "--allow-equal-breaks")
				}
				args = append(args, replayTestFile(t, base), replayTestFile(t, head))
				var output, diagnostics bytes.Buffer
				code := run(args, &output, &diagnostics)
				if allow && scenario == "equal" {
					if code != 0 || !strings.Contains(output.String(), "equal broken rules stored: "+base.Shape+" "+base.Edit+" "+base.Room) {
						t.Fatalf("equal stored state exited %d, stdout %q, stderr %q", code, output.String(), diagnostics.String())
					}
					return
				}
				if !allow && scenario == "base only" {
					if code != 0 || strings.Contains(output.String(), "equal broken rules") {
						t.Fatalf("strict comparison of a repaired head exited %d, stdout %q, stderr %q", code, output.String(), diagnostics.String())
					}
					return
				}
				if code != 1 || strings.Contains(output.String(), "equal broken rules") {
					t.Fatalf("%s exited %d, stdout %q, stderr %q; want rejection without an equal-row claim", scenario, code, output.String(), diagnostics.String())
				}
			})
		}
	}
}

func TestReplayCompareChecksStoredTokensAgainstTheirOwnBytesInBothModes(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"base", "head"} {
		for _, token := range []string{"document_token", "outcome_token"} {
			for _, allow := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/allow=%t", tree, token, allow), func(t *testing.T) {
					t.Parallel()
					base, head := replayTestRow(), replayTestRow()
					base.Broken, head.Broken = []string{"stored"}, []string{"stored"}
					faulted := &base
					if tree == "head" {
						faulted = &head
					}
					if token == "document_token" {
						faulted.DocumentToken += "-"
					} else {
						faulted.OutcomeToken += "-"
					}
					basePath, headPath := replayTestFile(t, base), replayTestFile(t, head)
					args := []string{"replay-compare"}
					if allow {
						args = append(args, "--allow-equal-breaks")
					}
					args = append(args, basePath, headPath)
					var output, diagnostics bytes.Buffer
					code := run(args, &output, &diagnostics)
					path := basePath
					if tree == "head" {
						path = headPath
					}
					if code != 1 || !strings.Contains(diagnostics.String(), path) || !strings.Contains(diagnostics.String(), token+" over ") {
						t.Fatalf("%s's %s exited %d, stdout %q, stderr %q; want its own-byte digest failure", tree, token, code, output.String(), diagnostics.String())
					}
					if strings.Contains(output.String(), "equal broken rules") {
						t.Fatalf("accepted an inconsistent token: %s", output.String())
					}
				})
			}
		}
	}
}

func TestReplayCompareRequiresTheHeadsVersionTokenToMatchItsReadState(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.ReplayedTokenJSON, head.ReplayedTokenJSON = `{"expected":"read state"}`, `{"expected":"read state"}`
	base.Broken = []string{"stored"}
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "version_token_json")
}

func TestReplayCompareComparesTheExpectedReadStateTokenBytes(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.ReplayedTokenJSON = `{"expected":"base read state"}`
	head.ReplayedTokenJSON = `{"expected":"another read state"}`
	base.Broken, head.Broken = []string{"stored"}, []string{"stored"}
	var output, diagnostics bytes.Buffer
	code := run([]string{"replay-compare", "--allow-equal-breaks", replayTestFile(t, base), replayTestFile(t, head)}, &output, &diagnostics)
	if code != 1 || !strings.Contains(diagnostics.String(), "replayed_token_json") {
		t.Fatalf("different expected states exited %d, stdout %q, stderr %q", code, output.String(), diagnostics.String())
	}
}

func TestReplayCompareKeepsStoredBreaksTerminalWithTheFlag(t *testing.T) {
	t.Parallel()
	base := replayTestRow()
	base.Broken = []string{"stored"}
	next := replayTestRow()
	next.Edit = "write 1"
	var output, diagnostics bytes.Buffer
	code := run([]string{"replay-compare", "--allow-equal-breaks", replayTestFile(t, base, next), replayTestFile(t, base, next)}, &output, &diagnostics)
	if code != 1 || !strings.Contains(diagnostics.String(), "nonterminal broken rule") {
		t.Fatalf("nonterminal equal stored breaks exited %d, stdout %q, stderr %q", code, output.String(), diagnostics.String())
	}
}

func TestReplayCompareRequiresTheHeadsOutcomeTokenToMatchItsReadState(t *testing.T) {
	t.Parallel()
	base, head := replayTestRow(), replayTestRow()
	base.VersionMade, head.VersionMade = false, false
	base.ReplayedTokenJSON, head.ReplayedTokenJSON = `{"expected":"read state"}`, `{"expected":"read state"}`
	base.Broken = []string{"stored"}
	replayTestCompare(t, []replayRow{base}, []replayRow{head}, "outcome_token_json")
}

func TestReplayCompareChecksIdenticalBadTokensInBothModes(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"document_token", "outcome_token"} {
		for _, allow := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/allow=%t", token, allow), func(t *testing.T) {
				t.Parallel()
				row := replayTestRow()
				row.Broken = []string{"stored"}
				if token == "document_token" {
					row.DocumentToken += "-"
				} else {
					row.OutcomeToken += "-"
				}
				args := []string{"replay-compare"}
				if allow {
					args = append(args, "--allow-equal-breaks")
				}
				args = append(args, replayTestFile(t, row), replayTestFile(t, row))
				var output, diagnostics bytes.Buffer
				if code := run(args, &output, &diagnostics); code != 1 || !strings.Contains(diagnostics.String(), token+" over ") {
					t.Fatalf("identical bad %s exited %d, stdout %q, stderr %q", token, code, output.String(), diagnostics.String())
				}
				if strings.Contains(output.String(), "equal broken rules") {
					t.Fatalf("accepted identical inconsistent tokens: %s", output.String())
				}
			})
		}
	}
}
