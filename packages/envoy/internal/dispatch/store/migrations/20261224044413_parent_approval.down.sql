do $$
begin
    lock table artifact_reviews in access exclusive mode;
    if exists (select 1 from artifact_reviews where kind = 'parent_owner') then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = 'parent approvals exist; nothing changed',
            hint = 'Roll back the image. Leave the parent approvals in the database.';
    end if;
    alter table artifact_reviews
        drop constraint artifact_reviews_kind_check,
        add constraint artifact_reviews_kind_check check (kind in ('person', 'plan_review')),
        drop column parent_issue_key;
end $$;
