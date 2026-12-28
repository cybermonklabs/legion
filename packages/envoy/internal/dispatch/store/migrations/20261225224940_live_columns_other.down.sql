-- Run by hand, after no process of a build that writes the columns serves: each of its writes names them.
alter table public.outbox_role_undelivered_notes
    drop column project_key,
    drop column target_project_keys,
    drop column target_owner_required,
    drop column target_parties,
    drop column copied_project_keys,
    drop column copied_owner_required,
    drop column copied_parties;
