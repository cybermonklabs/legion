//go:build testhooks

package store

import "strings"

const (
	foldedWordsTable          = "artifact_version_sections"
	foldedWordsTableMigration = "20270102122501_artifact_version_sections"
	foldedWordsKeysMigration  = "20270102122503_artifact_version_sections_keys"
)

func beforeFoldedWords(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	classes[foldedWordsTable] = RowSecurityTable{Class: RowSecurityOpen}
	return classes
}

const foldedWordsRowSecurityStart = "-- The stored project or owner of a section comes from its document.\n"

const foldedWordsKeyFillDone = `
-- Every row is stamped from the first insert, so there is no earlier row for the key fill.
insert into public.key_fills (table_name, started_at, done_at) values ('artifact_version_sections', now(), now()) on conflict (table_name) do nothing;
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

// RowSecurityFoldedWordsKeysDownSQL renders the function that the release before has, behind a refusal while a section stands.
func RowSecurityFoldedWordsKeysDownSQL() (string, error) {
	const head = `-- Restores the function of artifacts as 20270102034500_kept_decisions_leave_the_key_fill made it. That one passes no keys on
-- to the sections, so a document that moves would leave its words with the keys of its old project, and this refuses while a section
-- stands. artifact_version_unfold gives the lists back, a section at a time.
do $$
begin
  if exists (select from public.artifact_version_sections) then
    raise 'the search words of old versions stand in sections, which would keep the keys of their old project when a document moves'
      using hint = 'Stop the fold (DISPATCH_VERSION_FOLD=off). Then run, until it gives no row: select artifact_version_unfold(artifact_id, section) from ((select distinct artifact_id, section from artifact_version_sections limit 10) union (select distinct artifact_id, section from (select v.artifact_id, (v.number - 1) / 20 * 20 + 1 as section from artifact_version_forms f join artifact_versions v on v.id = f.version_id where f.word_pieces is not null limit 200) lost)) held';
  end if;
end
$$;
`
	function, err := artifactsPropagationSQL(beforeFoldedWords(contentNewestRegistry()))
	return head + function + "delete from schema_migrations where version = 20270102122503;\n", err
}
