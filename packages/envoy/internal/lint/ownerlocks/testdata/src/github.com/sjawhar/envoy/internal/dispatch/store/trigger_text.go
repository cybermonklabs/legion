package store // want `^ownerlocks: internal/dispatch/store/trigger_text\.go goneFunction is in ownerlocks\.TriggerLocks, but the rule finds no lock of an owner's row there that its entry "function public\.gone\(" names: drop the entry, or name the text the lock moved to$`

import "strings"

const revisionsFunctionSQL = `create or replace function public.artifacts_revisions() returns trigger language plpgsql as $$ begin if tg_op = 'DELETE' then perform 1 from public.issues source where source.key = old.issue_key for key share; end if; return null; end $$;` // allowed: its entry names the trigger function, which takes one for key share

const pairFunctionsSQL = `create function public.recompute_pair(p_key text) returns void language plpgsql as $$ begin insert into public.pairs select issue.key from public.issues issue where issue.key = p_key for key share of issue; end $$; create function public.pair_inserted() returns trigger language plpgsql as $$ begin insert into public.pairs select issue.key from public.issues issue where issue.key = new.issue_key for key share of issue; return null; end $$;` // allowed: one entry names each function

// TriggerSQL writes the trigger functions for a migration.
func TriggerSQL() string {
	var body strings.Builder
	body.WriteString("-- The trigger functions.\n" + revisionsFunctionSQL) // allowed: its entry names the trigger function
	return body.String()
}

const unlistedFunction = `create function public.unlisted() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;` // want `^ownerlocks: the statement in unlistedFunction takes a row lock on issues, artifacts, projects outside the owner lock's own owner-row locks .*, and no entry of ownerlocks\.TriggerLocks names it$`

const partlyListed = `create function public.listed() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$; create function public.not_listed() returns trigger language plpgsql as $$ begin perform 1 from public.artifacts p for key share; return null; end $$;` // want `^ownerlocks: the statement in partlyListed takes a row lock on .*: "create function public\.not_listed\(\) .*, and no entry of ownerlocks\.TriggerLocks names it$`

const strongerLock = `create function public.stronger() returns trigger language plpgsql as $$ begin perform 1 from public.issues p where p.key = new.issue_key for update; return null; end $$;` // want `^ownerlocks: the statement in strongerLock locks a row of issues, artifacts, projects, asks at the update level, .*, and its entry of ownerlocks\.TriggerLocks does not hold: its lock is not perform 1 from … held where held\.ctid = new\.ctid for update$`

const shareLock = `create function public.shared() returns trigger language plpgsql as $$ begin perform 1 from public.issues p where p.key = new.issue_key for share; return null; end $$;` // want `^ownerlocks: the statement in shareLock takes a row lock on .*, and its entry of ownerlocks\.TriggerLocks does not hold: its lock is not a for key share$`

func sentTrigger(query func(string, ...any)) {
	query(`create function public.sent() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;`) // want `^ownerlocks: the statement in sentTrigger takes a row lock on .*, and its entry of ownerlocks\.TriggerLocks does not hold: Go can send it: sentTrigger passes it to query$`
}

const renamedFunction = `create function public.new_name() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$;` // want `^ownerlocks: the statement in renamedFunction takes a row lock on .*, and no entry of ownerlocks\.TriggerLocks names it$` `^ownerlocks: internal/dispatch/store/trigger_text\.go renamedFunction is in ownerlocks\.TriggerLocks, but the rule finds no lock of an owner's row there that its entry "function public\.old_name\(" names`

const ordinaryStatement = `select 1 from public.issues p where p.key = $1 for key share` // want `^ownerlocks: the statement in ordinaryStatement takes a row lock on .*, and its entry of ownerlocks\.TriggerLocks does not hold: it is not the text of a trigger function$`

const twoFunctionsNamed = `create function public.first() returns trigger language plpgsql as $$ begin perform 1 from public.issues p for key share; return null; end $$; create function public.second() returns trigger language plpgsql as $$ begin perform 1 from public.artifacts p for key share; return null; end $$;` // want `^ownerlocks: internal/dispatch/store/trigger_text\.go twoFunctionsNamed's entry "for key share" in ownerlocks\.TriggerLocks names 2 locks: make it name one$`
