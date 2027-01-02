-- A change of a row's keys alone tells nobody: no reader of the block types works from them.
set local lock_timeout = '500ms';
lock table public.graph_nodes, public.graph_tuples
in share row exclusive mode nowait;

create or replace trigger graph_nodes_block_schema_written after insert or update
    of kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties
    on public.graph_nodes for each row when (new.kind = any (array['supertag', 'attribute']))
    execute function public.block_schema_changed();

-- A reader of a question's document would take each new key of a link for an edit of the question. The comparison runs only
-- for a link of a copied question.
create or replace trigger graph_tuples_question_revisions_changed after update on public.graph_tuples
  for each row when (((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask'))
    and (to_jsonb(old) - '{project_key,owner,parties,target_project_keys,target_owner_required,target_parties,copied_project_keys,copied_owner_required,copied_parties}'::text[]) is distinct from
        (to_jsonb(new) - '{project_key,owner,parties,target_project_keys,target_owner_required,target_parties,copied_project_keys,copied_owner_required,copied_parties}'::text[]))
  execute function public.graph_tuples_question_revisions();
