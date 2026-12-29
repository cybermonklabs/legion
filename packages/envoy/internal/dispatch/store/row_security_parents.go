package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var itemTables = []string{"artifact_versions", "artifacts", "asks", "comments", "definitions", "events", "graph_nodes", "issues", "messages"}

// refuseUnstatedSource names each fault of an entry that leaves open where a row's protection comes from: it names no
// parent, no owner and nobody who places the row, it would give a copy of an item that is not found to an owner, or a
// parent can hold second projects that the row does not take. A full member reads every row that has no project,
// whoever owns it, so a copy or a link that lost its item takes a marker instead.
func (l RowSecurityList) refuseUnstatedSource(name string) error {
	table := l[name]
	if !table.Keyed() || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 {
		return nil
	}
	var faults []error
	if len(table.Parents) == 0 && table.Owner == "" && table.Placed == "" {
		faults = append(faults, fmt.Errorf("row security: %s names no parent and no owner: say in Placed who gives a row its project", name))
	}
	if table.Unfound == "" && len(table.ownMarkers()) == 0 && (table.Owner != "" || table.Writer) {
		for _, parent := range table.Parents {
			if slices.Contains(itemTables, parent.Table) && parent.Required == "" {
				faults = append(faults, fmt.Errorf("row security: a row of %s that names a row of %s and does not find it falls to its owner: "+
					"set NobodyWhen for a copy of words or EveryProjectWhen for a link, or say in Unfound why it cannot miss it or may keep its owner", name, parent.Table))
			}
		}
	}
	if table.HomeOnly != "" {
		return errors.Join(faults...)
	}
	for _, edge := range table.edges() {
		if edge.Second || !l[edge.Table].HasTargets() || table.takesSecondOf(edge) {
			continue
		}
		faults = append(faults, fmt.Errorf("row security: a row of %s can have second projects, and %s takes only its home project where %s: "+
			"add secondProjectOf(the same edge) to its Targets, or say in HomeOnly why it needs none", edge.Table, name, edge.On))
	}
	return errors.Join(faults...)
}

func (t RowSecurityTable) takesSecondOf(edge RowSecurityParent) bool {
	for _, second := range t.Targets {
		if second.Second && second.Copy == edge.Copy && second.Table == edge.Table && strings.Contains(edge.On, second.On) {
			return true
		}
	}
	return false
}
