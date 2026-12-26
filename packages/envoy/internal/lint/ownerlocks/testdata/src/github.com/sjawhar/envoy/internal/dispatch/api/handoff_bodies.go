// Package api holds the statements that lock an owner table's row, each refused or allowed.
package api

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// handoffIssue is the plant: an issue's row locked at the update level in a handoff's read.
func handoffIssue(query func(string, ...any)) {
	query(`select key from issues where key = $1 for update`) // want `^ownerlocks: the statement in handoffIssue locks a row of issues, artifacts, projects, asks at the update level, which the room lock's rule refuses: "select key from issues where key = \$1 for update"`
}

// lockIssue is one statement declared as a constant: its name and its value fold to the same
// statement, which is one offence, reported at the name.
const lockIssue = "select key from issues where key = $1 for update" // want `^ownerlocks: the statement in lockIssue locks a row of`

// issuesHead is a statement's head another statement is built on.
const issuesHead = "select key from issues where key = $1"

func shapes(query func(string, ...any)) {
	query("select id from asks where id = $1 for update")                              // want `^ownerlocks: the statement in shapes locks a row of`
	query("select id from asks where id = $1 for share")                               // allowed: asks are outside the owner-row rule
	query("select id from artifacts where id = $1 for key share")                      // want `^ownerlocks: the statement in shapes takes a row lock on issues, artifacts, projects outside the owner lock's own owner-row locks`
	query("select key from projects where key = $1 FOR NO KEY\n\tUPDATE")              // want `^ownerlocks: the statement in shapes takes a row lock on`
	query(issuesHead + " for no key update")                                           // want `^ownerlocks: the statement in shapes takes a row lock on`
	query("select id from artifacts a join " + docs.Projects + " p on true for share") // want `^ownerlocks: the statement in shapes takes a row lock on`
	query("select id from message_deliveries where id = $1 for update")                // allowed: no owner table
	query("select key from issues where key = $1")                                     // allowed: no row lock
	query("select key from issues " + strings.Join([]string{"for", "update"}, " "))    // want `^ownerlocks: the statement in shapes locks a row of`
	query("select key from projects for" + strings.Join([]string{"update"}, ""))       // want `^ownerlocks: the statement in shapes locks a row of`
	query("select key from issues " + strings.Join([]string{"for", "update"}, " "))    // allowed: the same statement in the same function is one offence, reported once above
	query("select key from issues " + strings.Repeat("for up", 1) + "date")            // allowed: a keyword split mid-word inside an unresolved operand never forms
	query("select id from artifacts where id = $1 for update")                         // want `^ownerlocks: the statement in shapes locks a row of`
	query("select d.id from message_deliveries d join issues i on true for share of d")
	query("select d.id from message_deliveries d join issues i on true for share of i") // want `^ownerlocks: the statement in shapes takes a row lock on`
	query("select id from " + pick("issues", "notes") + " where id = $1 for share")     // want `^ownerlocks: the statement in shapes takes a row lock on`
}

// pick is an operand the fold cannot resolve: the literals within it fill its gap.
func pick(table, other string) string { return other }

// rowLock is the rule's own pattern, its words apart by \s+.
var rowLock = regexp.MustCompile(`\bfor\s+(?:update|share)\b.*\bissues\b`) // allowed: the pattern folds to no lock clause

func eventLockTargets(query func(string, ...any)) {
	query(`select e.id from events e where exists (select from artifacts a where a.id = e.artifact_id) for key share of e`)
	query(`select e.id from events e where exists (select from artifacts a where a.id = e.artifact_id) for key share`)
	query(`select e.id from events e join artifacts a on a.id = e.artifact_id for key share of e`)
	query(`select e.id from events e join artifacts a on a.id = e.artifact_id for key share of a`)                                             // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select e.id from events e join artifacts a on a.id = e.artifact_id for key share of e, a`)                                          // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select e.id from events e join artifacts a on a.id = e.artifact_id for key share`)                                                  // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select e.id from events e where exists (select from artifacts a where a.id = e.artifact_id for key share of a) for key share of e`) // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select e.id from events e where exists (select from artifacts e where e.id = $1 for share) for key share of e`)                     // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select e.id from events e join artifacts a on true for update of e for share of a`)                                                 // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select e.id from events e join artifacts a on true for update of a`)                                                                // want `^ownerlocks: the statement in eventLockTargets locks a row of`
	query(`select from artifacts; select e.id from events e for key share of e`)
	query(`select from artifacts; select e.id from events e for key share of e; select from projects for share`) // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select "E".id from "public"."events" "E" where exists (select from "public"."artifacts" "A") for key share of "E"`)
	query(`select "A".id from "public"."artifacts" "A" for key share of "A"`)                        // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`SELECT a.id FROM public.ARTIFACTS a FOR KEY SHARE OF a`)                                  // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select e.id from events e, public.artifacts a where a.id = e.artifact_id for share of a`) // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select from private.artifacts for key share`)                                             // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
	query(`select from "ARTIFACTS" for share`)                                                       // want `^ownerlocks: the statement in eventLockTargets takes a row lock on`
}

func uncertainLockTargets(query func(string, ...any)) {
	query(`select e.id from events e where exists (select from artifacts a) for key share of missing`)                                         // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from events e join (select from artifacts) a on true for key share of e`)                                               // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`with events as (select from artifacts) select from events e for key share of e`)                                                    // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from events e where exists (with events as (select from artifacts) select from events e for share) for key share of e`) // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from (events e join artifacts a on true) joined for key share of joined`)                                               // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from events e where exists (select from artifacts) for key share of e invalid`)                                         // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from events e where exists (select from artifacts) for key share of e ` + strings.Join(nil, ""))                        // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`from artifacts where id = $1 for key share`)                                                                                        // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from events e, artifacts e for share of e`)                                                                             // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from events e where exists (select from artifacts) for share of events`)                                                // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query(`select e.id from "%s" e where exists (select from artifacts) for key share of e`)                                                   // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
	query("select from events; \x00 select from artifacts for share")                                                                          // want `^ownerlocks: the statement in uncertainLockTargets takes a row lock on`
}

func storedOwnerLocks(query func(string, ...any)) {
	query(`create function owner_probe() returns void language sql as $$ select from artifacts for key share $$`) // want `^ownerlocks: the statement in storedOwnerLocks takes a row lock on`
	query(`do $$ begin perform 1 from projects for share; end $$`)                                                // want `^ownerlocks: the statement in storedOwnerLocks takes a row lock on`
	query(`declare owner_cursor cursor for select from artifacts for share`)                                      // want `^ownerlocks: the statement in storedOwnerLocks takes a row lock on`
	query(`create table owner_probe (id int); select from artifacts for share`)                                   // want `^ownerlocks: the statement in storedOwnerLocks takes a row lock on`
}

func commentedOwnerLocks(query func(string, ...any)) {
	query("-- unrelated leading comment\nselect from artifacts for key share") // want `^ownerlocks: the statement in commentedOwnerLocks takes a row lock on`
	query("-- select from projects for update")                                // want `^ownerlocks: the statement in commentedOwnerLocks locks a row of`
	query("/* select from artifacts for share */")                             // want `^ownerlocks: the statement in commentedOwnerLocks takes a row lock on`
}

const eventOwnerRead = `select e.id from events e where exists (select from artifacts a where a.id = e.artifact_id) for share of e`

func performedLocks(build func(string, ...any)) {
	build(`perform 1 from public.events p where p.id = new.event_id for key share;
if (tg_op = 'INSERT' or copy_replacing) and not exists (select from public.events p where p.id = new.event_id and
  (p.issue_key = new.issue_key or (p.issue_key is null and exists (select from public.artifacts a where a.id = p.artifact_id and a.issue_key = new.issue_key)))) then
  raise exception 'the undelivered note source is missing or belongs to another issue' using errcode = 'foreign_key_violation';
end if;`)
	build(`perform e.id from events e join artifacts a on true for key share of e;`)
	build(`perform 1 from public.artifacts a where a.id = new.artifact_id for key share; if not found then raise exception 'no source'; end if;`)         // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from public.artifacts a where a.id = new.artifact_id for update; if not found then raise exception 'no source'; end if;`)            // want `^ownerlocks: the statement in performedLocks locks a row of`
	build(`perform 1 from events e join artifacts a on true for key share of a; if not found then raise exception 'no source'; end if;`)                  // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from events e where exists (select from artifacts for share) for key share;`)                                                        // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from events e for key share; perform 1 from artifacts a for share;`)                                                                 // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from events e for key share; if found then perform 1 from artifacts a for share; end if;`)                                           // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from events e for key share; select from artifacts for share;`)                                                                      // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from events e for key share; do $$ begin perform 1 from artifacts for share; end $$;`)                                               // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from events e for key share; create function owner_probe() returns void language sql as $$ select from artifacts for key share $$;`) // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from events e for key share; execute 'select from artifacts for ' || 'share';`)                                                      // want `^ownerlocks: the statement in performedLocks takes a row lock on`
	build(`perform 1 from "%s" e for key share; if exists (select from artifacts) then return null; end if;`)                                             // want `^ownerlocks: the statement in performedLocks takes a row lock on`
}

func dynamicEventLocks(query func(string, ...any), complete string) {
	query(`select id, (` + complete + `) is true, exists (select from artifacts a where a.id = events.artifact_id) from events for key share nowait`) // want `^ownerlocks: the statement in dynamicEventLocks takes a row lock on`
}
