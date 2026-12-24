-- Bind a pull request's applied delivery to the attribution that its transaction established.
-- Old receipts have no ownership answer. Do not infer one from the current pull request row.
alter table applied_deliveries
  add column intake_owner_event text,
  add column intake_owner_kind text,
  add column intake_owner_project text,
  add column intake_owner_issue text,
  add constraint applied_deliveries_intake_owner check (
    (intake_owner_event is null and intake_owner_kind is null
      and intake_owner_project is null and intake_owner_issue is null)
    or (effect = 'pull_request_head' and intake_owner_event is not null and intake_owner_event <> ''
      and intake_owner_kind is not null and (
        (intake_owner_kind in ('unread', 'unowned') and intake_owner_project is null and intake_owner_issue is null)
        or (intake_owner_kind = 'issue' and intake_owner_project is not null and intake_owner_project <> ''
          and intake_owner_issue is not null and intake_owner_issue <> ''))));
