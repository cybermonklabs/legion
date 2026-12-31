-- replaces: 20261102110100_asks_approval_documents.up.sql sha256:ec942ea0a5b918284797c3e55eea037ab2ec95c68212cadefc3c12fa8239e99a
-- replaces: 20261102110100_asks_approval_documents.up.sql sha256:cd85af568291d8bcd1287166673592b49ac8262d67b865c6cce41afe7205aaa9
-- replaces: 20261102110100_asks_approval_documents.up.sql sha256:a24c6a4c5399bc2aacbe50f153dd17e31abc9517073a255eb9455d8371fa39a4
update asks
set approval = jsonb_set(approval, '{documents}', jsonb_build_array(jsonb_build_object(
    'artifact_id', approval -> 'artifact_id',
    'name', approval -> 'name',
    'version', approval -> 'version',
    'requested_version', approval -> 'requested_version')))
where kind = 'approval' and not (approval ? 'documents');

create function asks_normalize_approval_documents() returns trigger language plpgsql as $$
begin
    if new.kind = 'approval' and new.approval is not null and not (new.approval ? 'documents') then
        new.approval := jsonb_set(new.approval, '{documents}', jsonb_build_array(jsonb_build_object(
            'artifact_id', new.approval -> 'artifact_id',
            'name', new.approval -> 'name',
            'version', new.approval -> 'version',
            'requested_version', new.approval -> 'requested_version')));
    end if;
    return new;
end;
$$;

create trigger asks_normalize_approval_documents
before insert or update of approval on asks
for each row execute function asks_normalize_approval_documents();

alter table asks drop constraint asks_approval_kind_check;

alter table asks add constraint asks_approval_kind_check check (
    case
        when kind = 'approval' then coalesce(
            approval ->> 'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                and jsonb_typeof(approval -> 'name') = 'string'
                and case
                    when jsonb_typeof(approval -> 'version') = 'number'
                        and approval ->> 'version' ~ '^[1-9][0-9]{0,9}$'
                        and jsonb_typeof(approval -> 'requested_version') = 'number'
                        and approval ->> 'requested_version' ~ '^[1-9][0-9]{0,9}$'
                    then (approval ->> 'requested_version')::bigint <= (approval ->> 'version')::bigint
                    else false
                end
                and jsonb_typeof(approval -> 'documents') = 'array'
                and jsonb_array_length(approval -> 'documents') >= 1
                and approval -> 'documents' -> 0 ->> 'artifact_id' = approval ->> 'artifact_id'
                and not jsonb_path_exists(approval, '$.documents[*] ? (!(@.artifact_id.type() == "string" && @.artifact_id like_regex "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$" && @.name.type() == "string" && @.version.type() == "number" && @.version >= 1 && @.version <= 9999999999 && @.version.floor() == @.version && @.requested_version.type() == "number" && @.requested_version >= 1 && @.requested_version.floor() == @.requested_version && @.requested_version <= @.version))'),
            false
        )
        else approval is null
    end
);

create index asks_open_approval_documents on asks
    using gin (jsonb_path_query_array(approval, '$.documents[*].artifact_id') jsonb_ops)
    where kind = 'approval' and state = 'open';
