//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestEveryTableStatesWhereItsProtectionComesFrom(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if err := RowSecurityClasses.refuseUnstatedSource(name); err != nil {
			t.Error(err)
		}
	}
}

func TestTheRegistryRefusesATableWithoutAStatedSource(t *testing.T) {
	t.Parallel()
	source := rowOf("messages", "p.id = t.message_id")
	quoted := RowSecurityTable{Class: RowSecurityLink, Owner: deploymentOwned, Targets: from{source}, EachTarget: true}
	for _, row := range []struct {
		name, refusal string
		copy          RowSecurityTable
	}{
		{"no parent, no owner and no word", "names no parent and no owner", RowSecurityTable{Class: RowSecurityProject}},
		{"no parent, with the reason", "", RowSecurityTable{Class: RowSecurityProject, Placed: "its writer"}},
		{"a parent's home project alone", "takes only its home project", RowSecurityTable{Class: RowSecurityProject, Parents: from{source}}},
		{"a target's home project alone", "takes only its home project", quoted},
		{"the second projects of another edge", "takes only its home project", RowSecurityTable{Class: RowSecurityLink, Parents: from{source},
			Targets: from{secondProjectOf(rowOf("messages", "p.id = t.reply_id"))}, EachTarget: true}},
		{"the second projects of the same edge", "", RowSecurityTable{Class: RowSecurityLink, Parents: from{source},
			Targets: secondProjectsOf(from{source}), EachTarget: true}},
		{"only a copy of the second projects", "takes only its home project", RowSecurityTable{Class: RowSecurityLink, Parents: from{source},
			Targets: copiedRowsOf(secondProjectsOf(from{source})), EachTarget: true}},
		{"a copy of the second projects of a copied edge", "", RowSecurityTable{Class: RowSecurityLink, Parents: copiedRowsOf(from{source}),
			Targets: copiedRowsOf(secondProjectsOf(from{source})), EachTarget: true}},
		{"a home project alone, with the reason", "", RowSecurityTable{Class: RowSecurityProject, Parents: from{source}, HomeOnly: "it copies nothing"}},
		{"an item that is not found, with an owner", "falls to its owner", RowSecurityTable{Class: RowSecurityOwned, Owner: deploymentOwned, Parents: from{rowOf("issues", "p.key = t.issue_key")}}},
		{"an item that is not found, with a writer", "falls to its owner", RowSecurityTable{Class: RowSecurityOwned, Writer: true, Parents: from{rowOf("issues", "p.key = t.issue_key")}}},
		{"an item that is not found, with the reason", "", RowSecurityTable{Class: RowSecurityOwned, Owner: deploymentOwned, Unfound: "it cannot miss it", Parents: from{rowOf("issues", "p.key = t.issue_key")}}},
		{"an item that is not found, with the marker", "", RowSecurityTable{Class: RowSecurityLink, Owner: deploymentOwned, EachTarget: true, EveryProjectWhen: "true", Parents: from{rowOf("issues", "p.key = t.issue_key")}}},
		{"an item that the stamp demands", "", RowSecurityTable{Class: RowSecurityOwned, Owner: deploymentOwned, Parents: from{requiredRowOf("issues", "p.key = t.issue_key", "true")}}},
		{"a parent without second projects", "", RowSecurityTable{Class: RowSecurityProject, Parents: from{rowOf("issues", "p.key = t.issue_key")}}},
	} {
		classes := RowSecurityList{
			"issues":   {Class: RowSecurityProject, Placed: "itself"},
			"messages": {Class: RowSecurityLink, Owner: deploymentOwned, Targets: secondProjectsOf(from{rowOf("messages", "p.id = t.in_reply_to")}), EachTarget: true},
			"copy":     row.copy,
		}
		err := classes.refuseUnstatedSource("copy")
		if (err != nil) != (row.refusal != "") || err != nil && !strings.Contains(err.Error(), row.refusal) {
			t.Errorf("%s: %v, want the refusal %q", row.name, err, row.refusal)
		}
	}
}

func TestTheRegistryNamesEachFaultOfATable(t *testing.T) {
	t.Parallel()
	err := RowSecurityList{
		"issues":   {Class: RowSecurityProject, Placed: "itself"},
		"messages": {Class: RowSecurityLink, Owner: deploymentOwned, Targets: secondProjectsOf(from{rowOf("messages", "p.id = t.in_reply_to")}), EachTarget: true},
		"copy": {Class: RowSecurityLink, Owner: deploymentOwned, Parents: from{rowOf("issues", "p.key = t.issue_key")},
			Targets: from{rowOf("messages", "p.id = t.message_id"), rowOf("messages", "p.id = t.reply_id")}, EachTarget: true},
	}.refuseUnstatedSource("copy")
	for _, fault := range []string{"falls to its owner", "takes only its home project where p.id = t.message_id", "takes only its home project where p.id = t.reply_id"} {
		if err == nil || !strings.Contains(err.Error(), fault) {
			t.Errorf("the registry answers %v, want also %q", err, fault)
		}
	}
}
