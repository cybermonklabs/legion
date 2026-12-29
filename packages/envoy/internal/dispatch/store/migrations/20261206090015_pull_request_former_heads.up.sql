-- replaces: 20261206090015_pull_request_former_heads.up.sql sha256:ee44789980ac7ce4b7eee0a3712a0e5af23d06f1849633bb52cb23336b3dcd82
-- replaces: 20261206090015_pull_request_former_heads.up.sql sha256:6f342aa382716057e6324253079b2d18607d8ef250329c35c89884cdada18631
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
