package store

func liveRowSecuritySourceGuard(name string, table RowSecurityTable) string {
	if name == "outbox_role_undelivered_notes" && table.Activated {
		return `perform 1 from public.events p where p.id = new.event_id for key share;
if (tg_op = 'INSERT' or copy_replacing) and not exists (select from public.events p where p.id = new.event_id and
  (p.issue_key = new.issue_key or (p.issue_key is null and exists (select from public.artifacts a where a.id = p.artifact_id and a.issue_key = new.issue_key)))) then
  raise exception 'the undelivered note source is missing or belongs to another issue' using errcode = 'foreign_key_violation';
end if;
`
	}
	return ""
}

func performTargets(query func(string, ...any)) {
	query(`perform 1 from events e join artifacts a on a.id = e.artifact_id for key share of e;`)
	query(`perform 1 from events e join artifacts a on a.id = e.artifact_id for key share of a;`)                    // want `^ownerlocks: the statement in performTargets takes a row lock on`
	query(`perform 1 from events e join artifacts a on a.id = e.artifact_id for key share;`)                         // want `^ownerlocks: the statement in performTargets takes a row lock on`
	query(`perform 1 from events where exists (select from artifacts for share) for key share;`)                     // want `^ownerlocks: the statement in performTargets takes a row lock on`
	query(`perform 1 from events for key share; perform 1 from asks for update;`)                                    // want `^ownerlocks: the statement in performTargets locks a row of`
	query(`perform 1 from events for key share; if exists (select from artifacts for share) then end if;`)           // want `^ownerlocks: the statement in performTargets takes a row lock on`
	query(`perform 1 from events for key share; if found then perform 1 from issues for share; end if;`)             // want `^ownerlocks: the statement in performTargets takes a row lock on`
	query(`perform 1 from events for key share; raise exception using detail = (select key from issues for share);`) // want `^ownerlocks: the statement in performTargets takes a row lock on`
}

func unreadPerform(query func(string, ...any)) {
	query(`perform 1 from events for key share; select from artifacts for share;`)                                                        // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`select from artifacts for share; perform 1 from events for key share;`)                                                        // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; execute format_lock('artifacts');`)                                                       // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform send_sql('select from artifacts for share');`)                                                                         // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform send_sql($q$select from artifacts for share$q$);`)                                                                     // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; -- artifacts`)                                                                            // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; if found then null; else delete from artifacts; end if;`)                                 // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; begin perform 1 from artifacts; end;`)                                                    // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; exception when others then perform 1 from artifacts for share;`)                          // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; end; begin perform 1 from artifacts for share;`)                                          // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; end $ownerlocks_fragment$; select from artifacts for share;`)                             // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events where exists (select from artifacts) for key share`)                                                     // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from public.%s where exists (select from artifacts) for key share;`)                                                 // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`create function f() returns void language plpgsql as $$ begin perform 1 from events, artifacts for share of events; end $$`)   // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`do $$ begin perform 1 from events where exists (select from artifacts) for key share; end $$`)                                 // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events where exists (with held as (select from artifacts for share) select from held) for key share;`)          // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; if exists (select from artifacts) then return new; end if;`)                              // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
	query(`perform 1 from events for key share; if exists (select from artifacts) then raise exception 'missing'; end if; ` + pickTail()) // want `^ownerlocks: the statement in unreadPerform takes a row lock on`
}

func pickTail() string { return opaqueText() }
