create table public.comment_anchor_artifacts (
  comment_id uuid primary key references public.comments (id) on delete cascade,
  issue_key text not null,
  artifact_id text not null,
  created_at timestamptz not null
);

create index comment_anchor_artifacts_issue_artifact_created
  on public.comment_anchor_artifacts (issue_key, artifact_id, created_at, comment_id);

create function public.comment_anchor_artifacts_keep() returns trigger language plpgsql as $$
begin
  if new.issue_key is null or new.anchor->>'artifact_id' is null then
    delete from public.comment_anchor_artifacts where comment_id = new.id;
    return null;
  end if;
  insert into public.comment_anchor_artifacts as kept (comment_id, issue_key, artifact_id, created_at)
    values (new.id, new.issue_key, new.anchor->>'artifact_id', new.created_at)
    on conflict (comment_id) do update
      set issue_key = excluded.issue_key, artifact_id = excluded.artifact_id, created_at = excluded.created_at
      where (kept.issue_key, kept.artifact_id, kept.created_at)
            is distinct from (excluded.issue_key, excluded.artifact_id, excluded.created_at);
  return null;
end;
$$;

create trigger comment_anchor_artifacts_inserted after insert on public.comments
  for each row when (new.issue_key is not null and new.anchor->>'artifact_id' is not null)
  execute function public.comment_anchor_artifacts_keep();

create trigger comment_anchor_artifacts_updated after update of issue_key, anchor, created_at on public.comments
  for each row when ((old.issue_key, old.anchor->>'artifact_id', old.created_at)
                     is distinct from (new.issue_key, new.anchor->>'artifact_id', new.created_at))
  execute function public.comment_anchor_artifacts_keep();
