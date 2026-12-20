-- 20261212234329_request_key_wire_answers.up.sql — keyed array and bodiless answers keep their
-- unnegotiated public form.
--
-- It adds a function and a trigger, with no table, column or constraint change. It repairs the
-- rows marked `Dispatch-Canonical-Write-Value`, moving their `write_recipients` JSON into the
-- private header namespace `successor value write recipients`. The build that adds it and the
-- rollback build 6cece6d2631cdcae657df24b08c873a9acc6e08d both remove that space-bearing
-- namespace before copying public headers; the older build treats its unknown suffix as an
-- unused successor-path value, which cannot become a response header or fill any declared
-- successor path. The public columns then hold the original answer: status 204 and an empty,
-- non-null body for a bodiless success, or the original status and the bare JSON value followed
-- by one line feed. The repair reads the envelope as `json`, not `jsonb`, so extracting its value
-- keeps member order, number spelling and escapes; the envelope's producer used WriteJSON's
-- single-line encoder, whose one final line feed the repair restores. The repair removes the
-- marker, `Preference-Applied` and `Content-Length`, removes the content type of a restored 204,
-- and keeps the existing `Vary` members while adding `Accept-Encoding`, `Dispatch-Trees` and
-- `Prefer` once: the first two must be stored because the rollback reader replaces the `Vary`
-- its outer response layers set.
--
-- The same transaction installs a `before insert or update of status, headers, response`
-- trigger and repairs every marked row, so a post-rebuild process that settles an in-flight
-- answer during or after that transaction writes the compatible shape too, even after every
-- fixed process stops. Unmarked legacy rows are untouched. The migration changes no digest,
-- key, attempt, recovery point, commit mark, lease or creation time, deletes no key and runs no
-- application write. Keep the function and trigger installed on an image rollback; no database
-- rollback or newer rollback target is needed. It takes the runner's lock and statement
-- timeouts, and briefly holds off writes to `request_keys` while it installs the trigger and
-- repairs the marked rows; reads continue.
--
-- A marked row with invalid JSON, or without its value or recipient object, refuses the
-- migration rather than invent an answer. A null `response` already means the former build
-- discarded an answer larger than its kept-answer limit: those bytes and recipients cannot be
-- recovered from the key, so the repair leaves the body null and the `ANSWER_NOT_KEPT` recovery
-- in place, under its restored status. The caller must read the committed resource, not repeat
-- the write under another key.
-- replaces: 20261212234329_request_key_wire_answers.up.sql sha256:19dc0f0fcb2447cfda033b9a52b7c8ca0c3d566fd3c32a964591c5d4bb2d411e
--
-- Old readers replay status, headers and response verbatim, but strip the space-bearing
-- successor metadata prefix. Keep negotiation metadata there, outside the public answer.
create function request_keys_wire_answer() returns trigger
language plpgsql as $$
declare
    marker text;
    envelope json;
    value json;
    audience json;
    line text;
    member text;
    members text[] := '{}';
begin
    marker := new.headers -> 'Dispatch-Canonical-Write-Value' ->> 0;
    if marker is null then
        return new;
    end if;

    if new.response is not null then
        -- json, unlike jsonb, retains the value's spelling, escapes, order and numbers.
        envelope := convert_from(new.response, 'UTF8')::json;
        value := envelope -> 'value';
        audience := envelope -> 'write_recipients';
        if value is null or json_typeof(audience) is distinct from 'object' then
            raise exception 'request key wire repair: marked answer lacks its value or recipient object'
                using errcode = '22023';
        end if;
        new.headers := new.headers || jsonb_build_object(
            'successor value write recipients', jsonb_build_array(audience::text));
        if marker = 'No Content' then
            if json_typeof(value) <> 'null' then
                raise exception 'request key wire repair: marked 204 holds a non-null value'
                    using errcode = '22023';
            end if;
            new.response := ''::bytea;
        else
            -- WriteJSON's encoder ended the original answer with one newline.
            new.response := convert_to(value::text || E'\n', 'UTF8');
        end if;
    end if;

    new.headers := new.headers - 'Dispatch-Canonical-Write-Value' - 'Preference-Applied' - 'Content-Length';
    if marker = 'No Content' then
        new.status := 204;
        new.headers := new.headers - 'Content-Type';
    end if;

    -- The old reader replaces Vary, including the two members its outer layers set.
    for line in select jsonb_array_elements_text(coalesce(new.headers -> 'Vary', '[]'::jsonb))
    loop
        foreach member in array string_to_array(line, ',')
        loop
            member := btrim(member);
            if member <> '' and not exists (select 1 from unnest(members) existing where lower(existing) = lower(member)) then
                members := array_append(members, member);
            end if;
        end loop;
    end loop;
    foreach member in array array['Accept-Encoding', 'Dispatch-Trees', 'Prefer']
    loop
        if not exists (select 1 from unnest(members) existing where lower(existing) = lower(member)) then
            members := array_append(members, member);
        end if;
    end loop;
    new.headers := new.headers || jsonb_build_object('Vary', jsonb_build_array(array_to_string(members, ', ')));
    return new;
end;
$$;

-- The trigger also covers a writer that settled after the backfill's snapshot, including
-- a post-rebuild process that stays up after every fixed process has stopped.
create trigger request_keys_wire_answer
before insert or update of status, headers, response on request_keys
for each row execute function request_keys_wire_answer();

update request_keys set headers = headers
where headers ? 'Dispatch-Canonical-Write-Value';
