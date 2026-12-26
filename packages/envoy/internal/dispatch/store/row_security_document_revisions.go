package store

import (
	"fmt"
	"maps"
	"strings"
)

var retainedDocumentRevisionTables = []string{
	"question_document_revisions",
	"question_version_revisions",
	"question_owner_revisions",
}

var retainedDocumentRevisionMaintenanceFunctions = []string{
	"asks_question_revisions",
	"comments_question_revisions",
	"messages_search_items_queue",
	"messages_question_revisions",
}

func documentRevisionRemovalSource() string {
	return "exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id)"
}

func documentRevisionSources(classes RowSecurityList, retained bool) {
	for _, name := range retainedDocumentRevisionTables {
		table := classes[name]
		table.Parents = append([]RowSecurityParent(nil), table.Parents...)
		table.Owner = ""
		for index, parent := range table.Parents {
			if parent.Table == "artifacts" && parent.On == "p.id = t.artifact_id" {
				parent.Required = "t.artifact_id is not null"
				if retained {
					parent.Required += " and not (" + documentRevisionRemovalSource() + ")"
				}
				table.Parents[index] = parent
			}
		}
		if retained {
			table.Owner = "case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and " + documentRevisionRemovalSource() + " then 'deployment' end"
		}
		classes[name] = table
	}
}

func documentRevisionSourceComplete(name string) string {
	document := "(exists (select from public.artifacts source where source.id = t.artifact_id and num_nonnulls(source.subject_project, source.owner) = 1) or (not exists (select from public.artifacts source where source.id = t.artifact_id) and " + documentRevisionRemovalSource() + "))"
	if name == "question_owner_revisions" {
		return "((t.issue_key is not null and exists (select from public.issues source where source.key = t.issue_key and source.project_key is not null)) or (t.issue_key is null and " + document + "))"
	}
	return document
}

const retainedDocumentRevisionsHeader = "-- Actual artifact deletion records the source of deployment-owned document revisions.\n"

const retainedDocumentRevisionsProofSQL = `set local lock_timeout = '500ms';

create table public.question_document_removals (
  artifact_id uuid primary key,
  removed_xid xid8 not null default pg_current_xact_id()
);
do $$
begin
  if exists (select from pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, removed_xid) on public.question_document_removals to dispatch_reader;
  end if;
end $$;
revoke all on public.question_document_removals from public, dispatch_app;
grant select on public.question_document_removals to dispatch_app;
alter table public.question_document_removals enable row level security;
create policy dispatch_row_security on public.question_document_removals to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.question_document_removals using (not (select public.dispatch_request_role()));

create function public.question_document_removal_proof() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_level = 'STATEMENT' then
    if tg_when = 'BEFORE' then
      set constraints public.artifacts_question_document_removal_proof deferred;
    else
      set constraints public.artifacts_question_document_removal_proof immediate;
    end if;
  else
    insert into public.question_document_removals (artifact_id) values (old.id) on conflict (artifact_id) do nothing;
  end if;
  return null;
end $$;
revoke all on function public.question_document_removal_proof() from public;
create trigger artifacts_question_document_removal_begin before delete on public.artifacts
  for each statement execute function public.question_document_removal_proof();
create constraint trigger artifacts_question_document_removal_proof after delete on public.artifacts
  deferrable initially immediate for each row execute function public.question_document_removal_proof();
create trigger artifacts_question_document_removal_finish after delete on public.artifacts
  for each statement execute function public.question_document_removal_proof();

`

const retainedArtifactQuestionRevisionsSQL = `create or replace function public.artifacts_question_revisions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    perform question_owner_bump(new.issue_key, null);
    return null;
  end if;
  if tg_op = 'DELETE' then
    set constraints public.artifacts_question_document_removal_proof immediate;
    update public.question_document_revisions set project_key = project_key where artifact_id = old.id;
    update public.question_version_revisions set project_key = project_key where artifact_id = old.id;
    update public.question_owner_revisions set project_key = project_key where artifact_id = old.id;
  end if;
  perform question_document_bump(old.id);
  if tg_op = 'DELETE' then
    if old.is_primary then
      perform 1 from public.issues source where source.key = old.issue_key for key share;
      if found then
        perform question_owner_bump(old.issue_key, null);
      end if;
    end if;
    return null;
  end if;
  perform question_document_bump(new.id);
  if old.is_primary is distinct from new.is_primary or old.issue_key is distinct from new.issue_key then
    if old.is_primary then
      perform question_owner_bump(old.issue_key, null);
    end if;
    if new.is_primary then
      perform question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;
revoke all on function public.artifacts_question_revisions() from public;
`

const legacyMessageQuestionRevisionsSQL = `create or replace function messages_question_revisions() returns trigger language plpgsql as $$
begin
  perform question_owner_bump(old.issue_key, null);
  if tg_op = 'UPDATE' then
    perform question_owner_bump(new.issue_key, null);
  end if;
  return null;
end $$;
`

func restoredFunctionSQL(source string) string {
	return "do $restore$\nbegin\n  execute $function$" + strings.TrimSpace(source) + "$function$;\nend $restore$;\n"
}

func documentRevisionOriginalFunction(name string) (string, error) {
	if name == "messages_question_revisions" {
		return legacyMessageQuestionRevisionsSQL, nil
	}
	source, err := migrationFiles.ReadFile("migrations/20261203165018_question_map_revisions.up.sql")
	if err != nil {
		return "", err
	}
	declaration := "create function " + name + "("
	start := strings.Index(string(source), declaration)
	if start < 0 {
		declaration = "create or replace function " + name + "("
		start = strings.Index(string(source), declaration)
	}
	if start < 0 {
		return "", fmt.Errorf("document revisions: original function %s is absent", name)
	}
	body := string(source[start:])
	end := strings.Index(body, "\nend $$;")
	if end < 0 {
		return "", fmt.Errorf("document revisions: original function %s is unterminated", name)
	}
	return strings.Replace(body[:end+len("\nend $$;")], "create function ", "create or replace function ", 1) + "\n", nil
}

func documentRevisionBumpSQL(name string, locking bool) (string, error) {
	source, err := documentRevisionOriginalFunction(name)
	if err != nil || !locking {
		return source, err
	}
	switch name {
	case "question_document_bump", "question_version_bump":
		source = strings.Replace(source, "  -- bump:probe", "  perform 1 from public.artifacts source where source.id = $1 for key share;\n  if not found then\n    set constraints public.artifacts_question_document_removal_proof immediate;\n  end if;\n  -- bump:probe", 1)
	case "question_owner_bump":
		source = strings.Replace(source, "    -- bump:issue-probe", "    perform 1 from public.issues source where source.key = $1 for key share;\n    if not found then\n      raise exception 'the named parent of question_owner_revisions is missing' using errcode = 'foreign_key_violation';\n    end if;\n    -- bump:issue-probe", 1)
		source = strings.Replace(source, "    -- bump:artifact-probe", "    perform 1 from public.artifacts source where source.id = $2 for key share;\n    if not found then\n      set constraints public.artifacts_question_document_removal_proof immediate;\n    end if;\n    -- bump:artifact-probe", 1)
	}
	return source, nil
}

func documentRevisionMaintenanceSQL(name string, retained bool) (string, error) {
	source, err := documentRevisionOriginalFunction(name)
	if err != nil {
		return "", err
	}
	if retained {
		indent, artifact := "    ", "old.artifact_id"
		if name == "comments_question_revisions" || name == "messages_question_revisions" {
			indent = "  "
		}
		if name == "messages_search_items_queue" || name == "messages_question_revisions" {
			artifact = "null"
		}
		call := "perform question_owner_bump(old.issue_key, " + artifact + ");"
		guarded := indent + "if tg_op <> 'DELETE' or old.issue_key is null then\n" +
			indent + "  " + call + "\n" +
			indent + "else\n" +
			indent + "  perform 1 from public.issues source where source.key = old.issue_key for key share;\n" +
			indent + "  if found then\n" +
			indent + "    " + call + "\n" +
			indent + "  end if;\n" +
			indent + "end if;"
		if !strings.Contains(source, indent+call) {
			return "", fmt.Errorf("document revisions: %s has no old-owner maintenance call", name)
		}
		source = strings.Replace(source, indent+call, guarded, 1)
	}
	if retained || name == "messages_search_items_queue" {
		source += fmt.Sprintf("alter function public.%s() security definer;\nalter function public.%s() set search_path = pg_catalog, public, pg_temp;\nrevoke all on function public.%s() from public;\n", name, name, name)
	} else {
		source += fmt.Sprintf("alter function public.%s() security invoker;\nalter function public.%s() reset all;\ngrant execute on function public.%s() to public;\n", name, name, name)
	}
	if name == "messages_question_revisions" {
		source = "do $legacy$\nbegin\n  if to_regprocedure('public.messages_question_revisions()') is not null then\n    execute $function$" + source + "$function$;\n  end if;\nend $legacy$;\n"
	}
	return source, nil
}

// RowSecurityDocumentRevisionsSQL renders actual-removal provenance and the three retained revision stampers.
func RowSecurityDocumentRevisionsSQL() (string, error) {
	classes := maps.Clone(RowSecurityClasses)
	documentRevisionSources(classes, true)
	var sql strings.Builder
	sql.WriteString(retainedDocumentRevisionsHeader)
	sql.WriteString(retainedDocumentRevisionsProofSQL)
	for _, name := range retainedDocumentRevisionTables {
		stamp, err := classes.stampSQL(name)
		if err != nil {
			return "", fmt.Errorf("retained document revisions: %w", err)
		}
		sql.WriteString(stamp)
	}
	for _, name := range []string{"question_document_bump", "question_version_bump", "question_owner_bump"} {
		bump, err := documentRevisionBumpSQL(name, true)
		if err != nil {
			return "", err
		}
		sql.WriteString(bump)
	}
	sql.WriteString(retainedArtifactQuestionRevisionsSQL)
	for _, name := range retainedDocumentRevisionMaintenanceFunctions {
		maintenance, err := documentRevisionMaintenanceSQL(name, true)
		if err != nil {
			return "", err
		}
		sql.WriteString(maintenance)
	}
	return sql.String(), nil
}

// RowSecurityDocumentRevisionsDownSQL renders the live-only stampers and removes actual-removal provenance.
func RowSecurityDocumentRevisionsDownSQL() (string, error) {
	classes := cloneRowSecurityClasses(contentMigrationRegistry)
	documentRevisionSources(classes, false)
	var sql strings.Builder
	sql.WriteString("drop trigger artifacts_question_document_removal_begin on public.artifacts;\ndrop trigger artifacts_question_document_removal_proof on public.artifacts;\ndrop trigger artifacts_question_document_removal_finish on public.artifacts;\ndrop function public.question_document_removal_proof();\n")
	original, err := documentRevisionOriginalFunction("artifacts_question_revisions")
	if err != nil {
		return "", err
	}
	sql.WriteString(original)
	sql.WriteString("alter function public.artifacts_question_revisions() security invoker;\nalter function public.artifacts_question_revisions() reset all;\ngrant execute on function public.artifacts_question_revisions() to public;\n")
	for _, name := range retainedDocumentRevisionMaintenanceFunctions {
		maintenance, err := documentRevisionMaintenanceSQL(name, false)
		if err != nil {
			return "", err
		}
		sql.WriteString(maintenance)
	}
	for _, name := range retainedDocumentRevisionTables {
		stamp, err := classes.stampSQL(name)
		if err != nil {
			return "", fmt.Errorf("live document revisions: %w", err)
		}
		sql.WriteString(stamp)
	}
	for _, name := range []string{"question_document_bump", "question_version_bump", "question_owner_bump"} {
		bump, err := documentRevisionBumpSQL(name, false)
		if err != nil {
			return "", err
		}
		sql.WriteString(restoredFunctionSQL(bump))
	}
	sql.WriteString("drop table public.question_document_removals;\n")
	return sql.String(), nil
}
