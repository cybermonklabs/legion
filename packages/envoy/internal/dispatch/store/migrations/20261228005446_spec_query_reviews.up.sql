create function public.bind_spec_query_review() returns trigger language plpgsql as $$
begin
    if tg_op = 'UPDATE' then
        if new.query_revision is distinct from old.query_revision then
            raise exception 'a review retains its specification revision';
        end if;
        return new;
    end if;
    select snapshot.digest into strict new.content_sha256
      from public.artifacts a join public.spec_query_snapshots snapshot on snapshot.issue_key = a.issue_key
     where a.id = new.artifact_id and a.is_primary and snapshot.revision = new.query_revision;
    new.content_sha256_source := 'insert';
    return new;
end $$;

create trigger artifact_reviews_query_sha256 before insert on public.artifact_reviews
    for each row when (new.query_revision is not null) execute function public.bind_spec_query_review();
create trigger artifact_reviews_keep_query_revision before update of query_revision on public.artifact_reviews
    for each row execute function public.bind_spec_query_review();
