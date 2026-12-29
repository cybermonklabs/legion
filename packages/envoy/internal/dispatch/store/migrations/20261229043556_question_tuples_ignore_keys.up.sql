-- 20261229043556_question_tuples_ignore_keys.up.sql - a change of a link's keys alone gives a question's document no new revision.
--
-- The keys follow the project of what the link names, and the fill writes them to every stored link. A reader of the document
-- would take each such write for an edit of the question. The comparison runs only for a link of a copied question.
set local lock_timeout = '3s';
create or replace trigger graph_tuples_question_revisions_changed after update on public.graph_tuples
  for each row when (((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask'))
    and (to_jsonb(old) - '{project_key,owner,parties,target_project_keys,target_owner_required,target_parties,copied_project_keys,copied_owner_required,copied_parties}'::text[]) is distinct from
        (to_jsonb(new) - '{project_key,owner,parties,target_project_keys,target_owner_required,target_parties,copied_project_keys,copied_owner_required,copied_parties}'::text[]))
  execute function public.graph_tuples_question_revisions();
