package refstest

import (
	"embed"
	"slices"
	"strings"
	"testing"
)

// main16d6d3e2BacklinkCount is the count's statement as refs.backlinkCountSQL wrote it at main
// 16d6d3e2ae80 of cybermonklabs/legion, for the shapes the issue read sends: one file for each, an
// issue's own count and its open asks' counts, each over one address and over an array of them.
// The package comment says what a change that means a count to answer otherwise does with these
// files.
//
//go:embed main-16d6d3e2-backlink-count/*.sql
var main16d6d3e2BacklinkCount embed.FS

// askExclusions is refs.AskBacklinkExclusions, the kinds every ask count leaves out, as the ask
// files were written with them. A copy, since this package imports nothing of refs.
var askExclusions = []string{"replies_to", "part_of"}

// Main16d6d3e2BacklinkCountSQL is the statement api's TestBacklinkCountEqualsTodaysStatement and
// TestIssueReadAnswerUnchangedInEveryForm hold refs's statement to, and the slow control refs's
// TestBacklinkCountStatementReadsEveryArmThroughAnIndex and
// TestIssueBacklinkCountReadsInProportionToItsSources require their plan checks to fail on: main's
// statement at 16d6d3e2 (main16d6d3e2BacklinkCount) for toKind's addresses with excludeKinds left
// out, binding one address as itself where one is set (refs.backlinkCountStatement). It binds the
// same parameters as the statement it stands for, so an api case sends it in that one's place
// (refs.WithCountStatement) and compares what each counts, and a refs case plans it with the same
// arguments beside that one. It holds the issue read's two shapes alone, an issue with no
// exclusion and an ask with refs.AskBacklinkExclusions; ok is false for any other.
func Main16d6d3e2BacklinkCountSQL(toKind string, excludeKinds []string, one bool) (string, bool) {
	switch {
	case toKind == "issue" && len(excludeKinds) == 0:
	case toKind == "ask" && slices.Equal(excludeKinds, askExclusions):
	default:
		return "", false
	}
	shape := "many"
	if one {
		shape = "one"
	}
	text, err := main16d6d3e2BacklinkCount.ReadFile("main-16d6d3e2-backlink-count/" + toKind + "-" + shape + ".sql")
	if err != nil {
		return "", false
	}
	return strings.TrimSuffix(string(text), "\n"), true
}

// countHead and countTail are what every count's statement is written between: the union of its
// arms, grouped by the address each counts (refs.backlinkCountSQL).
const (
	countHead = `select to_id, count(*)::int from (`
	countTail = `) edge (to_id) group by to_id`
)

// WithBlockTupleArmTwice is statement, a count's statement of main's at 16d6d3e2 or of refs's,
// with each of its block-tuples arms, the store's links of document blocks, read twice: the
// control the count's equality tests must fail on, since a seed whose tuples those arms count then
// counts each twice. An ask's count holds two, one over the ask and one over its current parts. ok
// is false where statement is no count's statement or holds no such arm.
func WithBlockTupleArmTwice(statement string) (string, bool) {
	if !strings.HasPrefix(statement, countHead) || !strings.HasSuffix(statement, countTail) {
		return "", false
	}
	var arms []string
	doubled := false
	for _, arm := range strings.Split(statement[len(countHead):len(statement)-len(countTail)], " union all ") {
		arms = append(arms, arm)
		if strings.Contains(arm, "graph_tuples") && strings.Contains(arm, "from_kind = 'block'") && listsPointerTargets(arm) {
			arms = append(arms, arm)
			doubled = true
		}
	}
	if !doubled {
		return "", false
	}
	return countHead + strings.Join(arms, " union all ") + countTail, true
}

// listsPointerTargets says arm holds the block-tuples arm's types test, the one test no other arm
// of a count makes: main's at 16d6d3e2 calls block_ref_listed, and this pull request's arm calls
// block_node_listed, which reads the target's type off its node (migration 20261126050009), over
// the same attribute targets (block_pointer_targets).
func listsPointerTargets(arm string) bool {
	return strings.Contains(arm, "block_ref_listed(block_pointer_targets(") ||
		strings.Contains(arm, "block_node_listed(block_pointer_targets(")
}

// Main16d6d3e2Statement is the rewrite of a count's statement (refs.CountStatement) that sends
// main's statement at 16d6d3e2 (Main16d6d3e2BacklinkCountSQL) in its place: the oracle the count's
// statement is held to. It is a plain func type, which refs.WithCountStatement takes as a
// refs.CountStatement, since this package imports nothing of refs. A count main's statements at
// 16d6d3e2 do not hold fails t and sends the statement it was given, so the read still runs a
// statement and answers.
//
// Main's statement reads the acting credential's kind and id at the top of $3, where main's
// graphstore.ActingCredential bound the author the credential proved, {kind, id}, alone. This pull
// request's ActingCredential, merged with cybermonklabs/legion#4193 at a862d46f16, binds the whole
// credential, with that same author under "author". So the rewrite reads $3's "author" wherever
// main's statement reads $3: the value main bound, and null for a credential that proves nobody, as
// main's was. Main16d6d3e2BacklinkCountSQL, which the refs plan controls run, is left as it is.
//
// Main's arm over an issue's attached artifacts (mainAttachedArm) counts every artifact of the
// issue. This pull request gives an issue two artifacts that are parts of it, its tree and its
// decisions query, which its count, its Referenced-by list and its read's documents leave out, and
// which main's release never wrote, so main's count never met one. issueOwnArtifact is that test
// over an artifacts row alias, refs.IssueOwnArtifactSQL, which a caller hands in since this
// package imports nothing of refs; the rewrite leaves those artifacts out of main's arm, which
// changes nothing main counted over any database main wrote. An issue's statement that holds no
// such arm fails t, so a text this rewrite does not find is never sent as if it had been.
func Main16d6d3e2Statement(t testing.TB, issueOwnArtifact func(alias string) string) func(statement, toKind string, excludeKinds []string, one bool) string {
	return func(statement, toKind string, excludeKinds []string, one bool) string {
		atMain, ok := Main16d6d3e2BacklinkCountSQL(toKind, excludeKinds, one)
		if !ok {
			t.Errorf("no statement of main's at 16d6d3e2 for a %s count excluding %v; the count's own is sent", toKind, excludeKinds)
			return statement
		}
		atMain = strings.ReplaceAll(atMain, `($3::jsonb)`, `(($3::jsonb) -> 'author')`)
		if arms := strings.Count(atMain, mainAttachedArm); toKind == "issue" && arms != 1 {
			t.Errorf("main's statement at 16d6d3e2 for an issue's count holds %d arm over its attached artifacts, want 1", arms)
		}
		return strings.ReplaceAll(atMain, mainAttachedArm, mainAttachedArm+`not `+issueOwnArtifact("a")+` and `)
	}
}

// mainAttachedArm is the head of the where clause of main's arm over an issue's attached
// artifacts, as main's statement at 16d6d3e2 writes it (main-16d6d3e2-backlink-count/issue-*.sql).
const mainAttachedArm = `from artifacts a where a.issue_key is not null and `

// BlockTuplesTwice is the rewrite of a count's statement (refs.CountStatement) that sends it with
// its block-tuples arms read twice (WithBlockTupleArmTwice): the control a comparison with the
// oracle must fail on, which it can only where the seed fills those arms. A statement that holds
// no such arm fails t and is sent as it is, so the read still runs a statement and answers.
func BlockTuplesTwice(t testing.TB) func(statement, toKind string, excludeKinds []string, one bool) string {
	return func(statement, toKind string, _ []string, _ bool) string {
		twice, ok := WithBlockTupleArmTwice(statement)
		if !ok {
			t.Errorf("the %s count's statement holds no block-tuples arm to read twice; it is sent as it is", toKind)
			return statement
		}
		return twice
	}
}
