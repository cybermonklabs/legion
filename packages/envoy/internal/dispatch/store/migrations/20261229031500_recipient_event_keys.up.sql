-- event_recipients says which agent or role each event goes to. It names no project, so no policy could judge a row by
-- itself, and requests may not read it. These functions find, as the owner, the events that went to one agent. They ask
-- once a call whether the caller may know that agent, and give only the ids of the events that the caller's policy
-- admits. The caller reads the events themselves under its own role. An agent always sees itself: its project can have
-- turned away from the person whose token it works with. Up to a time in the past, a row that the event's own write did
-- not store counts only where the event was published by then.
-- The third function finds the receipts of given posts among the events after one event and up to another. A request's own
-- condition on the post cannot use events_delivery_receipts, because the operators that read a payload are not leakproof.
-- The policy of a receipt holds each project that hides its post, so a hidden post has no receipt here.
create function public.dispatch_recipient_event_keys(session_id text, since timestamptz, through timestamptz, added_later boolean) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.event_recipients r
    join public.events t on t.id = r.event_id
   where r.addressee_kind = 'session' and r.person_words
     and r.addressee = session_id and r.event_at >= since and r.event_at <= through
     and (r.at_commit or through = 'infinity' or t.published_at <= through)
     and not (added_later and r.at_commit)
     and (select not public.dispatch_request_role()
           or public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)
           or session_id = public.dispatch_viewer_session()
           or public.dispatch_session_visible(session_id, jsonb_build_object(
                'open', public.dispatch_viewer_open(), 'person', public.dispatch_viewer_person(),
                'session', public.dispatch_viewer_session(), 'sees', to_jsonb(public.dispatch_viewer_projects()))))
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[] or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_recipient_event_keys(text, timestamptz, timestamptz, boolean) from public;
grant execute on function public.dispatch_recipient_event_keys(text, timestamptz, timestamptz, boolean) to dispatch_app;
create function public.dispatch_recipient_event_keys_among(session_id text, since timestamptz, event_ids bigint[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.event_recipients r
    join public.events t on t.id = r.event_id
   where r.event_id = any(event_ids) and md5(r.addressee) = md5(session_id)
     and r.addressee_kind = 'session' and r.person_words
     and r.addressee = session_id and r.event_at >= since
     and (select not public.dispatch_request_role()
           or public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)
           or session_id = public.dispatch_viewer_session()
           or public.dispatch_session_visible(session_id, jsonb_build_object(
                'open', public.dispatch_viewer_open(), 'person', public.dispatch_viewer_person(),
                'session', public.dispatch_viewer_session(), 'sees', to_jsonb(public.dispatch_viewer_projects()))))
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[] or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_recipient_event_keys_among(text, timestamptz, bigint[]) from public;
grant execute on function public.dispatch_recipient_event_keys_among(text, timestamptz, bigint[]) to dispatch_app;
create function public.dispatch_delivery_receipt_event_keys(post_ids text[], after_id bigint, through_id bigint) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select found.id
    from (select distinct p.id from unnest(post_ids) p(id)) p
    cross join lateral (
      select t.id
        from public.events t
       where t.type in ('comment.delivery', 'message.delivery') and coalesce(t.payload->>'comment_id', t.payload->>'message_id') is not null
         and coalesce(t.payload->>'comment_id', t.payload->>'message_id') = p.id and (coalesce(t.payload->>'comment_id', t.payload->>'message_id'), t.id) > (p.id, after_id)
         and t.id <= through_id
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[] or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
       offset 0
    ) found
$$;
revoke all on function public.dispatch_delivery_receipt_event_keys(text[], bigint, bigint) from public;
grant execute on function public.dispatch_delivery_receipt_event_keys(text[], bigint, bigint) to dispatch_app;
