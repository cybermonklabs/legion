package refstest

import (
	"embed"
	"fmt"
	"slices"
	"strings"
	"testing"
)

//go:embed main-16d6d3e2-backlink-count/*.sql
var main16d6d3e2BacklinkCount embed.FS

var askExclusions = []string{"replies_to", "part_of"}

func Main16d6d3e2BacklinkCountSQL(toKind string, excludeKinds []string, one bool) (string, bool) {
	statement, err := frozenBacklinkCountSQL(main16d6d3e2BacklinkCount, "main-16d6d3e2-backlink-count", toKind, excludeKinds, one)
	return statement, err == nil
}

func frozenBacklinkCountSQL(snapshot embed.FS, dir, toKind string, excludeKinds []string, one bool) (string, error) {
	switch {
	case toKind == "issue" && len(excludeKinds) == 0:
	case toKind == "ask" && slices.Equal(excludeKinds, askExclusions):
	default:
		return "", fmt.Errorf("no frozen statement for a %s count excluding %v", toKind, excludeKinds)
	}
	shape := "many"
	if one {
		shape = "one"
	}
	path := dir + "/" + toKind + "-" + shape + ".sql"
	text, err := snapshot.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read frozen count statement %s: %w", path, err)
	}
	return strings.TrimSuffix(string(text), "\n"), nil
}

const (
	countHead = `select to_id, count(*)::int from (`
	countTail = `) edge (to_id) group by to_id`
)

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

const (
	mainCredential = `($3::jsonb)`
	provedAuthor   = `($3::jsonb -> 'author')`
)

func Main16d6d3e2Statement(t testing.TB) func(statement, toKind string, excludeKinds []string, one bool) string {
	return func(statement, toKind string, excludeKinds []string, one bool) string {
		atMain, err := frozenBacklinkCountSQL(main16d6d3e2BacklinkCount, "main-16d6d3e2-backlink-count", toKind, excludeKinds, one)
		if err != nil {
			t.Errorf("main 16d6d3e2: %v; the count's own statement is sent", err)
			return statement
		}
		if !strings.Contains(atMain, mainCredential) {
			t.Errorf("main's statement at 16d6d3e2 for a %s count excluding %v reads no %s to rewrite to %s; the count's own is sent",
				toKind, excludeKinds, mainCredential, provedAuthor)
			return statement
		}
		return strings.ReplaceAll(atMain, mainCredential, provedAuthor)
	}
}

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
