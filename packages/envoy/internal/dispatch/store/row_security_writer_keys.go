package store

import (
	"fmt"
	"slices"
	"strings"
)

const viewerAbsent = "nullif(current_setting('dispatch.viewer_open', true), '') is null"

var recipientDecisionColumns = []RowSecurityColumn{{"recipient_person", "text"}, {"recipient_decided", "text"}}

func recordsRecipientDecision(table RowSecurityTable, column string) bool {
	return table.Recipient != "" && (column == "recipient_project" ||
		slices.ContainsFunc(recipientDecisionColumns, func(held RowSecurityColumn) bool { return held.Name == column }))
}

func (t RowSecurityTable) recipientDecisionSQL() (string, error) {
	addressed, err := columnsRead(t.Recipient, "t")
	if err != nil {
		return "", err
	}
	decide := func(seenByViewer bool) string {
		return fmt.Sprintf("  select named.recipient_project, named.recipient_person, named.recipient_sight, named.awaited into new.recipient_project, new.recipient_person, new.recipient_decided, recipient_awaited from public.dispatch_recipient_keys((%s)::text, %t) named;\n", t.Recipient, seenByViewer)
	}
	return "if tg_op = 'INSERT' or " + changedColumns(addressed) + " then\n" + decide(true) + t.unseenRecipientStep() +
		"elsif old.recipient_decided is not null then\n  new.recipient_project := old.recipient_project;\n  new.recipient_person := old.recipient_person;\n  new.recipient_decided := old.recipient_decided;\nelse\n" + decide(false) +
		"end if;\n", nil
}

func writerKeysSQL(classes RowSecurityList) (string, error) {
	writer := requestRowViewer
	writer.AllPublic = ""
	seen, err := RowSecurityPredicate(classes, "agent_sessions", "held", writer)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(writerKeysText, viewerAbsent, seen, UnseenSessionOrigin, AbsentSessionOrigin,
		RecipientSeen, RecipientUnseen, RecipientAbsent), nil
}

func outsideFill(name string) string {
	return "current_setting('" + keyFillTable + "', true) is distinct from '" + name + "'"
}

func beforeFill(name string) string {
	return "not exists (select from public.key_fills fill where fill.table_name = '" + name + "' and fill.started_at is not null)"
}

const (
	errorChanged       = "(tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author)"
	errorAuthorSession = "case when new.error_author ->> 'kind' = 'session' then new.error_author ->> 'id' end"
	errorAuthorProject = "(select p.key from public.projects p where p.key = coalesce(case when " + errorChanged + " then public.dispatch_viewer_project() end, new.error_author ->> 'project'))"
	answerChanged      = "(tg_op = 'INSERT' or new.agent_answer is distinct from old.agent_answer)"
	answerProject      = "(select p.key from public.projects p where p.key = case when " + answerChanged + " then public.dispatch_viewer_project() end)"
)

var (
	errorAuthorStep  = textAuthorStep("new.error", errorChanged, errorAuthorProject, errorAuthorSession, "error_project", "awaited")
	answerAuthorStep = textAuthorStep("new.agent_answer", answerChanged, answerProject, "new.writer", "answer_project", "answer_awaited")
)

func textAuthorStep(text, changed, credential, session, project, awaited string) string {
	return "if " + text + " is not null and (was_unfilled or " + changed + ") then\n" +
		"  select coalesce(credential.project, case when held.placed_by_broker then held.project_key end), coalesce(credential.project is null and named.id <> '' and held.project_key is null, false)\n" +
		"  into " + project + ", " + awaited + " from (select " + credential + " as project) credential\n" +
		"  cross join (select " + session + " as id) named left join public.agent_sessions held on held.id = named.id;\n" +
		"  new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(" + project + ", '')]) project where project is distinct from ''), '{}');\n  t := new;\nend if;\n"
}

func (l RowSecurityList) awaitedTextAuthorStep(name, awaited string) string {
	return "if " + awaited + " and " + outsideFill(name) + " then\n  if " + beforeFill(name) + " then\n    new." + l[name].TargetColumn() + " := null;\n  end if;\nend if;\n"
}

func (l RowSecurityList) awaitedSessionStep(name, owner string) string {
	table := l[name]
	empty := []string{table.KeyColumn(), "writer_decides"}
	if l.HoldsOwner(name) {
		empty = append(empty, table.OwnerColumn(), table.PartiesColumn())
	}
	if table.Recipient != "" {
		empty = append(empty, "recipient_project")
		for _, column := range recipientDecisionColumns {
			empty = append(empty, column.Name)
		}
	}
	var step strings.Builder
	fmt.Fprintf(&step, "if awaited and (new.%s is null or new.writer_decides) and %s then\n  if %s then\n", table.KeyColumn(), outsideFill(name), beforeFill(name))
	for _, column := range empty {
		fmt.Fprintf(&step, "    new.%s := null;\n", column)
	}
	if owner != "" {
		fmt.Fprintf(&step, "    if (%s)::text like 'session:_%%' then new.writer_origin := 'conversation'; end if;\n", owner)
	}
	step.WriteString("  end if;\nend if;\n")
	return step.String()
}

// UnseenSessionOrigin is the writer_origin of a row that its writer addressed to the conversation of a session that the
// writer may not see, on a credential that gave the row no project. The row stays the writer's own, and the readers of
// that session do not get it as part of the conversation.
const UnseenSessionOrigin = "unseen-session"

const writerKeysText = `-- Content writers retain the writing credential's project and person without treating a session name as a person.
-- A session gives a message its project and person only where the message's writer may read that session, and a file of
-- its conversation its project on the same condition. A project that no broker's token gave comes from the session's one
-- user, so it counts only while the session's history proves that user. recipient_sight and writer_origin also keep
-- whether the writer could read the session, or Dispatch held none by that id, for every later stamp of the row. A proof
-- of the session counts as sight of it, and a name in the actor does not.
-- Nullable protection columns and trigger maintenance leave earlier writers compatible; committed fills handle stored rows.
create function public.dispatch_recipient_keys(recipient text, seen_by_viewer boolean, out recipient_project text, out recipient_person text,
    out recipient_sight text, out awaited boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    recipient_sight := '%[5]s';
    awaited := false;
    if recipient like 'session:%%' then
        select case when place.seen and (held.placed_by_broker or reader.person is not null) then held.project_key end,
            case when place.seen then reader.person end,
            case when place.seen or held.id is not distinct from public.dispatch_viewer_session() then '%[5]s' else '%[6]s' end,
            held.project_key is null
        into recipient_project, recipient_person, recipient_sight, awaited from public.agent_sessions held
        cross join lateral (select public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) as person) reader
        cross join lateral (select coalesce(not seen_by_viewer or %[1]s or %[2]s, false) as seen) place
        where held.id = substring(recipient from 9);
        if not found then
            recipient_sight := case when not seen_by_viewer or %[1]s then '%[5]s' else '%[7]s' end;
            awaited := recipient <> 'session:';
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
    out writer_project_known boolean, out writer_origin text, out recipient_project text, out awaited boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    writer_session text;
    conversation text;
    from_conversation boolean := false;
    mark text := case when stored_origin in ('%[3]s', '%[4]s') then stored_origin end;
    -- A person's own token writes as a session that has no id and names the person as its owner.
    actor_person text := case when actor ->> 'kind' = 'user' then actor ->> 'id' when actor ->> 'kind' = 'session' and coalesce(actor ->> 'id', '') = '' then actor ->> 'owner' end;
    recipient_person text;
    writer_person text;
    missing_project boolean := false;
    recipient_awaited boolean := false;
begin
    awaited := false;
    writer_session := case when actor ->> 'kind' = 'session' then actor ->> 'id' else actor -> 'act' ->> 'session' end;
    conversation := case when fallback_owner like 'session:%%' then substring(fallback_owner from 9) end;
    writer_person := case when recorded then held_person else actor_person end;
    writer_project := case when recorded then held_project else nullif(actor ->> 'project', '') end;
    writer_project_known := recorded or coalesce(jsonb_typeof(actor) = 'object', false);
    writer_origin := case when recorded then 'credential' when writer_project_known then 'legacy-actor' else 'unknown' end;
    if writer_project is not null then
        if stored_origin in ('missing-project', 'conversation') or mark is not null then
            missing_project := true;
        elsif stored_origin in ('credential', 'legacy-actor') then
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
    if project_key is null and writer_session <> '' then
        awaited := not exists (select from public.agent_sessions held where held.id = writer_session and held.project_key is not null);
    end if;
    if (writer_project is null or missing_project) and conversation is not null and stored_origin is null and recorded and conversation is distinct from public.dispatch_viewer_session() then
        select case when not coalesce(%[2]s, false) then '%[3]s' end into mark from public.agent_sessions held where held.id = conversation;
        if not found and conversation is distinct from writer_session then mark := '%[4]s'; end if;
    end if;
    if project_key is null and conversation is not null and mark is null and (stored_origin is null or stored_origin = 'conversation') then
        select held.project_key into project_key from public.agent_sessions held
        where held.id = conversation and held.placed_by_broker;
        from_conversation := project_key is not null;
    end if;
    if project_key is null and conversation <> '' and not awaited then
        awaited := not exists (select from public.agent_sessions held where held.id = conversation and held.project_key is not null);
    end if;
    if recipient_decided then
        recipient_project := decided_project;
        recipient_person := decided_person;
    elsif recipient is not null then
        select named.recipient_project, named.recipient_person, named.awaited into recipient_project, recipient_person, recipient_awaited
        from public.dispatch_recipient_keys(recipient, false) named;
    end if;
    if project_key is null and recipient_project is not null then writer_origin := 'recipient'; end if;
    project_key := coalesce(project_key, recipient_project);
    if project_key is null then
        awaited := awaited or recipient_awaited;
        if writer_project_known then writer_origin := 'owner'; end if;
        owner := coalesce('person:' || nullif(actor_person, ''), case when actor ->> 'kind' = 'session' then 'session:' || nullif(actor ->> 'id', '') end, fallback_owner, 'deployment');
        parties := array(select distinct person from unnest(array[writer_person, recipient_person, actor_person]) person where person is not null and person <> '' order by person);
        parties := array(select 'person:' || person from unnest(parties) person);
    end if;
    if mark is not null then
        writer_origin := mark;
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
    out writer_project_known boolean, out writer_origin text, out recipient_project text, out awaited boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project, awaited
    from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, recipient_decided, decided_project, decided_person, null::text);
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text) from public;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text, stored_origin text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text, out awaited boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    decided_project text;
    decided_person text;
    recipient_awaited boolean := false;
begin
    if recipient is not null then
        select named.recipient_project, named.recipient_person, named.awaited into decided_project, decided_person, recipient_awaited
        from public.dispatch_recipient_keys(recipient, true) named;
    end if;
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project, awaited
    from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, true, decided_project, decided_person, stored_origin);
    awaited := awaited or project_key is null and recipient_awaited;
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text, text) to dispatch_app;

create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text, out awaited boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project, awaited
    from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, null::text);
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;

create function public.dispatch_title_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text, stored_origin text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text, out awaited boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if coalesce(recorded, false) or coalesce(jsonb_typeof(actor) = 'object', false) then
        select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project, awaited
        from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, stored_origin);
    else
        owner := fallback_owner;
        parties := '{}'::text[];
        writer_project_known := false;
        writer_origin := 'unknown';
        awaited := fallback_owner like 'session:_%%' and not exists (select from public.agent_sessions held where held.id = substring(fallback_owner from 9) and held.project_key is not null);
    end if;
end
$$;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text) to dispatch_app;

create function public.dispatch_title_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text, out awaited boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project, awaited
    from public.dispatch_title_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient, null::text);
end
$$;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;
`
