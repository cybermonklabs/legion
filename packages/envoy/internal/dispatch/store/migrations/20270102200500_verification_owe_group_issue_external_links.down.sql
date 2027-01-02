-- Rollback of 20270102200500_verification_owe_group_issue_external_links: an issue link no longer
-- marks the merge groups of the pull request it names. Run it only with no process of that release
-- serving. The drops take ACCESS EXCLUSIVE on issue_external_links until the transaction ends.
drop trigger if exists verification_owe_group_issue_external_links_insert on public.issue_external_links;
drop trigger if exists verification_owe_group_issue_external_links_update on public.issue_external_links;
drop trigger if exists verification_owe_group_issue_external_links_delete on public.issue_external_links;
drop function if exists public.verification_owe_group_on_issue_external_links();
