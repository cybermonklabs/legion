package specgraph

import (
	"maps"
	"slices"
)

type Change struct {
	ID   string
	What []string
}

func Changes(base, head Tree) []Change {
	before, after := statementsByID(base), statementsByID(head)
	beforeChecks, afterChecks := checkDigests(base), checkDigests(head)
	ids := maps.Clone(before)
	maps.Copy(ids, after)
	var changes []Change
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		b, inBase := before[id]
		h, inHead := after[id]
		var what []string
		switch {
		case !inBase:
			what = []string{"added"}
		case !inHead:
			what = []string{"removed"}
		default:
			if b.Text != h.Text {
				what = append(what, "text")
			}
			if b.Parent != h.Parent {
				what = append(what, "parent")
			}
			if b.Kind != h.Kind || recordList(b.Serves) != recordList(h.Serves) || recordList(b.About) != recordList(h.About) {
				what = append(what, "relations")
			}
			if !slices.Equal(beforeChecks[id], afterChecks[id]) {
				what = append(what, "checks")
			}
		}
		if len(what) > 0 {
			changes = append(changes, Change{ID: id, What: what})
		}
	}
	return changes
}

func statementsByID(t Tree) map[string]Statement {
	byID := make(map[string]Statement, len(t.Statements))
	for _, s := range t.Statements {
		if _, held := byID[s.ID]; !held {
			byID[s.ID] = s
		}
	}
	return byID
}

func checkDigests(t Tree) map[string][]string {
	byStatement := map[string][]string{}
	for _, c := range t.Checks {
		byStatement[c.Serves] = append(byStatement[c.Serves], c.Digest())
	}
	for _, list := range byStatement {
		slices.Sort(list)
	}
	return byStatement
}
