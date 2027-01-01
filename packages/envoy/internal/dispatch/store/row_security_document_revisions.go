//go:build testhooks

package store

import (
	"fmt"
	"strings"
)

const documentRemovalProofSQL = `create function public.question_document_removal_proof() returns trigger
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
      perform question_owner_bump(old.issue_key, null);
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

// RowSecurityDocumentRevisionsSQL renders the removal proof, the stamps of the three retained revision tables and the
// function that keeps an artifact's question revisions.
func RowSecurityDocumentRevisionsSQL() (string, error) {
	classes := contentFinalRegistry()
	documentRevisionSources(classes)
	var sql strings.Builder
	sql.WriteString(documentRemovalProofSQL)
	for _, name := range retainedDocumentRevisionTables {
		stamp, err := classes.stampSQL(name)
		if err != nil {
			return "", fmt.Errorf("retained document revisions: %w", err)
		}
		sql.WriteString(stamp)
	}
	sql.WriteString(retainedArtifactQuestionRevisionsSQL)
	return sql.String(), nil
}
