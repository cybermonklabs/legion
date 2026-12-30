//go:build testhooks

package experiments_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const experimentProofRuleCases = "testdata/proof-rule-v5-cases.json"

const experimentProofRuleCasesSHA256 = "b11d5d888a560feba0f68dc673abb9d25b9d1f2f7764b10702231cb059cbe2fe"

// TestEachMergeHasTheKindOfItsSharedProofRuleCase runs every case of the delivered-proof rule, version
// 5, that the Activity prototype and Dispatch share: testdata/proof-rule-v5-cases.json is
// packages/activity/server/surfaces/experiment/proof-rule-v5-cases.json at commit
// cad3ed37ae9c39e937762e4869c48d8fd331e8fa with one directory name changed, and the test fails
// when its sha256 is not this copy's. Each case gives a merge's evidence and its files as the
// merge facts' object form gives them, read by Dispatch's reader, and the kind the rule gives it;
// the kind must be that one, with a gap exactly when it is unknown. The cases cover proof
// declaration kinds of Lean and Rocq, pairing by full name across files, move groups by the last
// part of a name with «» escapes, files whose status, paths or counts do not agree, a file with no
// declarations member, version 4 evidence and every evidence value. A file that lists no case
// fails, never passes.
func TestEachMergeHasTheKindOfItsSharedProofRuleCase(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(experimentProofRuleCases)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(text); hex.EncodeToString(sum[:]) != experimentProofRuleCasesSHA256 {
		t.Fatalf("%s has sha256 %x, want %s, the prototype's file at cad3ed37ae9c with one directory name changed", experimentProofRuleCases, sum, experimentProofRuleCasesSHA256)
	}
	var cases []struct {
		Name     string                          `json:"name"`
		Rule     string                          `json:"rule"`
		Evidence string                          `json:"evidence"`
		Files    []telemetry.ExperimentMergeFile `json:"files"`
		Kind     string                          `json:"kind"`
	}
	if err := json.Unmarshal(text, &cases); err != nil {
		t.Fatalf("read %s: %v", experimentProofRuleCases, err)
	}
	kinds := map[string]string{
		"proof": "proof", "proofChange": "proof_change", "other": "other", "unknown": "unknown",
	}
	if len(cases) != 64 {
		t.Fatalf("UNKNOWN: %s holds %d cases, want the 64 of the prototype's file", experimentProofRuleCases, len(cases))
	}
	for _, tc := range cases {
		want, known := kinds[tc.Kind]
		if !known {
			t.Errorf("%s (%s) expects the kind %q, which the rule does not have", tc.Name, tc.Rule, tc.Kind)
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			kind, gap := api.ExperimentKindOfForTest(&tc.Evidence, tc.Files)
			if kind != want || (gap != nil) != (want == "unknown") {
				gapText := "none"
				if gap != nil {
					gapText = api.ExperimentGapWordsForTest[*gap](1)
				}
				t.Errorf("%s: kind = %s (gap: %s), want %s with a gap exactly when unknown", tc.Rule, kind, gapText, want)
			}
		})
	}
}

// TestAMergeWhoseEvidenceTheRuleCannotReadIsUnknownWithItsGap holds each merge the rule cannot
// read to the kind unknown and to the gap the prototype gives it, by the text Dispatch writes for
// two merges of that gap. Evidence other than declarations_complete, declarations_incomplete and
// no_lean_or_rocq_file is unrecognized, version 4's complete, incomplete and no_proof_path
// included, and so is no evidence. A file with no declarations member gives no declaration
// evidence, a proof declaration with no name or an empty one has no readable name, an incomplete
// file list does not say the file list is complete, a file the facts did not count whole or with a
// null count on a Lean or Rocq side has no certain count, and a declaration of a side that is
// neither before nor after, or more placeholders on a side than the file's count, does not agree
// with the file. The controls are known: the same falling theorem with complete declarations adds a
// proof, and a definition with no name beside it is no gap, since only proof declarations need a
// name. A file's reason decides nothing: a file not counted whole has no certain count with its
// reason as without it, a falling theorem adds a proof as an eight-member tuple and even beside a
// reason, and an unreadable comparison, declarations_incomplete with no file, has its own gap.
func TestAMergeWhoseEvidenceTheRuleCannotReadIsUnknownWithItsGap(t *testing.T) {
	t.Parallel()
	const falls = `{"old_path": "Linux/A/Proof.lean", "new_path": "Linux/A/Proof.lean", "status": "modified", ` +
		`"before_count": 1, "after_count": 0, "complete": 1, "declarations": [` +
		`{"side": "before", "kind": "theorem", "name": "Linux.A.cmp_spec", "count": 1}, ` +
		`{"side": "after", "kind": "theorem", "name": "Linux.A.cmp_spec", "count": 0}]}`
	declared := func(declarations string) string {
		return `{"old_path": "Linux/A/Proof.lean", "new_path": "Linux/A/Proof.lean", "status": "modified", ` +
			`"before_count": 1, "after_count": 0, "complete": 1, "declarations": [` + declarations + `]}`
	}
	unrecognized := "the facts give 2 merges unrecognized proof evidence"
	for _, tc := range []struct {
		name     string
		evidence *string
		files    string
		kind     string
		gap      string
	}{
		{"control: declarations_complete and a falling theorem", new("declarations_complete"), "[" + falls + "]", api.ExperimentMergeProofForTest, ""},
		{"control: a definition with no name", new("declarations_complete"), "[" + declared(
			`{"side": "before", "kind": "theorem", "name": "Linux.A.cmp_spec", "count": 1}, `+
				`{"side": "after", "kind": "theorem", "name": "Linux.A.cmp_spec", "count": 0}, `+
				`{"side": "before", "kind": "def", "name": null, "count": 0}`) + "]", api.ExperimentMergeProofForTest, ""},
		{"version 4's complete", new("complete"), "[" + falls + "]", api.ExperimentMergeUnknownForTest, unrecognized},
		{"version 4's incomplete", new("incomplete"), "[" + falls + "]", api.ExperimentMergeUnknownForTest, unrecognized},
		{"version 4's no_proof_path", new("no_proof_path"), "[]", api.ExperimentMergeUnknownForTest, unrecognized},
		{"a future format", new("future_format"), "[" + falls + "]", api.ExperimentMergeUnknownForTest, unrecognized},
		{"a marker that the scoped read never sends", new("disagree"), "[" + falls + "]", "unknown", unrecognized},
		{"empty evidence", new(""), "[" + falls + "]", api.ExperimentMergeUnknownForTest, unrecognized},
		{"no evidence", nil, "[" + falls + "]", api.ExperimentMergeUnknownForTest, unrecognized},
		{"an incomplete file list", new("declarations_incomplete"), "[" + falls + "]", api.ExperimentMergeUnknownForTest,
			"the facts do not say the file list of 2 merges is complete"},
		{"a file with no declarations member", new("declarations_complete"), `[{"old_path": "Linux/A/Proof.lean", ` +
			`"new_path": "Linux/A/Proof.lean", "status": "modified", "before_count": 1, "after_count": 0, "complete": 1}]`,
			api.ExperimentMergeUnknownForTest, "the facts give 2 merges no declaration evidence"},
		{"a theorem with no name", new("declarations_complete"), "[" + declared(
			`{"side": "before", "kind": "theorem", "name": null, "count": 1}, {"side": "after", "kind": "theorem", "name": null, "count": 0}`) + "]",
			api.ExperimentMergeUnknownForTest, "a proof declaration in 2 merges has no readable name"},
		{"a lemma with an empty name", new("declarations_complete"), "[" + declared(
			`{"side": "before", "kind": "lemma", "name": "", "count": 1}`) + "]",
			api.ExperimentMergeUnknownForTest, "a proof declaration in 2 merges has no readable name"},
		{"a file the facts did not count whole", new("declarations_complete"), `[{"old_path": "Linux/A/Proof.lean", ` +
			`"new_path": "Linux/A/Proof.lean", "status": "modified", "before_count": 1, "after_count": 0, "complete": 0, "declarations": []}]`,
			api.ExperimentMergeUnknownForTest, "a Lean or Rocq file in 2 merges has no certain count"},
		{"a file not counted whole, with its reason", new("declarations_complete"), `[{"old_path": "Kernel/B.v", ` +
			`"new_path": "Kernel/B.v", "status": "modified", "before_count": null, "after_count": null, "complete": 0, ` +
			`"declarations": [], "reason": "rocq_not_read"}]`,
			api.ExperimentMergeUnknownForTest, "a Lean or Rocq file in 2 merges has no certain count"},
		{"control: a falling theorem as a tuple of eight members", new("declarations_complete"),
			`[["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, ` +
				`[["before", "theorem", "Linux.A.cmp_spec", 1], ["after", "theorem", "Linux.A.cmp_spec", 0]], ""]]`,
			api.ExperimentMergeProofForTest, ""},
		{"a falling theorem beside a reason", new("declarations_complete"), "[" + strings.TrimSuffix(falls, "}") +
			`, "reason": "import_can_rewrite_placeholder"}]`, api.ExperimentMergeProofForTest, ""},
		{"an unreadable comparison", new("declarations_incomplete"), "[]", api.ExperimentMergeUnknownForTest,
			"the collector could not compare the files of 2 merges (comparison_unavailable)"},
		{"a Lean side with no count", new("declarations_complete"), `[{"old_path": "Linux/A/Proof.lean", ` +
			`"new_path": "Linux/A/Proof.lean", "status": "modified", "before_count": 1, "after_count": null, "complete": 1, "declarations": []}]`,
			api.ExperimentMergeUnknownForTest, "a Lean or Rocq file in 2 merges has no certain count"},
		{"a declaration of neither side", new("declarations_complete"), "[" + declared(
			`{"side": "between", "kind": "theorem", "name": "Linux.A.cmp_spec", "count": 0}`) + "]",
			api.ExperimentMergeUnknownForTest, "the file status, paths, or declaration counts of 2 merges do not agree"},
		{"more placeholders than the file holds", new("declarations_complete"), "[" + declared(
			`{"side": "before", "kind": "theorem", "name": "Linux.A.cmp_spec", "count": 2}`) + "]",
			api.ExperimentMergeUnknownForTest, "the file status, paths, or declaration counts of 2 merges do not agree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var files []telemetry.ExperimentMergeFile
			if err := json.Unmarshal([]byte(tc.files), &files); err != nil {
				t.Fatalf("read the files: %v", err)
			}
			kind, gap := api.ExperimentKindOfForTest(tc.evidence, files)
			text := ""
			if gap != nil {
				text = api.ExperimentGapWordsForTest[*gap](2)
			}
			if kind != tc.kind || text != tc.gap {
				t.Errorf("kind = %s, gap %q; want %s and %q", kind, text, tc.kind, tc.gap)
			}
		})
	}
	if words := api.ExperimentGapWordsForTest[api.ExperimentGapAttributionForTest](1); !strings.Contains(words, "1 merge no single pull request") {
		t.Errorf("the attribution gap of 1 merge reads %q, want it to name 1 merge", words)
	}
}
