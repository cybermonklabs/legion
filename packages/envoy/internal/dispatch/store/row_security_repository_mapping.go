package store

var repositoryMappingMigrationRegistry RowSecurityList

const repositoryMappingRowSecurity = "20261226065702_retained_repository_mapping_row_security"

// RowSecurityRepositoryMappingSQL installs the retained mapping's own stored-project policy without authorizing repository descendants.
func RowSecurityRepositoryMappingSQL(installed RowSecurityList) (string, error) {
	classes := beforeSessionTuples(installed)
	mapping := classes["repo_projects"]
	mapping.Unkeyed, mapping.Activated = false, true
	classes["repo_projects"] = mapping
	rendered, err := RowSecuritySQL(classes, []string{"repo_projects"})
	if err == nil {
		rendered, err = leftToContentStages(repositoryMappingRowSecurity, rendered)
	}
	if err != nil {
		return "", err
	}
	return "-- Retained repository mappings use their own stored project without authorizing repository descendants.\n" + rendered, nil
}
