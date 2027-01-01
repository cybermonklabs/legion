package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const offeredProjectKeyMigration = "20270101022508_offered_comment_project_keys"

const offeredProjectKeyUp = `-- 20270101022508_offered_comment_project_keys.up.sql: Check offered keys on comment blocks and their recorded text.
`

const offeredProjectKeyDown = `-- 20270101022508_offered_comment_project_keys.down.sql: Restore the unconditional insert stamps.
`

func beforeOfferedProjectKeys(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	for name, table := range classes {
		if table.OffersProjectKey {
			table.OffersProjectKey = false
			classes[name] = table
		}
	}
	return classes
}

func (c *stampSourceCache) offeredProjectKeySQL(columns []string, guardParent bool) (string, error) {
	name, table := c.name, c.classes[c.name]
	source, ok := c.projectStampSource(guardParent)
	child := strings.TrimSuffix(strings.TrimPrefix(source.Join, "(p.id = t."), ")")
	if !ok || !slices.Contains(columns, child) || source.facts[0].predicate != "" {
		return "", fmt.Errorf("row security: an offered project key on %s requires one parent by id", name)
	}
	project, key := source.facts[0].expression, table.KeyColumn()
	missing := ""
	if source.Required != "" && c.classes.gives(source.RowSecurityParent) {
		missing = "(" + source.Required + ") and p.id is null"
	}
	expected := stampProjectValue("p.project_key", missing)
	previous := stampProjectValue(project, missing)
	return fmt.Sprintf(`create or replace function public.%[1]s_row_security_check_parents(parent_ids uuid[])
returns table (id uuid, project_key text)
language plpgsql volatile as $$
begin
  perform p.id from public.%[2]s p where p.id = any(parent_ids) order by p.id for key share;
  return query select p.id, (%[3]s)::text from public.%[2]s p where p.id = any(parent_ids);
end
$$;
revoke all on function public.%[1]s_row_security_check_parents(uuid[]) from public;
create or replace function public.%[1]s_row_security_check_insert() returns trigger
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  rejected record;
begin
  select t.%[4]s, t.%[5]s into rejected
  from offered_rows t
  left join public.%[1]s_row_security_check_parents(array(select distinct r.%[4]s from offered_rows r)) p on %[6]s
  where t.%[5]s is distinct from %[7]s
  limit 1;
  if found then
    if exists (
      select from (select rejected.%[4]s) t(%[4]s)
      left join public.%[2]s p on %[6]s
      where rejected.%[5]s is not distinct from %[8]s
    ) then
      raise sqlstate '40001' using message = 'offered project key does not match', constraint = 'dispatch_offered_project_key';
    end if;
    raise sqlstate '23514' using message = 'offered project key does not match', constraint = 'dispatch_offered_project_key';
  end if;
  return null;
end
$$;
revoke all on function public.%[1]s_row_security_check_insert() from public;
%[9]screate or replace trigger zz_row_security_stamp_insert before insert on public.%[1]s for each row when (new.%[5]s is null) execute function public.%[1]s_row_security_stamp();
create or replace trigger zz_row_security_check_insert after insert on public.%[1]s referencing new table as offered_rows for each statement execute function public.%[1]s_row_security_check_insert();
`, name, source.Table, project, child, key, source.Join, expected, previous, stampTriggerSQL(name, "update", columns)), nil
}

// RowSecurityOfferedProjectKeysSQL installs both parts of the offered-key check.
func RowSecurityOfferedProjectKeysSQL() (string, error) {
	var sql strings.Builder
	sql.WriteString(offeredProjectKeyUp)
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if !RowSecurityClasses[name].OffersProjectKey {
			continue
		}
		stamp, err := RowSecurityClasses.stampSQL(name)
		if err != nil {
			return "", err
		}
		sql.WriteString(stamp)
	}
	return triggersAtOnce(sql.String()), nil
}

// RowSecurityOfferedProjectKeysDownSQL restores the unconditional insert stamps.
func RowSecurityOfferedProjectKeysDownSQL() (string, error) {
	var sql strings.Builder
	var tables []string
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if RowSecurityClasses[name].OffersProjectKey {
			tables = append(tables, name)
		}
	}
	sql.WriteString(offeredProjectKeyDown)
	sql.WriteString(lockAtOnce("access exclusive", tables))
	before := beforeOfferedProjectKeys(RowSecurityClasses)
	for _, name := range tables {
		stamp, err := before.stampSQL(name)
		if err != nil {
			return "", err
		}
		sql.WriteString(stamp)
		fmt.Fprintf(&sql, `drop trigger zz_row_security_stamp_insert on public.%[1]s;
drop trigger zz_row_security_check_insert on public.%[1]s;
drop function public.%[1]s_row_security_check_insert();
drop function public.%[1]s_row_security_check_parents(uuid[]);
`, name)
	}
	sql.WriteString("delete from public.schema_migrations where version = 20270101022508;\n")
	return sql.String(), nil
}
