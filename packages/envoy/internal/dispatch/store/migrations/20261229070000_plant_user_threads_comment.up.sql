create or replace function public.user_threads_comment() returns trigger
    language plpgsql
    as $$
begin
  if new.author->>'kind' = 'session' then
    return null;
  end if;
  perform user_threads_record(
    coalesce(new.ask_id, new.reply_to, new.id),
    case when new.ask_id is not null then 'ask' else 'comment' end,
    new.author->>'kind', new.author->>'id', new.created_at, new.id, true,
    new.issue_key, new.artifact_id
  );
  return null;
end;
$$;
