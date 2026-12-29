-- A change of a pull request, of its links or of its item settles which items claim it.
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
  in share row exclusive mode nowait;
create trigger pull_request_item_claim_marks_notify after insert on public.pull_request_item_claim_marks
    referencing new table as inserted_marks for each statement execute function public.pull_request_item_claim_marks_notify();
create trigger pull_request_heads_item_claims_insert after insert on public.pull_request_heads referencing new table as new_rows
    for each statement execute function public.pull_request_heads_item_claims();
create trigger pull_request_heads_item_claims_update after update on public.pull_request_heads referencing old table as old_rows new table as new_rows
    for each statement execute function public.pull_request_heads_item_claims();
create trigger pull_request_heads_item_claims_delete after delete on public.pull_request_heads referencing old table as old_rows
    for each statement execute function public.pull_request_heads_item_claims();
create trigger pull_request_former_heads_item_heads_insert after insert on public.pull_request_former_heads referencing new table as new_rows
    for each statement execute function public.pull_request_former_heads_item_heads();
create trigger pull_request_former_heads_item_heads_update after update on public.pull_request_former_heads referencing old table as old_rows new table as new_rows
    for each statement execute function public.pull_request_former_heads_item_heads();
create trigger pull_request_former_heads_item_heads_delete after delete on public.pull_request_former_heads referencing old table as old_rows
    for each statement execute function public.pull_request_former_heads_item_heads();
create trigger delivery_pull_requests_item_claims_insert after insert on public.delivery_pull_requests referencing new table as new_rows
    for each statement execute function public.delivery_pull_requests_item_claims();
create trigger delivery_pull_requests_item_claims_update after update on public.delivery_pull_requests referencing old table as old_rows new table as new_rows
    for each statement execute function public.delivery_pull_requests_item_claims();
create trigger delivery_pull_requests_item_claims_delete after delete on public.delivery_pull_requests referencing old table as old_rows
    for each statement execute function public.delivery_pull_requests_item_claims();
create trigger issue_external_links_item_claims_insert after insert on public.issue_external_links referencing new table as new_rows
    for each statement execute function public.issue_external_links_item_claims();
create trigger issue_external_links_item_claims_update after update on public.issue_external_links referencing old table as old_rows new table as new_rows
    for each statement execute function public.issue_external_links_item_claims();
create trigger issue_external_links_item_claims_delete after delete on public.issue_external_links referencing old table as old_rows
    for each statement execute function public.issue_external_links_item_claims();
create trigger workflow_task_pull_requests_item_claims_insert after insert on public.workflow_task_pull_requests referencing new table as new_rows
    for each statement execute function public.workflow_task_pull_requests_item_claims();
create trigger workflow_task_pull_requests_item_claims_update after update on public.workflow_task_pull_requests referencing old table as old_rows new table as new_rows
    for each statement execute function public.workflow_task_pull_requests_item_claims();
create trigger workflow_task_pull_requests_item_claims_delete after delete on public.workflow_task_pull_requests referencing old table as old_rows
    for each statement execute function public.workflow_task_pull_requests_item_claims();
create trigger issues_item_claims_insert after insert on public.issues referencing new table as new_rows
    for each statement execute function public.issues_item_claims();
create trigger issues_item_claims_update after update on public.issues referencing old table as old_rows new table as new_rows
    for each statement execute function public.issues_item_claims();
create trigger projects_item_claims_update after update on public.projects referencing old table as old_rows new table as new_rows
    for each statement execute function public.projects_item_claims();
create trigger issues_value_lock before insert on public.issues for each row execute function public.issues_value_lock();
create trigger issue_external_links_value_lock before insert on public.issue_external_links for each row execute function public.issue_external_links_value_lock();
create trigger pull_request_items_first_unread_at
    before insert or update of item_claims_unread, item_words_unread, own_words_owed_head on public.pull_request_items
    for each row execute function public.pull_request_items_first_unread_at();
create trigger pull_request_items_item_heads after insert on public.pull_request_items
    for each row execute function public.pull_request_items_item_heads();
