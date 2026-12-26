package store

import (
	"fmt"
	"slices"
)

// viewerAbsent holds for the server's own write, and for a write by a build that sets no viewer.
const viewerAbsent = "nullif(current_setting('dispatch.viewer_open', true), '') is null"

// recipientDecisionColumns follow recipient_project on a table with a Recipient. A null recipient_decided leaves the
// recipient to be read from its address; a true one says that recipient_project and recipient_person are all it gives.
var recipientDecisionColumns = []RowSecurityColumn{{"recipient_person", "text"}, {"recipient_decided", "boolean"}}

func (t RowSecurityTable) decidesRecipient() bool {
	return t.Recipient != "" && !t.recipientDecisionsBefore
}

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
		return fmt.Sprintf("  select named.recipient_project, named.recipient_person into new.recipient_project, new.recipient_person from public.dispatch_recipient_keys((%s)::text, %t) named;\n", t.Recipient, seenByViewer)
	}
	return "if tg_op = 'INSERT' or " + changedColumns(addressed) + " then\n" + decide(true) +
		"elsif old.recipient_decided then\n  new.recipient_project := old.recipient_project;\n  new.recipient_person := old.recipient_person;\nelse\n" + decide(false) +
		"end if;\nnew.recipient_decided := true;\n", nil
}

func writerKeysSQL(classes RowSecurityList) (string, error) {
	seen, err := RowSecurityPredicate(classes, "agent_sessions", "held", requestRowViewer)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(writerKeysText, viewerAbsent, seen), nil
}

const writerKeysText = `-- Content writers retain the writing credential's project and person without treating a session name as a person.
-- A session gives a message its project and person only where the message's writer may read that session.
-- Nullable protection columns and trigger maintenance leave earlier writers compatible; committed fills handle stored rows.
create function public.dispatch_recipient_keys(recipient text, seen_by_viewer boolean, out recipient_project text, out recipient_person text)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if recipient like 'session:%%' then
        select case when held.placed_by_broker or held.person is not null then held.project_key end,
            public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before)
        into recipient_project, recipient_person from public.agent_sessions held
        where held.id = substring(recipient from 9) and (not seen_by_viewer or %[1]s or %[2]s);
    elsif recipient like 'person:%%' then
        recipient_person := substring(recipient from 8);
    end if;
end
$$;
revoke all on function public.dispatch_recipient_keys(text, boolean) from public;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    recipient_decided boolean, decided_project text, decided_person text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    writer_session text;
    recipient_person text;
    writer_person text;
begin
    writer_session := coalesce(case when actor ->> 'kind' = 'session' then actor ->> 'id' else actor -> 'act' ->> 'session' end,
        case when fallback_owner like 'session:%%' then substring(fallback_owner from 9) end);
    writer_person := case when recorded then held_person when actor ->> 'kind' = 'user' then actor ->> 'id' end;
    writer_project := case when recorded then held_project else nullif(actor ->> 'project', '') end;
    writer_project_known := recorded or coalesce(jsonb_typeof(actor) = 'object', false);
    writer_origin := case when recorded then 'credential' when writer_project_known then 'legacy-actor' else 'unknown' end;
    project_key := writer_project;
    if project_key is null and writer_session is not null then
        select held.project_key into project_key from public.agent_sessions held
        where held.id = writer_session and held.placed_by_broker;
        if project_key is not null then writer_origin := 'broker-session'; end if;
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
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text) from public;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    decided_project text;
    decided_person text;
begin
    if recipient is not null then
        select named.recipient_project, named.recipient_person into decided_project, decided_person
        from public.dispatch_recipient_keys(recipient, true) named;
    end if;
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
    from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, true, decided_project, decided_person);
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;

create function public.dispatch_title_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if coalesce(recorded, false) or coalesce(jsonb_typeof(actor) = 'object', false) then
        select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
        from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient);
    else
        owner := fallback_owner;
        parties := '{}'::text[];
        writer_project_known := false;
        writer_origin := 'unknown';
    end if;
end
$$;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;
`
