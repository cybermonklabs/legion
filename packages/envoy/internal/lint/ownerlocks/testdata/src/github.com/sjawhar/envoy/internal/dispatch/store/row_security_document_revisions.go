package store

import "strings"

const retainedArtifactQuestionRevisionsSQL = `create or replace function public.artifacts_question_revisions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    perform question_owner_bump(new.issue_key, null);
    return null;
  end if;
  if tg_op = 'DELETE' then
    insert into public.question_document_removals (artifact_id) values (old.id) on conflict (artifact_id) do nothing;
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

func documentRevisionBumpSQL(source string) string {
	source = strings.Replace(source, "  -- bump:probe", "  perform 1 from public.artifacts source where source.id = $1 for key share;\n  -- bump:probe", 1)
	source = strings.Replace(source, "    -- bump:issue-probe", "    perform 1 from public.issues source where source.key = $1 for key share;\n    if not found then\n      raise exception 'the named parent of question_owner_revisions is missing' using errcode = 'foreign_key_violation';\n    end if;\n    -- bump:issue-probe", 1)
	source = strings.Replace(source, "    -- bump:artifact-probe", "    perform 1 from public.artifacts source where source.id = $2 for key share;\n    -- bump:artifact-probe", 1)
	source = strings.Replace(source, "    -- bump:issue-probe", "    perform 1 from public.issues source where source.key = $1 for key share;\n    if not found then\n      raise exception 'the named parent of question_owner_revisions is missing' using errcode = 'FOREIGN_KEY_VIOLATION';\n    end if;\n    -- bump:issue-probe", 1) // want `^ownerlocks: the statement in documentRevisionBumpSQL takes a row lock on`
	source = strings.Replace(source, "  -- bump:probe", "  perform 1 from public.artifacts source where source.id = $9 for key share;\n  -- bump:probe", 1)                                                                                                                                                                               // want `^ownerlocks: the statement in documentRevisionBumpSQL takes a row lock on`
	source = strings.Replace(source, "  -- bump:probe", "  perform 1 from public.artifacts source where source.id = $1 for share;\n  -- bump:probe", 1)                                                                                                                                                                                   // want `^ownerlocks: the statement in documentRevisionBumpSQL takes a row lock on`
	source = strings.Replace(source, "  -- bump:probe", "  perform 1 from public.artifacts source where source.id = $1 for update;\n  -- bump:probe", 1)                                                                                                                                                                                  // want `^ownerlocks: the statement in documentRevisionBumpSQL locks a row of`
	source = strings.Replace(source, "  -- bump:probe", "  perform 1 from public.artifacts source where source.id = $1 for key share;\n  -- bump:probe\nperform 1 from public.projects where key = $2 for key share;", 1)                                                                                                                 // want `^ownerlocks: the statement in documentRevisionBumpSQL takes a row lock on`
	source = strings.Replace(source, "  -- bump:probe", "   perform 1 from public.artifacts source where source.id = $1 for key share;\n  -- bump:probe", 1)                                                                                                                                                                              // want `^ownerlocks: the statement in documentRevisionBumpSQL takes a row lock on`
	return source
}

func documentRevisionMaintenanceSQL(indent, artifact string) string {
	call := "perform question_owner_bump(old.issue_key, " + artifact + ");"
	guarded := indent + "if tg_op <> 'DELETE' or old.issue_key is null then\n" +
		indent + "  " + call + "\n" +
		indent + "else\n" +
		indent + "  perform 1 from public.issues source where source.key = old.issue_key for key share;\n" +
		indent + "  if found then\n" +
		indent + "    " + call + "\n" +
		indent + "  end if;\n" +
		indent + "end if;"
	return guarded
}

func RowSecurityDocumentRevisionsSQL() string {
	var sql strings.Builder
	sql.WriteString(retainedArtifactQuestionRevisionsSQL)
	return sql.String()
}

func unlistedParentProbe(query func(string, ...any)) {
	query("  perform 1 from public.artifacts source where source.id = $1 for key share;\n  -- bump:probe") // want `^ownerlocks: the statement in unlistedParentProbe takes a row lock on`
}

const unlistedRetainedArtifactProbe = retainedArtifactQuestionRevisionsSQL // want `^ownerlocks: the statement in unlistedRetainedArtifactProbe takes a row lock on`
