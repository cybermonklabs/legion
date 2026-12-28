package store

import (
	"fmt"
	"strings"
)

// refuseUnstatedSource refuses an entry that leaves open where a row's protection comes from: one that names no parent,
// no owner and nobody who places the row, and one whose parent can hold second projects that the row does not take.
func (l RowSecurityList) refuseUnstatedSource(name string) error {
	table := l[name]
	if !table.Keyed() || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 {
		return nil
	}
	if len(table.Parents) == 0 && table.Owner == "" && table.Placed == "" {
		return fmt.Errorf("row security: %s names no parent and no owner: say in Placed who gives a row its project", name)
	}
	if table.HomeOnly != "" {
		return nil
	}
	for _, edge := range table.edges() {
		if edge.Second || !l[edge.Table].HasTargets() || table.takesSecondOf(edge) {
			continue
		}
		return fmt.Errorf("row security: a row of %s can have second projects, and %s takes only its home project where %s: "+
			"add secondProjectOf(the same edge) to its Targets, or say in HomeOnly why it needs none", edge.Table, name, edge.On)
	}
	return nil
}

func (t RowSecurityTable) takesSecondOf(edge RowSecurityParent) bool {
	for _, second := range t.Targets {
		if second.Second && second.Table == edge.Table && strings.Contains(edge.On, second.On) {
			return true
		}
	}
	return false
}
