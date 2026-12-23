-- This rollback refuses once a parent approval exists rather than deleting an approval.
alter table artifact_reviews
    drop constraint artifact_reviews_kind_check,
    add constraint artifact_reviews_kind_check check (kind in ('person', 'plan_review'));

alter table artifact_reviews drop column parent_issue_key;
