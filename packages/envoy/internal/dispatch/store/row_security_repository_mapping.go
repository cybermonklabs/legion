package store

const mappingWait = "3s"

var repositoryMappingMigrationRegistry RowSecurityList

const repositoryMappingRowSecurity = "20261226065702_retained_repository_mapping_row_security"

// RowSecurityRepositoryMappingSQL installs the retained mapping's own stored-project policy without authorizing repository descendants.
func RowSecurityRepositoryMappingSQL(installed RowSecurityList) (string, error) {
	classes := beforeSessionTuples(installed)
	mapping := classes["repo_projects"]
	mapping.Unkeyed, mapping.Activated = false, true
	classes["repo_projects"] = mapping
	tables := []string{"repo_projects"}
	statements, err := rowSecuritySQL(classes, tables)
	if err != nil {
		return "", err
	}
	return "-- Retained repository mappings use their own stored project without authorizing repository descendants.\n" +
		classes.readsStopped(mappingWait, tables, statements.Policies["repo_projects"]) + statements.Grants, nil
}
