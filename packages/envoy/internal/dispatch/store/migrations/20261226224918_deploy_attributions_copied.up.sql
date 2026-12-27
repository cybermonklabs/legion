-- The release before this one copies stored deploy attributions to delivery_pull_requests when it
-- starts, and this release does not. A database that skipped it would lose them once
-- pull_request_deploys is dropped, so this migration refuses that database and changes nothing.
do $$
declare
    uncopied bigint;
begin
    select count(*) into uncopied
    from public.delivery_pull_requests pr
    join public.pull_request_deploys a on a.repo = lower(pr.repo) and a.number = pr.number
    where (pr.deploy_id, pr.deploy_merge_sha, pr.deploy_attributed_at)
        is distinct from (a.deploy_id, a.merge_sha, a.attributed_at);
    if uncopied > 0 then
        raise exception 'the deploy attributions of % pull requests are not copied yet: start the Dispatch release before this one on this database, which copies them, then start this release again', uncopied
            using errcode = 'object_not_in_prerequisite_state';
    end if;
end
$$;
