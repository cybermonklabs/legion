-- charged_session is the session a keyed request names, in ?session= or in its body or form's
-- actor, and the last run to commit a write or store its answer was charged its database time to
-- (accesslog.ActingSession): the session
-- a personal or service-account token, or the shared token, acts for, or the one a broker token
-- proved, where the request names it as well. The keyed layer stores it with the key in the run's
-- own transaction as it commits a write (api/request_keys.go, markRequestKeyCommitted) and again
-- with the run's answer (settleRequestKey). When a token that proves no session repeats the
-- request, and the keyed layer has matched the repeat's content, the key's answer is charged to it
-- (accesslog.NoteActingSession), whatever route it took:
-- a stored success or refusal, the success rebuilt where the run's process ended before it stored
-- its answer, KEY_COMMITTED where that answer is lost, or KEY_IN_FLIGHT where the run committed and
-- has not stored its answer. It is null before the run's first commit, where the request named no
-- session that its run accepted, and on every key a release before this one stored; such a key's
-- repeat is charged to its own caller: its credential or, on a definition's recovered replay, which
-- resolves its caller again, the session that repeat's ?session= names.
--
-- A plain nullable add with no default is a catalog change that rewrites no row, so it holds
-- request_keys ACCESS EXCLUSIVE for milliseconds. The release before this one neither reads nor
-- writes the column, so the two roll side by side (docs/site/src/content/docs/dispatch/server/
-- processes.md, "Two builds at once"): during the roll, a key the release before settles stores
-- no session, and that release ignores the session this build stored with a key and charges each
-- replay by its own rules. The release before this one also runs on the schema this leaves: nothing
-- of it reads the column. A deployment that refuses a build which lacks a migration its database
-- has recorded does not start that release again, so there the way back is a later release that
-- keeps this file and takes the change out.
alter table request_keys add column charged_session text;

-- The read role reads it with the key's other columns: a session id is no credential.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (charged_session) on public.request_keys to dispatch_reader;
  end if;
end
$$;
