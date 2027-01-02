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
	components, coverage, suggestions := classes["components"], classes["search_coverage_issues"], classes["write_suggestions"]
	components.FixedKeys, components.StoredAgain, suggestions.OneArtifactSearch = "", false, true
	for index := range coverage.Parents {
		coverage.Parents[index].Late = true
	}
	classes["components"], classes["search_coverage_issues"], classes["write_suggestions"] = components, coverage, suggestions
	return classes
}
