create or replace function public.meaning_vectors_owner_hidden() returns trigger
language plpgsql as $$
declare
  v_old text;
  v_new text;
  v_kind text;
  v_copies integer;
begin
  case tg_table_name
    when 'issues' then
      v_old := old.project_key;
      v_new := case when tg_op = 'UPDATE' then new.project_key end;
    when 'artifacts' then
      v_old := old.project_key;
      v_new := case when tg_op = 'UPDATE' and (old.kind <> 'doc' or new.kind = 'doc') then new.project_key end;
    when 'comments' then
      v_kind := 'comment_block';
      if old.deleted_at is null then
        v_old := coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                          (select a.project_key from public.artifacts a where a.id = old.artifact_id));
      end if;
      if tg_op = 'UPDATE' and new.deleted_at is null then
        v_new := coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                          (select a.project_key from public.artifacts a where a.id = new.artifact_id));
      end if;
    when 'messages' then
      v_kind := 'message_block';
      if old.deleted_at is null then
        v_old := (select i.project_key from public.issues i where i.key = old.issue_key);
      end if;
      if tg_op = 'UPDATE' and new.deleted_at is null then
        v_new := (select i.project_key from public.issues i where i.key = new.issue_key);
      end if;
    when 'asks' then
      v_kind := 'ask_part';
      v_old := coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                        (select a.project_key from public.artifacts a where a.id = coalesce(old.artifact_id, old.block_artifact_id)));
      if tg_op = 'UPDATE' then
        v_new := coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                          (select a.project_key from public.artifacts a where a.id = coalesce(new.artifact_id, new.block_artifact_id)));
      end if;
  end case;
  if v_old is not null and v_old is distinct from v_new then
    case tg_table_name
      when 'issues' then
        v_copies := public.meaning_vectors_hidden_copies(v_old, 'issue', array[old.key])
          + public.meaning_vectors_hidden_copies(v_old, 'comment_block',
              array(select c.id::text from public.comments c where c.issue_key = old.key))
          + public.meaning_vectors_hidden_copies(v_old, 'message_block',
              array(select m.id::text from public.messages m where m.issue_key = old.key))
          + public.meaning_vectors_hidden_copies(v_old, 'ask_part',
              array(select k.id::text from public.asks k where k.issue_key = old.key));
      when 'artifacts' then
        v_copies := public.meaning_vectors_hidden_copies(v_old, 'document_block', array[old.id::text]);
        if tg_op = 'DELETE' or old.project_key is distinct from new.project_key then
          v_copies := v_copies
            + public.meaning_vectors_hidden_copies(v_old, 'comment_block', array(
                select c.id::text from public.comments c left join public.issues i on i.key = c.issue_key
                 where c.artifact_id = old.id and i.project_key is null))
            + public.meaning_vectors_hidden_copies(v_old, 'ask_part', array(
                select k.id::text from public.asks k left join public.issues i on i.key = k.issue_key
                 where (k.artifact_id = old.id or (k.artifact_id is null and k.block_artifact_id = old.id))
                   and i.project_key is null));
        end if;
      else
        v_copies := public.meaning_vectors_hidden_copies(v_old, v_kind, array[old.id::text]);
    end case;
    perform public.meaning_vectors_mark_dirty(v_old, v_copies);
  elsif v_old is null and tg_op = 'DELETE' and v_kind is not null then
    -- The post's issue or document went first, so its project is no longer read: every partition
    -- that holds one of its copies is marked, with the copies it holds.
    perform public.meaning_vectors_mark_dirty(v.project_key, v.copies)
       from (select project_key, count(*)::integer as copies from public.meaning_vectors
              where kind = v_kind and owner_id = old.id::text group by project_key) v;
  end if;
  return null;
end;
$$;
