package store

import (
	"fmt"
	"strings"
)

var retainedDocumentRevisionTables = []string{
	"question_document_revisions",
	"question_version_revisions",
	"question_owner_revisions",
}

func documentRevisionRemovalSource() string {
	return "exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id)"
}

func documentRevisionSources(classes RowSecurityList) {
	for _, name := range retainedDocumentRevisionTables {
		table := classes[name]
		table.Parents = append([]RowSecurityParent(nil), table.Parents...)
		for index, parent := range table.Parents {
			if parent.Table == "artifacts" && parent.On == "p.id = t.artifact_id" {
				parent.Required = "t.artifact_id is not null and not (" + documentRevisionRemovalSource() + ")"
				table.Parents[index] = parent
			}
		}
		table.Owner = "case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and " + documentRevisionRemovalSource() + " then 'deployment' end"
		table.Unfound = "only the revisions of a removed document fall to the deployment, and they hold its id and no words"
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
