-- 20261224174500_check_results_request_attempt_ran.up.sql
--
-- A check result records the request its attempt answered (request_id: step/<Legion step record
-- id> or delivery/<delivery id>, as the recording request named it), the attempt Dispatch numbered
-- it under that request and check (attempt_id: <request_id>/<check issue>/<check block id>/<n>),
-- and whether the check ran (ran: false for an attempt that did not run, whose verdict is fail;
-- null where the request did not say). A result that names no request stores '' in both ids, as
-- every row stored before this migration reads.
--
-- Additive: the release before writes none of the three, and each default is what it would write.
-- The checks are not valid, so they scan no stored row and refuse every row written after them.
alter table check_results
    add column request_id text not null default '',
    add column attempt_id text not null default '',
    add column ran boolean,
    add constraint check_results_request_id_check
        check (request_id = '' or request_id ~ '^(step|delivery)/[A-Za-z0-9._:-]{1,128}$') not valid,
    add constraint check_results_attempt_id_check
        check ((request_id = '') = (attempt_id = '')) not valid,
    add constraint check_results_ran_check
        check (ran is distinct from false or verdict = 'fail') not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (attempt_id, ran, request_id) on check_results to dispatch_reader;
  end if;
end
$$;
