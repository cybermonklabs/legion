-- Rollback of 20270101110343_historical_dispatch_mail_taken: it drops the three take columns from
-- historical_dispatch_mail, so the table stands as it did before. The record of which session took each released
-- copy is lost, and deliver-historical-mail of the release before this one reports a release by its broker
-- sequence alone. The drop takes ACCESS EXCLUSIVE on historical_dispatch_mail until the transaction ends, and
-- rewrites no row.
alter table public.historical_dispatch_mail
  drop column taken_session,
  drop column taken_sequence,
  drop column taken_at;
