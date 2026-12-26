package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// SessionLockNamespace and OwnerLockNamespace are the classes of two advisory locks.
const (
	SessionLockNamespace int32 = 0x53455353
	OwnerLockNamespace   int32 = 0x4F574E52
)

func stampSessionSteps(sql *strings.Builder, when, names, id string) {
	fmt.Fprintf(sql, "if (%s) and (%s) then\n  perform 1 from public.agent_sessions named where named.id = %s for key share;\n  if not found then\n    perform pg_advisory_xact_lock_shared(%d, hashtext(%s));\n  end if;\nend if;\n", when, names, id, SessionLockNamespace, id) // allowed: the look for the session's row, and the shared lock on its id where there is none
}

func firstUseTrigger(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.first_use() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock(%d, hashtext(new.id)); end if; return new; end $$; create trigger first_use before insert on public.agent_sessions for each row execute function public.first_use();`, SessionLockNamespace) // allowed: the lock on the id of a session that has no row
}

func sharedOnAnotherID(sql *strings.Builder, id, other string) {
	fmt.Fprintf(sql, `perform 1 from public.agent_sessions named where named.id = %s for key share; if not found then perform pg_advisory_xact_lock_shared(%d, hashtext(%s)); end if;`, id, SessionLockNamespace, other) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedOnAnotherID is in lockwaits\.Exemptions as .* but it locks another id than the one it looked for: `
}

func sharedInAnotherClass(sql *strings.Builder) {
	fmt.Fprintf(sql, `perform 1 from public.agent_sessions named where named.id = new.session_id for key share; if not found then perform pg_advisory_xact_lock_shared(%d, hashtext(new.session_id)); end if;`, OwnerLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedInAnotherClass is in lockwaits\.Exemptions as the one shared lock on the id of a session with no row, in a trigger function that a migration installs, but its lock is not in the class SessionLockNamespace: `
}

func sharedWithOneInteger(sql *strings.Builder) {
	sql.WriteString(`perform 1 from public.agent_sessions named where named.id = new.session_id for key share; if not found then perform pg_advisory_xact_lock_shared(hashtext(new.session_id)); end if;`) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedWithOneInteger is in lockwaits\.Exemptions as .* but its lock is not the shared one on a class and a session's id: `
}

func exclusiveInAStamp(sql *strings.Builder) {
	fmt.Fprintf(sql, `perform 1 from public.agent_sessions named where named.id = new.session_id for key share; if not found then perform pg_advisory_xact_lock(%d, hashtext(new.session_id)); end if;`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go exclusiveInAStamp is in lockwaits\.Exemptions as .* but its lock is not the shared one on a class and a session's id: `
}

func sharedWithNoLook(sql *strings.Builder) {
	fmt.Fprintf(sql, `if not found then perform pg_advisory_xact_lock_shared(%d, hashtext(new.session_id)); end if;`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedWithNoLook is in lockwaits\.Exemptions as .* but it does not follow a for key share look that found no agent_sessions row: `
}

func sharedAfterAnotherTablesLook(sql *strings.Builder) {
	fmt.Fprintf(sql, `perform 1 from public.asks named where named.id = new.ask_id for key share; if not found then perform pg_advisory_xact_lock_shared(%d, hashtext(new.session_id)); end if;`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedAfterAnotherTablesLook is in lockwaits\.Exemptions as .* but it does not follow a for key share look that found no agent_sessions row: `
}

func sharedForEverySession(sql *strings.Builder) {
	fmt.Fprintf(sql, `perform 1 from public.agent_sessions named where named.id = new.session_id for key share; perform pg_advisory_xact_lock_shared(%d, hashtext(new.session_id));`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedForEverySession is in lockwaits\.Exemptions as .* but it does not follow a for key share look that found no agent_sessions row: `
}

func sharedTwice(sql *strings.Builder) {
	fmt.Fprintf(sql, `perform 1 from public.agent_sessions named where named.id = new.session_id for key share; if not found then perform pg_advisory_xact_lock_shared(%d, hashtext(new.session_id)); perform pg_advisory_xact_lock_shared(%d, hashtext(new.other_id)); end if;`, SessionLockNamespace, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedTwice takes a lock that waits, .* no entry of its location in lockwaits\.Exemptions names it: perform pg_advisory_xact_lock_shared\(%d, hashtext\(new\.other_id\)\)` `^lockwaits: internal/dispatch/store/session_trigger\.go sharedTwice is in lockwaits\.Exemptions as .* but the text takes 3 locks that wait: `
}

func sharedThenSent(ctx context.Context, tx pgx.Tx) error {
	var sql strings.Builder
	fmt.Fprintf(&sql, `perform 1 from public.agent_sessions named where named.id = new.session_id for key share; if not found then perform pg_advisory_xact_lock_shared(%d, hashtext(new.session_id)); end if;`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedThenSent is in lockwaits\.Exemptions as the one shared lock .* but Go can send it: sharedThenSent passes it to tx\.Exec: ` `^lockwaits: internal/dispatch/store/session_trigger\.go sharedThenSent is in lockwaits\.Exemptions as the one for key share .* but Go can send it: sharedThenSent passes it to tx\.Exec: `
	_, err := tx.Exec(ctx, sql.String())
	return err
}

func firstUseInAnotherClass(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.other_class() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock(%d, hashtext(new.id)); end if; return new; end $$; create trigger other_class before insert on public.agent_sessions for each row execute function public.other_class();`, OwnerLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go firstUseInAnotherClass is in lockwaits\.Exemptions as the one lock on the id of a session with no row, in a before insert trigger of agent_sessions that a migration installs, but its lock is not in the class SessionLockNamespace: `
}

func firstUseForEverySession(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.unguarded() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(%d, hashtext(new.id)); return new; end $$; create trigger unguarded before insert on public.agent_sessions for each row execute function public.unguarded();`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go firstUseForEverySession is in lockwaits\.Exemptions as .* but its lock is not the one on a class and new\.id, only where agent_sessions holds no row of it: `
}

func sharedFirstUse(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.shared_first() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock_shared(%d, hashtext(new.id)); end if; return new; end $$; create trigger shared_first before insert on public.agent_sessions for each row execute function public.shared_first();`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go sharedFirstUse is in lockwaits\.Exemptions as .* but its lock is not the one on a class and new\.id, only where agent_sessions holds no row of it: `
}

func firstUseAfterTheInsert(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.after_first() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock(%d, hashtext(new.id)); end if; return new; end $$; create trigger after_first after insert on public.agent_sessions for each row execute function public.after_first();`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go firstUseAfterTheInsert is in lockwaits\.Exemptions as .* but the same text does not fire the function only before an insert into agent_sessions: `
}

func firstUseOnUpdates(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.on_updates() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock(%d, hashtext(new.id)); end if; return new; end $$; create trigger on_updates before insert or update on public.agent_sessions for each row execute function public.on_updates();`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go firstUseOnUpdates is in lockwaits\.Exemptions as .* but the same text does not fire the function only before an insert into agent_sessions: `
}

func firstUseOfAnotherTable(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.of_messages() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock(%d, hashtext(new.id)); end if; return new; end $$; create trigger of_messages before insert on public.messages for each row execute function public.of_messages();`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go firstUseOfAnotherTable is in lockwaits\.Exemptions as .* but the same text does not fire the function only before an insert into agent_sessions: `
}

func firstUseWithASecondLock(sql *strings.Builder) {
	fmt.Fprintf(sql, `create function public.second_lock() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock(%d, hashtext(new.id)); end if; perform 1 from public.asks p for key share; return new; end $$; create trigger second_lock before insert on public.agent_sessions for each row execute function public.second_lock();`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go firstUseWithASecondLock is in lockwaits\.Exemptions as .* but the text takes 2 locks that wait: `
}

func firstUseThenSent(b *pgx.Batch) {
	var sql strings.Builder
	fmt.Fprintf(&sql, `create function public.sent_first() returns trigger language plpgsql as $$ begin if not exists (select from public.agent_sessions held where held.id = new.id) then perform pg_advisory_xact_lock(%d, hashtext(new.id)); end if; return new; end $$; create trigger sent_first before insert on public.agent_sessions for each row execute function public.sent_first();`, SessionLockNamespace) // want `^lockwaits: internal/dispatch/store/session_trigger\.go firstUseThenSent is in lockwaits\.Exemptions as .* but Go can send it: firstUseThenSent passes it to b\.Queue: `
	b.Queue(sql.String())
}
