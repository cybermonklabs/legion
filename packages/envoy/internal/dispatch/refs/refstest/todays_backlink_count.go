package refstest

import (
	"embed"
	"slices"
	"strings"
	"testing"
)

// todaysBacklinkCount is the count's statement as refs.backlinkCountSQL wrote it at
// cybermonklabs/legion 16d6d3e2ae80, before the count read each relation's newest tuple once and
// left out the mentions a block holds before the visibility test: one file for each shape the
// issue read sends, an issue's own count and its open asks' counts, each over one address and
// over an array of them.
//
//go:embed todays_backlink_count/*.sql
var todaysBacklinkCount embed.FS

// askExclusions is refs.AskBacklinkExclusions, the kinds every ask count leaves out, as the ask
// files were written with them. A copy, since this package imports nothing of refs.
var askExclusions = []string{"replies_to", "part_of"}

// TodaysBacklinkCountSQL is the oracle the count's tests hold refs's statement to: the statement
// the count sent before this one, for toKind's addresses with excludeKinds left out, binding one
// address as itself where one is set (refs.backlinkCountStatement). It binds the same parameters as
// the statement it stands for, so a test sends it in that one's place (refs.WithCountStatement)
// and compares what each counts. It holds the issue read's two shapes alone, an issue with no
// exclusion and an ask with refs.AskBacklinkExclusions; ok is false for any other.
func TodaysBacklinkCountSQL(toKind string, excludeKinds []string, one bool) (string, bool) {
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
	text, err := todaysBacklinkCount.ReadFile("todays_backlink_count/" + toKind + "-" + shape + ".sql")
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

// WithBlockTupleArmTwice is statement, a count's statement of today's form or of refs's, with each
// of its block-tuples arms, the store's links of document blocks, read twice: the control the
// count's equality tests must fail on, since a seed whose tuples those arms count then counts each
// twice. An ask's count holds two, one over the ask and one over its current parts. ok is false
// where statement is no count's statement or holds no such arm.
func WithBlockTupleArmTwice(statement string) (string, bool) {
	if !strings.HasPrefix(statement, countHead) || !strings.HasSuffix(statement, countTail) {
		return "", false
	}
	var arms []string
	doubled := false
	for _, arm := range strings.Split(statement[len(countHead):len(statement)-len(countTail)], " union all ") {
		arms = append(arms, arm)
		if strings.Contains(arm, "graph_tuples") && strings.Contains(arm, "from_kind = 'block'") &&
			strings.Contains(arm, "block_ref_listed(block_pointer_targets(") {
			arms = append(arms, arm)
			doubled = true
		}
	}
	if !doubled {
		return "", false
	}
	return countHead + strings.Join(arms, " union all ") + countTail, true
}

// TodaysStatement is the rewrite of a count's statement (refs.CountStatement) that sends today's
// statement (TodaysBacklinkCountSQL) in its place: the oracle the count's statement is held to. It
// is a plain func type, which refs.WithCountStatement takes as a refs.CountStatement, since this
// package imports nothing of refs. A count today's statements do not hold fails t and sends the
// statement it was given, so the read still runs a statement and answers.
func TodaysStatement(t testing.TB) func(statement, toKind string, excludeKinds []string, one bool) string {
	return func(statement, toKind string, excludeKinds []string, one bool) string {
		today, ok := TodaysBacklinkCountSQL(toKind, excludeKinds, one)
		if !ok {
			t.Errorf("no statement of today's for a %s count excluding %v; the count's own is sent", toKind, excludeKinds)
			return statement
		}
		return today
	}
}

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
