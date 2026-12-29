-- Wake linked GitHub cards when a committed CI generation or pull request changes.
create function dispatch_notify_github_ci_head() returns trigger language plpgsql as $$
begin
    perform pg_notify('dispatch_github_head_changed', json_build_object(
        'repo', lower(new.repo), 'head', new.head_sha)::text);
    return null;
end $$;

create trigger github_ci_head_changed after insert or update on ci_head_evidence
for each row when (new.repo not like 'id:%' and new.head_sha <> '')
execute function dispatch_notify_github_ci_head();

create function dispatch_notify_github_pull_head() returns trigger language plpgsql as $$
begin
    perform pg_notify('dispatch_github_head_changed', json_build_object(
        'repo', lower(new.repo), 'head', new.head_sha, 'number', new.number)::text);
    return null;
end $$;

create trigger github_pull_head_inserted after insert on pull_request_heads
for each row when (new.head_sha <> '')
execute function dispatch_notify_github_pull_head();

create trigger github_pull_head_changed after update on pull_request_heads
for each row when (new.head_sha <> '' and
    (new.head_sha is distinct from old.head_sha or new.state is distinct from old.state))
execute function dispatch_notify_github_pull_head();
