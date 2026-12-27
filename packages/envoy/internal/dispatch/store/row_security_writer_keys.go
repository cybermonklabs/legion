package store

import (
	"fmt"
	"slices"
)

// viewerAbsent holds for the server's own write, and for a write by a build that sets no viewer.
const viewerAbsent = "nullif(current_setting('dispatch.viewer_open', true), '') is null"

// recipientDecisionColumns follow recipient_project on a table with a Recipient. A null recipient_decided leaves the
// recipient to be read from its address. Otherwise recipient_project and recipient_person are all that it gives, and
// recipient_decided is RecipientSeen, RecipientUnseen or RecipientAbsent. An empty recipient_project does not tell them
// apart: a session that the writer saw can have no project to give.
var recipientDecisionColumns = []RowSecurityColumn{{"recipient_person", "text"}, {"recipient_decided", "text"}}

func recordsRecipientDecision(table RowSecurityTable, column string) bool {
	return table.Recipient != "" && (column == "recipient_project" ||
		slices.ContainsFunc(recipientDecisionColumns, func(held RowSecurityColumn) bool { return held.Name == column }))
}

// recipientDecisionSQL decides what the recipient gives a row when the row is written or its address changes, by what
// that writer sees, and keeps the decision through every other write. A row that holds none was written before
// decisions were stored, so what the next writer sees must not decide for it.
func (t RowSecurityTable) recipientDecisionSQL() (string, error) {
	addressed, err := columnsRead(t.Recipient, "t")
	if err != nil {
		return "", err
	}
	decide := func(seenByViewer bool) string {
		return fmt.Sprintf("  select named.recipient_project, named.recipient_person, named.recipient_sight into new.recipient_project, new.recipient_person, new.recipient_decided from public.dispatch_recipient_keys((%s)::text, %t) named;\n", t.Recipient, seenByViewer)
	}
	return "if tg_op = 'INSERT' or " + changedColumns(addressed) + " then\n" + decide(true) +
		"elsif old.recipient_decided is not null then\n  new.recipient_project := old.recipient_project;\n  new.recipient_person := old.recipient_person;\n  new.recipient_decided := old.recipient_decided;\nelse\n" + decide(false) +
		"end if;\n", nil
}

func writerKeysSQL(classes RowSecurityList) (string, error) {
	seen, err := RowSecurityPredicate(classes, "agent_sessions", "held", requestRowViewer)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(writerKeysText, viewerAbsent, seen, UnseenSessionOrigin, AbsentSessionOrigin,
		RecipientSeen, RecipientUnseen, RecipientAbsent), nil
}

// UnseenSessionOrigin begins the writer_origin of a row that its writer addressed to the conversation of a session that
// the writer may not see. The row stays the writer's own, and the readers of that session do not get it as part of the
// conversation. Where the writer's credential gave the row its project, "-credential" follows. Without it, the
// credential named no project, or one that Dispatch did not hold (writer_project).
const UnseenSessionOrigin = "unseen-session"

const writerKeysText = `-- Content writers retain the writing credential's project and person without treating a session name as a person.
-- A session gives a message its project and person only where the message's writer may read that session, and a file of
-- its conversation its project on the same condition. A project that no broker's token gave comes from the session's one
-- user, so it counts only while the session's history proves that user. recipient_sight and writer_origin also keep
-- whether the writer could read the session, or Dispatch held none by that id, for every later stamp of the row. A proof
-- of the session counts as sight of it, and a name in the actor does not.
-- Nullable protection columns and trigger maintenance leave earlier writers compatible; committed fills handle stored rows.
create function public.dispatch_recipient_keys(recipient text, seen_by_viewer boolean, out recipient_project text, out recipient_person text,
    out recipient_sight text)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    recipient_sight := '%[5]s';
    if recipient like 'session:%%' then
        select case when place.seen and (held.placed_by_broker or reader.person is not null) then held.project_key end,
            case when place.seen then reader.person end,
            case when place.seen or held.id is not distinct from public.dispatch_viewer_session() then '%[5]s' else '%[6]s' end
        into recipient_project, recipient_person, recipient_sight from public.agent_sessions held
        cross join lateral (select public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) as person) reader
        cross join lateral (select coalesce(not seen_by_viewer or %[1]s or %[2]s, false) as seen) place
        where held.id = substring(recipient from 9);
        if not found then
            recipient_sight := case when not seen_by_viewer or %[1]s then '%[5]s' else '%[7]s' end;
        end if;
    elsif recipient like 'person:%%' then
        recipient_person := substring(recipient from 8);
    end if;
end
$$;
revoke all on function public.dispatch_recipient_keys(text, boolean) from public;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    recipient_decided boolean, decided_project text, decided_person text, stored_origin text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    writer_session text;
    conversation text;
    from_conversation boolean := false;
    mark text := substring(stored_origin from '^(?:%[3]s|%[4]s)');
    recipient_person text;
    writer_person text;
    missing_project boolean := false;
begin
    writer_session := case when actor ->> 'kind' = 'session' then actor ->> 'id' else actor -> 'act' ->> 'session' end;
    conversation := case when fallback_owner like 'session:%%' then substring(fallback_owner from 9) end;
    writer_person := case when recorded then held_person when actor ->> 'kind' = 'user' then actor ->> 'id' end;
    writer_project := case when recorded then held_project else nullif(actor ->> 'project', '') end;
    writer_project_known := recorded or coalesce(jsonb_typeof(actor) = 'object', false);
    writer_origin := case when recorded then 'credential' when writer_project_known then 'legacy-actor' else 'unknown' end;
    if writer_project is not null then
        if stored_origin in ('missing-project', 'conversation') or stored_origin = mark then
            missing_project := true;
        elsif stored_origin in ('credential', 'legacy-actor') or mark is not null then
            project_key := writer_project;
        else
            select p.key into project_key from public.projects p where p.key = writer_project;
            missing_project := project_key is null;
        end if;
    end if;
    if project_key is null and writer_session is not null then
        select held.project_key into project_key from public.agent_sessions held
        where held.id = writer_session and held.placed_by_broker;
        if project_key is not null then writer_origin := 'broker-session'; end if;
    end if;
    if conversation is not null and stored_origin is null and recorded and conversation is distinct from public.dispatch_viewer_session() then
        select case when not coalesce(%[2]s, false) then '%[3]s' end into mark from public.agent_sessions held where held.id = conversation;
        if not found and conversation is distinct from writer_session then mark := '%[4]s'; end if;
    end if;
    if project_key is null and conversation is not null and mark is null and (stored_origin is null or stored_origin = 'conversation') then
        select held.project_key into project_key from public.agent_sessions held
        where held.id = conversation and held.placed_by_broker;
        from_conversation := project_key is not null;
    end if;
    if recipient_decided then
        recipient_project := decided_project;
        recipient_person := decided_person;
    elsif recipient is not null then
        select named.recipient_project, named.recipient_person into recipient_project, recipient_person
        from public.dispatch_recipient_keys(recipient, false) named;
    end if;
    if project_key is null and recipient_project is not null then writer_origin := 'recipient'; end if;
    project_key := coalesce(project_key, recipient_project);
    if project_key is null then
        if writer_project_known then writer_origin := 'owner'; end if;
        owner := coalesce(case actor ->> 'kind' when 'user' then 'person:' || nullif(actor ->> 'id', '') when 'session' then 'session:' || nullif(actor ->> 'id', '') end, fallback_owner, 'deployment');
        parties := array(select distinct person from unnest(array[writer_person, recipient_person, case when actor ->> 'kind' = 'user' then actor ->> 'id' end]) person where person is not null and person <> '' order by person);
        parties := array(select 'person:' || person from unnest(parties) person);
    end if;
    if mark is not null then
        writer_origin := mark || case when writer_project is null or missing_project then '' else '-credential' end;
    elsif from_conversation then
        writer_origin := 'conversation';
    elsif missing_project then
        writer_origin := 'missing-project';
    end if;
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text, text) from public;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    recipient_decided boolean, decided_project text, decided_person text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
    from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, recipient_decided, decided_project, decided_person, null::text);
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text) from public;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text, stored_origin text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    decided_project text;
    decided_person text;
begin
    if recipient is not null then
        select named.recipient_project, named.recipient_person into decided_project, decided_person
        from public.dispatch_recipient_keys(recipient, true) named;
    end if;
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
    from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, true, decided_project, decided_person, stored_origin);
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, text) to dispatch_app;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
    from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, null::text);
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;

create function public.dispatch_title_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text, stored_origin text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if coalesce(recorded, false) or coalesce(jsonb_typeof(actor) = 'object', false) then
        select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
        from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, stored_origin);
    else
        owner := fallback_owner;
        parties := '{}'::text[];
        writer_project_known := false;
        writer_origin := 'unknown';
    end if;
end
$$;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text) to dispatch_app;

create function public.dispatch_title_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
    from public.dispatch_title_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, null::text);
end
$$;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;
`
