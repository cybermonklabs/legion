//go:build testhooks

package store

import "strings"

const (
	foldedWordsTable          = "artifact_version_sections"
	foldedWordsTableMigration = "20270102040501_artifact_version_sections"
	foldedWordsKeysMigration  = "20270102040503_artifact_version_sections_keys"
)

func beforeFoldedWords(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	classes[foldedWordsTable] = RowSecurityTable{Class: RowSecurityOpen}
	return classes
}

const foldedWordsRowSecurityStart = "-- The stored project or owner of a section comes from its document.\n"

const foldedWordsKeyFillDone = `
-- Every row is stamped from the first insert, so there is no earlier row for the key fill.
insert into public.key_fills (table_name, started_at, done_at) values ('artifact_version_sections', now(), now());
`

func foldedWordsRowSecuritySQL() (string, error) {
	classes := RowSecurityList{foldedWordsTable: RowSecurityClasses[foldedWordsTable], "artifacts": RowSecurityClasses["artifacts"]}
	statements, err := rowSecuritySQL(classes, []string{foldedWordsTable}, foldedWordsTable)
	if err != nil {
		return "", err
	}
	stamp, err := contentNewestRegistry().stampSQL(foldedWordsTable)
	if err != nil {
		return "", err
	}
	policies, err := rowSecurityPolicySQL(classes, foldedWordsTable)
	if err != nil {
		return "", err
	}
	return statements.Columns[foldedWordsTable] + statements.Grants + stamp + policies, nil
}

func artifactsPropagationSQL(classes RowSecurityList) (string, error) {
	function, err := classes.propagateSQL("artifacts", activePropagationTables(classes))
	if err != nil {
		return "", err
	}
	function, _, _ = strings.Cut(function, "create or replace trigger ")
	return function, nil
}

// RowSecurityFoldedWordsKeysSQL renders the function of artifacts that also passes its keys on to the sections.
func RowSecurityFoldedWordsKeysSQL() (string, error) {
	const head = "-- " + foldedWordsKeysMigration + ".up.sql: a change of a document's keys also reaches its sections\n" +
		"-- (artifact_version_sections), which hold its words.\n" +
		"-- Replacing a function locks no table, and the trigger that calls it stands already.\n"
	function, err := artifactsPropagationSQL(contentNewestRegistry())
	return head + function, err
}

// RowSecurityFoldedWordsKeysDownSQL renders the function that the release before has.
func RowSecurityFoldedWordsKeysDownSQL() (string, error) {
	const head = "-- Restores the function of artifacts as 20270101183001_agreements_documents made it.\n"
	function, err := artifactsPropagationSQL(beforeFoldedWords(contentNewestRegistry()))
	return head + function + "delete from schema_migrations where version = 20270102040503;\n", err
}
