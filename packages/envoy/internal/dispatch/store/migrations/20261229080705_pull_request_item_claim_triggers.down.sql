set local lock_timeout = '500ms';
lock table "public"."delivery_pull_requests",
  "public"."issue_external_links",
  "public"."issues",
  "public"."projects",
  "public"."pull_request_former_heads",
  "public"."pull_request_heads",
  "public"."pull_request_item_claim_marks",
  "public"."pull_request_items",
  "public"."workflow_task_pull_requests"
  in access exclusive mode nowait;
drop trigger if exists pull_request_items_item_heads on public.pull_request_items;
drop trigger if exists pull_request_items_first_unread_at on public.pull_request_items;
drop trigger if exists issue_external_links_value_lock on public.issue_external_links;
drop trigger if exists issues_value_lock on public.issues;
drop trigger if exists projects_item_claims_update on public.projects;
drop trigger if exists issues_item_claims_insert on public.issues;
drop trigger if exists issues_item_claims_update on public.issues;
drop trigger if exists workflow_task_pull_requests_item_claims_insert on public.workflow_task_pull_requests;
drop trigger if exists workflow_task_pull_requests_item_claims_update on public.workflow_task_pull_requests;
drop trigger if exists workflow_task_pull_requests_item_claims_delete on public.workflow_task_pull_requests;
drop trigger if exists issue_external_links_item_claims_insert on public.issue_external_links;
drop trigger if exists issue_external_links_item_claims_update on public.issue_external_links;
drop trigger if exists issue_external_links_item_claims_delete on public.issue_external_links;
drop trigger if exists delivery_pull_requests_item_claims_insert on public.delivery_pull_requests;
drop trigger if exists delivery_pull_requests_item_claims_update on public.delivery_pull_requests;
drop trigger if exists delivery_pull_requests_item_claims_delete on public.delivery_pull_requests;
drop trigger if exists pull_request_former_heads_item_heads_insert on public.pull_request_former_heads;
drop trigger if exists pull_request_former_heads_item_heads_update on public.pull_request_former_heads;
drop trigger if exists pull_request_former_heads_item_heads_delete on public.pull_request_former_heads;
drop trigger if exists pull_request_heads_item_claims_insert on public.pull_request_heads;
drop trigger if exists pull_request_heads_item_claims_update on public.pull_request_heads;
drop trigger if exists pull_request_heads_item_claims_delete on public.pull_request_heads;
drop trigger if exists pull_request_item_claim_marks_notify on public.pull_request_item_claim_marks;
