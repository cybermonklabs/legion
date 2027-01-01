//go:build testhooks

package store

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
