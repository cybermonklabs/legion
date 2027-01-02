package store

import (
	"maps"
	"slices"
	"testing"
)

var secondsOfItsOwn = map[string]string{
	"agent_sessions":          "they are the projects that the session has written to, which its own writer keeps and its policy does not read",
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	"pull_request_item_heads": "they are the projects of the issues that claim its pull request, and no table takes its project from it",
	"pull_request_items":      "they are the projects of the issues that claim the pull request, and no table takes its project from it",
=======
	"pull_request_item_heads": "no server fills them, and no table takes its project from it",
>>>>>>> 7d74987e09d8
}

// TestTheRegistryKnowsEveryTableThatStoresSecondProjects compares the registry with the columns of a migrated database.
// refuseUnstatedSource asks a row for the second projects of a parent only where the registry says that the parent has them.
func TestTheRegistryKnowsEveryTableThatStoresSecondProjects(t *testing.T) {
	t.Parallel()
	relations := readCatalogRelations(t, openTestStore(t))
	used := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(relations)) {
		relation, class := relations[name], RowSecurityClasses[name]
		if relation.View || relation.PartitionOf != "" || class.HasTargets() || class.Surface != "" && !class.Activated ||
			!slices.Contains(relation.Columns, "target_project_keys") && !slices.Contains(relation.Columns, "target_project_key") {
			continue
		}
		if secondsOfItsOwn[name] == "" {
			t.Errorf("%s stores second projects, and the registry gives them to no row that takes a project from it", name)
		}
		used[name] = true
	}
	for name := range secondsOfItsOwn {
		if !used[name] {
			t.Errorf("secondsOfItsOwn names %s, which needs no exception", name)
		}
	}
}
