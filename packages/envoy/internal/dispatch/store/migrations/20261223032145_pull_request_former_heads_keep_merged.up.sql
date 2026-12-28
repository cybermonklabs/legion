-- Keep former heads on merge so a recorded pass can name one as its source.
-- A close without a merge still discards those heads.
create or replace function pull_request_former_heads_close() returns trigger language plpgsql as $$
begin
  if new.state = 'closed' then
    delete from pull_request_former_heads f
    where lower(f.repo) = any(check_states_repo_spellings(new.repo)) and f.number = new.number;
  end if;
  return null;
end $$;
