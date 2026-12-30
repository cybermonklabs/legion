-- Run only after all builds that use this gate have stopped.
lock table github_revocations_pending in access exclusive mode;
do $$
begin
    if exists (select from github_revocations_pending) then
        raise exception 'Apply all pending GitHub revocations before rolling back their read gate';
    end if;
end
$$;
drop table github_revocations_pending;
