-- replaces: 20261206090015_pull_request_former_heads.up.sql sha256:ee44789980ac7ce4b7eee0a3712a0e5af23d06f1849633bb52cb23336b3dcd82
-- 20261206090015_pull_request_former_heads.up.sql
--
-- The former heads of each open pull request: each head a `synchronize` push of the pull
-- request's current open lifetime replaced, received from this release on. The settler computes
-- the states of an issue's checks at each of them as well as at the open heads.
--
--   pull_request_former_heads  one row per pull request and former head:
--     repo, number   the pull request, as the exact key its pull_request_heads row stores, which
--                    the row follows where that key changes (on update cascade) and goes with on a
--                    delete (on delete cascade), as pull_request_texts does
--                    (20261130131125_pull_request_texts).
--     head_sha       the head the push replaced, the push's `before`.
--     event_at       GitHub's updated_at of the push, null where the envelope carried none. A
--                    former head stands only while it is strictly after greatest(closed_at,
--                    opened_at) of the pull request (20261206090014_pull_request_heads_lifetime).
--     left_at        when Dispatch recorded the push, on its own clock.
--
-- pull_request_former_heads_spelled serves the reads of a pull request's former heads by each
-- spelling of its repository (check_states_repo_spellings): lower(repo) and number.
--
-- pull_request_former_heads_close deletes the former heads of a pull request, under every spelling
-- of its repository, when an update that names state leaves it closed or merged, in the same
-- transaction: a former head stands only while its pull request is open. The trigger runs after
-- the row is written and deletes no pull_request_heads row.
--
-- No trigger here writes a former head: the writer that records a push records its `before`
-- (delivery.UpsertPullRequestHead), and no former head is kept from before this release.
--
-- A new table and its index, a function and a trigger: nothing existing is read or rewritten,
-- and the release before this one neither reads nor writes the table, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). The foreign key and the trigger take
-- SHARE ROW EXCLUSIVE on pull_request_heads to the commit, so a write of a head row waits for that
-- moment while a read does not; the primary key (repo, number) the foreign key references exists.
create table pull_request_former_heads (
    repo text not null,
    -- number stays integer: it references pull_request_heads (repo, number), whose number is
    -- integer, and is passed to check_states_owe_pull_request(text, integer).
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head_sha text not null,
    event_at timestamptz,
    left_at timestamptz not null default now(),
    primary key (repo, number, head_sha),
    foreign key (repo, number) references pull_request_heads (repo, number) on update cascade on delete cascade
);

create index pull_request_former_heads_spelled on pull_request_former_heads (lower(repo), number);

create function pull_request_former_heads_close() returns trigger language plpgsql as $$
begin
  delete from pull_request_former_heads f
  where lower(f.repo) = any(check_states_repo_spellings(new.repo)) and f.number = new.number;
  return null;
end $$;

create trigger pull_request_former_heads_close after update of state on pull_request_heads
  for each row when (new.state <> 'open')
  execute function pull_request_former_heads_close();
