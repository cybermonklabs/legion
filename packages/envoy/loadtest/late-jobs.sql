select 'request_keys' as job, count(*) filter (where created_at < now() - interval '24 hours' and not exists (select 1 from issues i where i.key = request_keys.recovery->>'admission_issue' and i.status = 'in_progress' and i.closed_at is null)) as due, count(*) as rows from request_keys
union all
select 'request_invocations' as job, count(*) filter (where created_at < now() - interval '24 hours') as due, count(*) as rows from request_invocations
union all
select 'dpop_proofs' as job, count(*) filter (where expires_at <= now()) as due, count(*) as rows from dpop_proofs
union all
select 'event_recipients' as job, count(*) filter (where e.published_at is not null and e.created_at < now() - interval '25 hours') as due, count(*) as rows from event_recipients r join events e on e.id = r.event_id where r.addressee_kind = 'role' or not r.person_words
union all
select 'event_recipients_written' as job, count(*) filter (where e.published_at is not null and e.created_at < now() - interval '25 hours') as due, count(*) as rows from event_recipients_written r join events e on e.id = r.event_id
union all
select 'command-bar conversations' as job, count(*) filter (where newest < now() - interval '7 days') as due, count(*) as rows from (select max(created_at) as newest from going_runs group by coalesce(conversation_id, id)) c
union all
select 'short answers' as job, count(*) filter (where node.made_at < now() - interval '1 hour') as due, count(*) as rows from going_requests r join graph_nodes node on node.kind = 'interaction' and node.id = r.id::text
union all
select 'search_records' as job, count(*) filter (where searched_at < now() - interval '90 days') as due, count(*) as rows from search_records
union all
select 'search_upkeep_enqueues' as job, count(*) filter (where written_at < now() - interval '7 days') as due, count(*) as rows from search_upkeep_enqueues
union all
select 'embeddings_write_counts, delete' as job, count(*) filter (where at < date_trunc('hour', now() - interval '35 days', 'UTC')) as due, count(*) as rows from embeddings_write_counts
union all
select 'embeddings_write_counts, fold' as job, coalesce(sum(n) filter (where hour < now() - interval '3 hours' and n > 1), 0) as due, coalesce(sum(n), 0) as rows from (select date_trunc('hour', at, 'UTC') as hour, class, count(*) as n from embeddings_write_counts group by 1, 2) h
union all
select 'check_states_owed' as job, count(*) filter (where due_at <= now()) as due, count(*) as rows from check_states_owed
union all
select 'document_edit_notices' as job, count(*) filter (where due_at <= now()) as due, count(*) as rows from document_edit_notices
union all
select 'delivery_intents' as job, count(*) filter (where created_at <= now() - interval '24 hours') as due, count(*) as rows from delivery_intents where state = 'pending'
union all
select 'delivery_changes' as job, count(*) filter (where at < now() - interval '24 hours') as due, count(*) as rows from delivery_changes
union all
select 'applied_deliveries' as job, count(*) filter (where applied_at < now() - interval '7 days' and not exists (select 1 from delivery_owed_envelopes o where o.delivery_guid = applied_deliveries.delivery_id)) as due, count(*) as rows from applied_deliveries
union all
select 'ci_receipt_debts' as job, count(*) filter (where d.received_at < now() - interval '72 hours' and not exists (select 1 from ci_receipt_uncovered u where (u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) = (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid))) as due, count(*) as rows from ci_receipt_debts d
union all
select 'kept_delivery_expiries' as job, count(*) filter (where recorded_at < now() - interval '73 hours') as due, count(*) as rows from kept_delivery_expiries
union all
select 'merge_window_events' as job, count(*) filter (where event_at < now() - interval '30 days') as due, count(*) as rows from merge_window_events
union all
select 'merge_window_dispatch_changes' as job, count(*) filter (where changed_at < now() - interval '24 hours') as due, count(*) as rows from merge_window_dispatch_changes
union all
select 'merge_window_label_writes' as job, count(*) filter (where written_at < now() - interval '30 days') as due, count(*) as rows from merge_window_label_writes
union all
select 'doc_settlements_pending' as job, count(*) filter (where marked_at <= now() - interval '1 minute' and (tried_at is null or tried_at <= now()) and not exists (select from artifact_deletions d where d.artifact_id = doc_settlements_pending.artifact_id and d.deleted_at is not null)) as due, count(*) as rows from doc_settlements_pending
union all
select 'doc_compaction_owed' as job, count(*) filter (where true) as due, count(*) as rows from doc_compaction_owed
union all
select 'issue_continuations' as job, count(*) filter (where expires_at <= now()) as due, count(*) as rows from issue_continuations
order by due desc, job;
