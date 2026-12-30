set local lock_timeout = '3s';
alter table "public"."reference_excerpt_freshness" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
