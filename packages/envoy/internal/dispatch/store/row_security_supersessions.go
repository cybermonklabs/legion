package store

import "strings"

const supersessionKeysDDL = `-- A later result quotes the measurement of the earlier one that it replaces, so a reader of the row needs the projects of
-- both results.
set local lock_timeout = '500ms';
alter table public.check_result_supersessions add column project_key text, add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.check_result_supersessions to dispatch_reader;
  end if;
end
$$;
`

// RowSecuritySupersessionsSQL gives check_result_supersessions its keys and has a changed result pass its own on to them.
// The stages before it know the table without its columns: a propagation of theirs that wrote it would refuse every
// change of a result's keys. The policies come after it.
func RowSecuritySupersessionsSQL() (string, error) {
	classes := contentFinalRegistry()
	markOnePlan(classes, true)
	stamp, err := classes.stampSQL("check_result_supersessions")
	if err != nil {
		return "", err
	}
	propagation, err := classes.resultPropagationSQL()
	if err != nil {
		return "", err
	}
	return supersessionKeysDDL + stamp + propagation, nil
}

// RowSecuritySupersessionsDownSQL restores the preceding propagation before it drops the columns that the other writes.
func RowSecuritySupersessionsDownSQL() (string, error) {
	classes := contentFinalRegistry()
	delete(classes, "check_result_supersessions")
	propagation, err := classes.resultPropagationSQL()
	if err != nil {
		return "", err
	}
	return "set local lock_timeout = '500ms';\n" + propagation + dropStampSQL("check_result_supersessions") +
		"alter table public.check_result_supersessions drop column project_key, drop column target_project_keys, drop column target_owner_required, drop column target_parties, drop column copied_project_keys, drop column copied_owner_required, drop column copied_parties;\n", nil
}

func (l RowSecurityList) resultPropagationSQL() (string, error) {
	propagation, err := l.propagateSQL("check_results", activePropagationTables(l))
	if err != nil {
		return "", err
	}
	function, _, _ := strings.Cut(propagation, "\ncreate or replace trigger ")
	return function + "\n", nil
}

func dropStampSQL(name string) string {
	return "drop trigger zz_row_security_stamp on public." + name + ";\ndrop trigger zz_row_security_stamp_unfilled on public." + name +
		";\ndrop function public." + name + "_row_security_stamp();\n"
}
