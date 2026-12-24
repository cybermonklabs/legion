-- Store a null issue revision on project-scoped engine and architect events.
create or replace function assign_engine_event_seq() returns trigger language plpgsql as $$
declare
    subject_issue text := coalesce(new.engine_issue_key, new.issue_key);
    issue_revision integer := case when subject_issue is not null then new.seq end;
    event_project text;
    event_identity jsonb;
begin
    if new.engine_issue_key is not null then
        select project_key, last_seq into strict event_project, issue_revision
        from issues where key = subject_issue;
    else
        event_project := coalesce(new.project_key, (select project_key from issues where key = subject_issue));
    end if;
    if new.engine_payload is not null then
        new.engine_project := event_project;
        insert into project_event_seq (project, last) values (event_project, 1)
        on conflict (project) do update set last = project_event_seq.last + 1
        returning last into new.event_seq;
    end if;

    event_identity := jsonb_build_object(
        'event_id', 'dispatch-' || new.id,
        'event_seq', coalesce(new.event_seq, new.seq),
        'type', new.type,
        'issue_key', subject_issue,
        'project', event_project,
        'revision', issue_revision,
        'committed_at', to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
    );
    if new.engine_payload is not null then
        new.engine_payload := new.engine_payload || event_identity;
    end if;
    if new.architect_envelope then
        new.payload := new.payload || event_identity;
    end if;
    return new;
end
$$;
