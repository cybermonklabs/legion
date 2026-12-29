-- 20261223090105_artifact_versions_authors_validated.up.sql
--
-- Reads every stored version of artifact_versions with artifact_versions_authors_refusal, the rule
-- of 20261223090104_artifact_versions_authors_shape, as a validate constraint would read a
-- constraint's rows, and fails where one of them holds authors that the rule refuses: with
-- DISPATCH_MIGRATE_STEP=on, `envoy-dispatch migrate` fails before the rollout and the release
-- before keeps serving; with it off, the boot fails. Either way this build does not serve until the
-- value is repaired. The refusal counts the refused versions and names the first by artifact and
-- number, with what the rule refuses in it. A version written after 20261223090104 committed is
-- checked by its trigger, so this read and the trigger together leave no stored value that the
-- rule refuses.
--
-- It is one statement, which takes ACCESS SHARE on artifact_versions alone, so no read or write of
-- a version waits on it, and reads each version once, under the runner's statement timeout
-- (pgmigrate.MigrationStatementTimeout). It changes no schema and writes no row, so it has no
-- .down.sql, and rolling back past it is an image rollback alone.
do $$
declare
  refused bigint;
  named text;
begin
  select count(*),
         (array_agg(format('artifact %s version %s: %s', v.artifact_id, v.number,
                           public.artifact_versions_authors_refusal(v.authors))
                    order by v.artifact_id, v.number))[1]
    into refused, named
    from public.artifact_versions v
   where public.artifact_versions_authors_refusal(v.authors) is not null;
  if refused > 0 then
    raise exception using
      errcode = 'check_violation',
      message = format(
        '20261223090105 refuses: %s version(s) of artifact_versions hold authors that do not decode '
        'into []model.Actor, the first %s. On the release now serving, write each such version''s '
        'authors as a list of actors that json.Marshal encodes, or JSON null, then deploy again.',
        refused, named);
  end if;
end $$;
