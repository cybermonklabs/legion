set local lock_timeout = '500ms';
alter table "public"."pull_request_item_heads" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "source_rule_required", drop column "words_unread", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."pull_request_items" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "source_rule_required", drop column "words_unread", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
set local lock_timeout = '500ms';

drop function if exists public.issue_external_links_value_lock();
drop function if exists public.issues_value_lock();
drop function if exists public.maintain_pull_request_item_claims(jsonb, boolean);
drop function if exists public.settle_pull_request_item_claim_marks(text, integer, jsonb);
drop table if exists public.pull_request_item_claim_marks;
drop function if exists public.pull_request_item_claim_marks_notify();

drop function if exists public.projects_item_claims();
drop function if exists public.issues_item_claims();
drop function if exists public.refresh_issue_pull_request_item_claims(text[]);
drop function if exists public.workflow_task_pull_requests_item_claims();
drop function if exists public.issue_external_links_item_claims();
drop function if exists public.delivery_pull_requests_item_claims();
drop function if exists public.pull_request_former_heads_item_heads();
drop function if exists public.pull_request_items_item_heads();
drop function if exists public.pull_request_items_first_unread_at();
drop function if exists public.pull_request_heads_item_claims();
drop function if exists public.fill_pull_request_item_claims(text, integer);
drop function if exists public.pull_request_item_admission(text, integer);
drop function if exists public.pull_request_items_admission(text[], integer[]);
drop function if exists public.pull_request_item_current_claims(text, integer);
drop function if exists public.pull_request_repository_named_unseen(text, text[]);
drop function if exists public.refresh_pull_request_item_claims(text, integer);
drop function if exists public.lock_unfound_item_sources(text[], bigint[]);
drop function if exists public.settled_pull_request_item_claims(text, integer);
drop function if exists public.pull_request_item_claims(text, integer);
drop function if exists public.pull_request_item_cited_keys(text, text[]);
drop function if exists public.pull_request_item_pick(text, text[], text[], text[], text[], text, text[], text[], text[]);

drop table if exists public.pull_request_item_heads;
drop table if exists public.pull_request_items;
drop function if exists public.item_search_hashes(text[]);
