package store

var repositoryMappingMigrationRegistry RowSecurityList

// RowSecurityRepositoryMappingSQL installs the retained mapping's own stored-project policy without authorizing repository descendants.
func RowSecurityRepositoryMappingSQL(installed RowSecurityList) (string, error) {
	classes := cloneRowSecurityClasses(installed)
	mapping := classes["repo_projects"]
	mapping.Unkeyed, mapping.Activated = false, true
	classes["repo_projects"] = mapping
	rendered, err := RowSecuritySQL(classes, []string{"repo_projects"})
	if err != nil {
		return "", err
	}
	return "-- Retained repository mappings use their own stored project without authorizing repository descendants.\n" + rendered, nil
}
