-- 20261222161500_release_pass_receipts.down.sql
--
-- An image rollback leaves the receipts in place. An operator can undo the migration by hand
-- only before any receipt has been written and with no process of this release running. The
-- lock keeps a receipt from landing between the check and the drop. The check, drop and version
-- delete are one statement, so a refusal changes nothing. A database that ran this migration under
-- an earlier version, 20261203123505, 20261222062500 or 20261222154957, records that version too.
do $$
begin
    lock table release_pass_receipts in access exclusive mode;
    if exists (select 1 from release_pass_receipts) then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = '20261222161500_release_pass_receipts.down.sql refuses: release_pass_receipts holds completion records. Nothing was changed; roll back with the image alone.';
    end if;
    drop table release_pass_receipts;
    delete from schema_migrations where version in (20261222161500, 20261222154957, 20261222062500, 20261203123505);
end $$;
