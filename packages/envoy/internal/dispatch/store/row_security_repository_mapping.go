package store

import (
	"fmt"
	"io/fs"
	"strings"
)

const mappingWait = "3s"

var repositoryMappingMigrationRegistry RowSecurityList

const repositoryMappingRowSecurity = "20261226065702_retained_repository_mapping_row_security"

// RowSecurityRepositoryMappingSQL installs the retained mapping's own stored-project policy without authorizing repository descendants.
func RowSecurityRepositoryMappingSQL(installed RowSecurityList) (string, error) {
	return rowSecurityRepositoryMappingSQL(migrationFiles, installed)
}

func rowSecurityRepositoryMappingSQL(files fs.FS, installed RowSecurityList) (string, error) {
	classes := beforeSessionTuples(installed)
	mapping := classes["repo_projects"]
	mapping.Unkeyed, mapping.Activated = false, true
	classes["repo_projects"] = mapping
	tables := []string{"repo_projects"}
	statements, err := rowSecuritySQL(classes, tables)
	if err != nil {
		return "", err
	}
	stamps, err := leftToContentStages(files, repositoryMappingRowSecurity, statements.Stamps)
	if err != nil {
		return "", err
	}
	if stamps, err = changedStamps(files, repositoryMappingRowSecurity, stamps); err != nil {
		return "", err
	}
	if strings.TrimSpace(stamps) != "" {
		return "", fmt.Errorf("row security: the retained mapping changes the functions %s, which belong in a migration of their own", stamps)
	}
	return "-- Retained repository mappings use their own stored project without authorizing repository descendants.\n" +
		classes.readsStopped(mappingWait, tables, statements.Policies["repo_projects"]) + statements.Grants, nil
}
