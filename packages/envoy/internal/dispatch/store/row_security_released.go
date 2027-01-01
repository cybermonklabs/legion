//go:build testhooks

package store

// releasedRegistry is the registry as the migrations below joinedFunctions render it: no graph or delivery relation has a
// stamp, and no row takes the lock on a name that it holds. Go runs init functions in the order of the files' names, so
// the one below copies the registry before configureRepositoryItems changes it.
var releasedRegistry RowSecurityList

func init() { releasedRegistry = beforeRelationships(RowSecurityClasses) }

func beforeRelationships(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, table := range classes {
		for _, edges := range []from{table.Parents, table.Targets} {
			for index := range edges {
				if _, named := parentsNamedInText[edges[index].Table]; named {
					edges[index].Value = ""
				}
			}
		}
		classes[name] = table
	}
	components, coverage := classes["components"], classes["search_coverage_issues"]
	components.FixedKeys, components.StoredAgain = "", false
	for index := range coverage.Parents {
		coverage.Parents[index].Late = true
	}
	classes["components"], classes["search_coverage_issues"] = components, coverage
	return classes
}
