create policy viewer_project_gate on public.artifact_retirements as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.artifact_retirements as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.artifact_reviews as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.artifact_reviews as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.artifact_versions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.artifact_versions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.artifacts as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.artifacts as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.ask_block_refs as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.ask_block_refs as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.ask_block_state as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.ask_block_state as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.ask_block_texts as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.ask_block_texts as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.ask_blocks as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.ask_blocks as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.ask_followers as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.ask_followers as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.ask_rewrites as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.ask_rewrites as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.asks as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.asks as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.block_refs as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.block_refs as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.check_result_retractions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.check_result_retractions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.check_results as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.check_results as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_block_refs as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_block_refs as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_block_state as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_block_state as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_block_texts as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_block_texts as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_blocks as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_blocks as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_deliveries as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_deliveries as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_fallback_copies as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_fallback_copies as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_mentions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_mentions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_thread_follows as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_thread_follows as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comment_watermarks as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comment_watermarks as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.comments as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.comments as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.decision_keeps as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.decision_keeps as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.definitions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null) and person = (select public.dispatch_viewer_person())))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null) and person = (select public.dispatch_viewer_person())));

create policy viewer_project on public.definitions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.delivery_pull_requests as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.delivery_pull_requests as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.design_gates as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.design_gates as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_ask_block_authors as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_ask_block_authors as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_checkpoints as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_checkpoints as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_closed_edit_sources as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_closed_edit_sources as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_conditional_edit_queue as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_conditional_edit_queue as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_pending_authors as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_pending_authors as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_retired_clients as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_retired_clients as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_snapshots as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_snapshots as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.doc_updates as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.doc_updates as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.document_block_texts as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.document_block_texts as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.document_block_versions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.document_block_versions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.document_blocks as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.document_blocks as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.document_edit_notices as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.document_edit_notices as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.document_indexed_versions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.document_indexed_versions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.document_search as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.document_search as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.embedding_issue_sources as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.embedding_issue_sources as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.embedding_window_states as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(public.dispatch_uuid_of(split_part(owner_key, '/', 2))))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(public.dispatch_uuid_of(split_part(owner_key, '/', 2))))));

create policy viewer_project on public.embedding_window_states as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.embeddings as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[project_key], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[project_key], null)));

create policy viewer_project on public.embeddings as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (project_key is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (project_key is not null)));

create policy viewer_project_gate on public.event_write_ids as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))));

create policy viewer_project on public.event_write_ids as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.events as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_session_content_visible(case when payload->>'target' like 'session:%' then substr(payload->>'target', 9) else payload->>'session_id' end))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_session_content_visible(case when payload->>'target' like 'session:%' then substr(payload->>'target', 9) else payload->>'session_id' end))));

create policy viewer_project on public.events as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.going_events as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.going_events as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.going_request_posts as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.going_request_posts as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.going_requests as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[nullif(project, '')], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[nullif(project, '')], null)));

create policy viewer_project on public.going_requests as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (nullif(project, '') is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (nullif(project, '') is not null)));

create policy viewer_project_gate on public.graph_nodes as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[case when kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then project_key when kind in ('result', 'ask_block', 'comment_block', 'message_block') then rule_project when kind = 'component' then split_part(id, '/', 1) end, case when kind = 'result' then check_rule_project end], null) and case
		when kind in ('supertag', 'attribute', 'lens_kind') or (kind = 'interaction' and project_key is null)
			or (kind = 'constraint' and project_key is null and parties is null) then (select public.dispatch_viewer_has_a_party())
		when kind = 'result' and (rule_project is not null or check_rule_project is not null)
			then case when rule_project is not null and check_rule_project is not null then true else public.dispatch_result_missing_visible(id, rule_project, check_rule_project) end
		when kind = 'message' and project_key is null and source_rule_project is not null then (parties is not null and public.dispatch_party_visible(parties) and (select public.dispatch_viewer_projects()) @> array[source_rule_project])
		when kind = 'message_block' and rule_project is null then public.dispatch_node_source_visible(kind, id, source_rule_project, (select public.dispatch_viewer_projects()))
		else true end))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[case when kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') then project_key when kind in ('result', 'ask_block', 'comment_block', 'message_block') then rule_project when kind = 'component' then split_part(id, '/', 1) end, case when kind = 'result' then check_rule_project end], null) and case
		when kind in ('supertag', 'attribute', 'lens_kind') or (kind = 'interaction' and project_key is null)
			or (kind = 'constraint' and project_key is null and parties is null) then (select public.dispatch_viewer_has_a_party())
		when kind = 'result' and (rule_project is not null or check_rule_project is not null)
			then case when rule_project is not null and check_rule_project is not null then true else public.dispatch_result_missing_visible(id, rule_project, check_rule_project) end
		when kind = 'message' and project_key is null and source_rule_project is not null then (parties is not null and public.dispatch_party_visible(parties) and (select public.dispatch_viewer_projects()) @> array[source_rule_project])
		when kind = 'message_block' and rule_project is null then public.dispatch_node_source_visible(kind, id, source_rule_project, (select public.dispatch_viewer_projects()))
		else true end));

create policy viewer_project on public.graph_nodes as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and ((kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') and project_key is not null)
		or kind in ('component', 'supertag', 'attribute', 'lens_kind')
		or (kind = 'interaction' and project_key is null)
		or (kind = 'constraint' and project_key is null and parties is null)
		or (kind = 'result' and (rule_project is not null or check_rule_project is not null))
		or (kind in ('ask_block', 'comment_block') and rule_project is not null) or kind = 'message_block'
		or (kind = 'message' and project_key is null and parties is not null and source_rule_project is not null))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and ((kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'lens', 'risk', 'constraint', 'interaction') and project_key is not null)
		or kind in ('component', 'supertag', 'attribute', 'lens_kind')
		or (kind = 'interaction' and project_key is null)
		or (kind = 'constraint' and project_key is null and parties is null)
		or (kind = 'result' and (rule_project is not null or check_rule_project is not null))
		or (kind in ('ask_block', 'comment_block') and rule_project is not null) or kind = 'message_block'
		or (kind = 'message' and project_key is null and parties is not null and source_rule_project is not null))));

create policy viewer_project_gate on public.graph_tuples as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_check_rule_project, to_check_rule_project], null) and (case when from_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when from_kind = 'result' then case when from_rule_project is not null and from_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(from_id, from_rule_project, from_check_rule_project) end
		when from_rule_project is not null then true
		when from_kind in ('message', 'message_block') then public.dispatch_node_source_visible(from_kind, from_id, from_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(from_kind, from_id) end) and (case when to_kind = 'value' then true when to_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_kind in ('message', 'message_block') then public.dispatch_node_source_visible(to_kind, to_id, to_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(to_kind, to_id) end)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_check_rule_project, to_check_rule_project], null) and (case when from_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when from_kind = 'result' then case when from_rule_project is not null and from_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(from_id, from_rule_project, from_check_rule_project) end
		when from_rule_project is not null then true
		when from_kind in ('message', 'message_block') then public.dispatch_node_source_visible(from_kind, from_id, from_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(from_kind, from_id) end) and (case when to_kind = 'value' then true when to_kind in ('supertag', 'attribute', 'lens_kind') then (select public.dispatch_viewer_has_a_party())
		when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_kind in ('message', 'message_block') then public.dispatch_node_source_visible(to_kind, to_id, to_source_rule_project, (select public.dispatch_viewer_projects()))
		else public.dispatch_tuple_end_visible(to_kind, to_id) end)));

create policy viewer_project on public.graph_tuples as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

create policy viewer_project_gate on public.handoffs as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.handoffs as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.issue_components as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.issue_components as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.issue_external_links as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.issue_external_links as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.issue_links as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, target_rule_project], null) and (rule_project is not null or public.dispatch_issue_visible(issue_key))
		and (target_rule_project is not null or public.dispatch_issue_visible(target_key))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, target_rule_project], null) and (rule_project is not null or public.dispatch_issue_visible(issue_key))
		and (target_rule_project is not null or public.dispatch_issue_visible(target_key))));

create policy viewer_project on public.issue_links as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

create policy viewer_project_gate on public.issue_role_holders as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.issue_role_holders as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.issue_role_session_holders as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.issue_role_session_holders as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.issue_sessions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.issue_sessions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.kept_delivery_expiries as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(post_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(post_id))));

create policy viewer_project on public.kept_delivery_expiries as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.message_block_refs as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))));

create policy viewer_project on public.message_block_refs as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.message_block_state as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))));

create policy viewer_project on public.message_block_state as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.message_blocks as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))));

create policy viewer_project on public.message_blocks as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.message_deliveries as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))));

create policy viewer_project on public.message_deliveries as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.message_send_request_keys as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))));

create policy viewer_project on public.message_send_request_keys as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.messages as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, case when issue_key is null then source_project end], null) and (issue_key is not null or source_project is null or public.dispatch_message_visible(id, author, target, in_reply_to))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, case when issue_key is null then source_project end], null) and (issue_key is not null or source_project is null or public.dispatch_message_visible(id, author, target, in_reply_to))));

create policy viewer_project on public.messages as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or (issue_key is null and source_project is not null))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or (issue_key is null and source_project is not null))));

create policy viewer_project_gate on public.outbox_role_copy_expiries as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))));

create policy viewer_project on public.outbox_role_copy_expiries as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.outbox_role_undelivered_notes as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))));

create policy viewer_project on public.outbox_role_undelivered_notes as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.post_body_history as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))));

create policy viewer_project on public.post_body_history as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.priority_tuples as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project], null) and (case when from_rule_project is not null then true when from_kind = 'priority' then (select public.dispatch_viewer_open()) when from_kind = 'issue' then public.dispatch_issue_visible(from_id) when from_kind = 'value' then true else false end) and (case when to_rule_project is not null then true when to_kind = 'priority' then (select public.dispatch_viewer_open()) when to_kind = 'issue' then public.dispatch_issue_visible(to_id) when to_kind = 'value' then true else false end)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project], null) and (case when from_rule_project is not null then true when from_kind = 'priority' then (select public.dispatch_viewer_open()) when from_kind = 'issue' then public.dispatch_issue_visible(from_id) when from_kind = 'value' then true else false end) and (case when to_rule_project is not null then true when to_kind = 'priority' then (select public.dispatch_viewer_open()) when to_kind = 'issue' then public.dispatch_issue_visible(to_id) when to_kind = 'value' then true else false end)));

create policy viewer_project on public.priority_tuples as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

create policy viewer_project_gate on public.project_access_changes as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_event_session_visible(event_id))));

create policy viewer_project on public.project_access_changes as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.pull_request_attribution_moves as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project], null) and case when from_key is null and to_key is null then public.dispatch_repo_visible(repo)
		else (from_key is null or from_rule_project is not null or public.dispatch_issue_visible(from_key))
			and (to_key is null or to_rule_project is not null or public.dispatch_issue_visible(to_key)) end))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project], null) and case when from_key is null and to_key is null then public.dispatch_repo_visible(repo)
		else (from_key is null or from_rule_project is not null or public.dispatch_issue_visible(from_key))
			and (to_key is null or to_rule_project is not null or public.dispatch_issue_visible(to_key)) end));

create policy viewer_project on public.pull_request_attribution_moves as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

create policy viewer_project_gate on public.pull_request_heads as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.pull_request_heads as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.pull_request_reads_owed as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.pull_request_reads_owed as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.pull_request_texts as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.pull_request_texts as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.question_document_revisions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.question_document_revisions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.question_owner_revisions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.question_owner_revisions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.question_version_revisions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.question_version_revisions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.reference_excerpt_freshness as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.reference_excerpt_freshness as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.reference_excerpt_owed as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.reference_excerpt_owed as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.refs as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_source_rule_project, to_source_rule_project, to_check_rule_project], null) and (case when from_rule_project is not null then true
		when from_source_rule_project is not null then public.dispatch_message_party_visible(public.dispatch_uuid_of(from_id))
		when from_kind in ('comment', 'ask', 'message', 'artifact') then public.dispatch_ref_from_visible(from_kind, from_id)
		else (select public.dispatch_viewer_open()) end) and (case when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_source_rule_project is not null then public.dispatch_message_party_visible(case when to_kind = 'message_block' then public.dispatch_uuid_of(split_part(split_part(to_id, '#', 1), '/', 2)) else public.dispatch_uuid_of(to_id) end)
		when to_kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'component', 'comment_block', 'ask_block', 'message_block', 'result') then public.dispatch_ref_to_visible(to_kind, to_id, (select public.dispatch_viewer_projects()))
		else (select public.dispatch_viewer_open()) end)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project, to_rule_project, from_source_rule_project, to_source_rule_project, to_check_rule_project], null) and (case when from_rule_project is not null then true
		when from_source_rule_project is not null then public.dispatch_message_party_visible(public.dispatch_uuid_of(from_id))
		when from_kind in ('comment', 'ask', 'message', 'artifact') then public.dispatch_ref_from_visible(from_kind, from_id)
		else (select public.dispatch_viewer_open()) end) and (case when to_kind = 'result' then case when to_rule_project is not null and to_check_rule_project is not null then true
			else public.dispatch_result_missing_visible(to_id, to_rule_project, to_check_rule_project) end
		when to_rule_project is not null then true
		when to_source_rule_project is not null then public.dispatch_message_party_visible(case when to_kind = 'message_block' then public.dispatch_uuid_of(split_part(split_part(to_id, '#', 1), '/', 2)) else public.dispatch_uuid_of(to_id) end)
		when to_kind in ('issue', 'artifact', 'ask', 'comment', 'message', 'block', 'component', 'comment_block', 'ask_block', 'message_block', 'result') then public.dispatch_ref_to_visible(to_kind, to_id, (select public.dispatch_viewer_projects()))
		else (select public.dispatch_viewer_open()) end)));

create policy viewer_project on public.refs as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null));

create policy viewer_project_gate on public.search_coverage_issues as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.search_coverage_issues as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.search_term_queue as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(item_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(item_id))));

create policy viewer_project on public.search_term_queue as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.search_text_versions_spec as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.search_text_versions_spec as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.user_agent_thread_dismissed as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project, source_rule_project], null) and (source_rule_project is null or public.dispatch_message_party_visible(message_id))));

create policy viewer_project on public.user_agent_thread_dismissed as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null or source_rule_project is not null)));

create policy viewer_project_gate on public.user_ask_snooze as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.user_ask_snooze as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.user_document_reads as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.user_document_reads as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.user_issue_state as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.user_issue_state as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.workflow_nodes as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.workflow_nodes as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

create policy viewer_project_gate on public.workflow_tuples as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[from_rule_project], null)));

create policy viewer_project on public.workflow_tuples as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (from_rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (from_rule_project is not null)));

create policy viewer_project_gate on public.write_suggestions as restrictive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or (select public.dispatch_viewer_projects()) is null or ((select public.dispatch_viewer_projects()) @> array_remove(array[rule_project], null)));

create policy viewer_project on public.write_suggestions as permissive for all to public
using ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)))
with check ((select not public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or ((select public.dispatch_viewer_projects()) is not null and (rule_project is not null)));

