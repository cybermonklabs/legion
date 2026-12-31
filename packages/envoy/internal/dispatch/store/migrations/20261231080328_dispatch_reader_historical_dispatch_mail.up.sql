do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (stream_id, stream_sequence, stream_epoch, subject, stored_at, stored_at_nanos, event_id,
            issue_key, author, source_session, dedupe_key, message_id, data, header_block, recorded_at,
            authorization_kind, authorization_ref, authorized_by, authorized_at, destination_subject,
            handover_role, handover_sequence, delivery_stream_id, delivery_stream_epoch, permit_id,
            permit_sequence, delivered_sequence, delivered_at, quarantined_at, operator_quarantined_at)
            on public.historical_dispatch_mail to dispatch_reader;
    end if;
end
$$;
