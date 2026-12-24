-- A child design review can be recorded by the proven architect of its parent.
alter table artifact_reviews add column parent_issue_key text;

alter table artifact_reviews
    drop constraint artifact_reviews_kind_check,
    add constraint artifact_reviews_kind_check check (kind in ('person', 'plan_review', 'parent_owner')) not valid;
