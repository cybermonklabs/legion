//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"
)

func TestTheJoinedStageRefusesASourceThatGivesNoKeys(t *testing.T) {
	t.Parallel()
	if _, _, err := joinedStage(RowSecurityClasses); err != nil {
		t.Errorf("the registry as it stands: %v", err)
	}
	for _, cut := range []struct {
		name   string
		change func(RowSecurityList)
		want   []string
	}{
		{"a source whose keys come later", func(classes RowSecurityList) {
			nodes := classes["graph_nodes"]
			nodes.Unkeyed, nodes.Activated = true, false
			classes["graph_nodes"] = nodes
		}, []string{"graph_tuples from graph_nodes, which holds no keys", "write_suggestions from graph_nodes, which holds no keys"}},
		{"a target-only source whose keys come later", func(classes RowSecurityList) {
			items := classes["pull_request_items"]
			items.TargetOnly, items.Unkeyed, items.Activated = false, true, false
			classes["pull_request_items"] = items
		}, []string{"events from pull_request_items, which holds no keys"}},
		{"a source without a class", func(classes RowSecurityList) { delete(classes, "graph_nodes") }, []string{"graph_tuples from graph_nodes, which has no class"}},
	} {
		classes := cloneRowSecurityClasses(RowSecurityClasses)
		cut.change(classes)
		missing := classes.missingSources()
		for _, want := range cut.want {
			if !slices.Contains(missing, want) {
				t.Errorf("%s: the check names %q, want %q among them", cut.name, missing, want)
			}
		}
		if _, _, err := joinedStage(classes); err == nil || !strings.Contains(err.Error(), cut.want[0]) {
			t.Errorf("%s: the stage renders with %v, want an error that names %q", cut.name, err, cut.want[0])
		}
	}
}
