// Command baseline makes, judges and proves the baseline of Dispatch's migration set: the file
// from which an empty database builds the schema and rows of the files it covers
// (pgmigrate.Baseline). The set can lack those files: cut then reads them from Git history, and
// stops at any other ordinary migration that main deleted. It does not stop for a file that main
// only ever held beside another file of its number: no set with two files of one number loads, so
// no server ran it. It also does not stop for a file whose work main holds under another number, if
// no database given by --recorded ran it under the old one: such a database would run it again.
//
// A file that the newest baseline covers can be gone from the set. envoy-dispatch migrate and a
// boot then refuse a database with rows in schema_migrations that lacks the version of such a file,
// or still owes its index build, before anything is changed. The refusal names the version or the
// index, and the release to run first. The runner compares versions there and no checksum, because
// it has no text to compare a recorded one with. Delete such a file once every deployed database
// records it and owes no index build of it, and name the last release that holds it in
// ReleasesWithCoveredFiles (store.go).
//
//	baseline cut [--database-url <server> --recorded <name>=<file> ...] [--calibrate] [--calibration <directory>]
//	baseline inventory --recorded <file> [--migrations <dir>] [--label <name>]
//	baseline prove --database-url <server> --repo <checkout>
//
// cut is the one way to make the next baseline. A run fetches main and the release tags from
// origin, reads from the checkout how far the cut is, takes the next step and prints what is left,
// so the same command goes on after a stop. An older copy of main would give a smaller cut, or hide
// that main changed a covered file, so a run whose fetch fails stops. The first step takes the rows
// of schema_migrations of each deployed database. The baseline covers the files of the newest
// commit of main that all of them ran, and it is proved in a scratch directory before a file of the
// checkout changes. The calibration of a cold migration that starts from the new baseline follows,
// since it measures a pushed commit.
//
// inventory judges a deployed database's schema_migrations, read as the COPY text of its version,
// name, checksum and applied_checksum, with the runner's own judgment and plan against this
// binary's embedded set or the set in --migrations (inventory.go). Where the set lacks the file of a
// row, inventory prints how the row differs from what the newest baseline names for that version,
// and does not judge it: the file can accept more texts than the baseline names.
//
// prove compares a database each baseline of this binary's set builds with one the runner of the
// commit it was cut from built, and a database the newest baseline's release migrated and this
// binary moved forward with one this binary migrated from empty; the commits are the ones each
// baseline's header pins, so the proof reads no variable. Where this set lacks a covered file that
// the release did not run, the runner of the source commit runs between the two, because this
// binary cannot apply that file (prove.go).
//
// It exits 0 when it took or printed the next step of a cut, the database is eligible or the proof
// holds; 1 on a finding: a database that is not eligible, a cut that would add no file, or a proof
// that fails; and 2 when it has no answer: a flag missing or wrong, a server it cannot reach, or a
// set or a cut it refuses. Each failure prints a line that names its cause. No line holds a
// login: only --database-url takes one, and no line prints its value.
//
// A baseline covers only files that every deployed database ran, because a file that one of them
// still lacks can need an edit, and the baseline would keep the result of the older text. So the
// source of a cut is the newest commit of main whose files all of them record, and a file that
// merged late with a low number stays out of it until a release ran it. The proof of a new baseline
// compares it with the texts of that commit, and does not see an edit that a covered file got on
// main later. So each later run on the branch names the covered files in which main changed a
// statement after that commit, and a change that alters the schema or the rows of a new database
// needs a new cut. baseline cut writes the pins, cmd/baseline/history_pins.json, from the headers of
// the baselines.
//
// guards declares the statements that a cut repeats in its baseline (guardStatements). pg_dump
// writes each row policy, and each GRANT and REVOKE on an object in the database that a clean server
// shows, with the exceptions below; the baseline repeats from the files what no dump holds, such as
// the statements that make the roles dispatch_reader, dispatch_app, dispatch_open and
// dispatch_row_limited where the server has none, those that let the server's role act as
// dispatch_app and dispatch_open, those that revoke rights from these roles, the one of
// 20261229080403_role_for_build_step_two that gives a right to dispatch_dump_reader where an
// administrator made that role, the one of 20261224031500_role_statement_timeout that gives the
// server's role its statement_timeout in the database, the one of
// 20261230125920_one_process_maintenance that gives the database its
// max_parallel_maintenance_workers, and those of 20261130131125_pull_request_texts that refuse a
// database whose encoding is not UTF8 or whose collation folds ASCII letters in another way than C.
// An entry with afterRights runs after the dumped rights; of the others, one that names a role runs
// before the baseline's first object, and one that names none after the baseline's objects and
// before those rights.
//
// So the two that revoke the rights of dispatch_reader on the tables and sequences of schema
// public run after every object and before the dumped rights, because a default right that names
// this schema opens each table to the role as it is made. Where default rights that name this
// schema (IN SCHEMA public) already open its tables to dispatch_reader, therefore, a table that a
// covered file makes after 20261224052013_dispatch_reader_columns keeps the right that they give
// in a database that the files built, and lacks it in one that the baseline built.
//
// The grants of 20261225163000_request_roles to dispatch_app on all tables and all sequences run
// before the baseline's first object, so the only tables of Dispatch that they reach are
// schema_migrations and index_build_declarations, whose rights the baseline's dump does not hold:
// the cut leaves those two tables out of it, because the runner makes them. The default rights
// that this file gives dispatch_app, and 20261229080400_open_role gives dispatch_open, are repeated
// too, after every object, because an object made after them would take rights that the files do not
// give it; the cut takes them out of the dump: pg_dump writes them FOR ROLE the role that the cut
// runs as, which another server can lack.
//
// The blocks of 20261229060001_check_scope_trigger_owners, 20261230085001_delivery_trigger_owners
// and 20261230112931_search_upkeep_function_owners refuse a server where another role holds EXECUTE
// on a trigger function of schema public, or PUBLIC holds it on one of the block's own functions.
// They stand last in the baseline that the cut writes, after the dumped rights: before them these
// functions are still open to PUBLIC. So they judge the end state: where a later covered file opens
// one of their functions, or gives a role any trigger function of schema public, the baseline
// refuses every empty database, and the proof fails.
//
// dumpedBlocks declares the statements that the cut takes without repeating them. It takes three
// forms. One is a block whose work the dump holds whole, where a repeat would do harm: the block of
// 20261228210345_dispatch_reader_task_workflow_columns could give back a right that a later covered
// file takes. One is a function or a procedure whose text holds a REVOKE, where no migration calls
// it, or where a new migration on main makes the same REVOKE outside of it and the cut comes after
// a deploy of that migration. The runner itself calls dispatch_equal_request_roles of
// 20261229080400_open_role after each run, so the function does the same work in a database that
// the baseline built. One is a REVOKE on an object that is gone under its old name in the end.
//
// refuseUnknownKinds refuses each statement of a covered file that no baseline is known to carry.
// A clean server shows nothing of a statement that acts on what a server or a deployment had
// before, or that gives a right which the default already gives, so no comparison of two
// databases there shows that a baseline lacks it. Of the statements that neither guards nor
// dumpedBlocks declares, the cut therefore takes only the kinds that carried lists, and refuses
// every other one, with its file, before it replays anything.
//
// blockHides reports whether a DO block holds what the cut does not take. Inside a DO block that
// neither guards nor dumpedBlocks declares, the cut takes one form of GRANT:
// GRANT SELECT (<columns>) ON <table> TO <role>;, to one role that the baseline makes, named in
// small letters and without quotes. The names of the columns can stand in quotes, and so can the
// table's, which holds only ASCII letters, digits, underscores and dots, does not begin with
// information_schema. and does not end in schema_migrations or index_build_declarations. The cut
// refuses such a block where it holds any other GRANT, a REVOKE, the words DEFAULT PRIVILEGES,
// POLICY, ROW LEVEL SECURITY, DROP OWNED or REASSIGN OWNED, or one of CREATE, ALTER and DROP
// directly before ROLE, USER, GROUP, DATABASE or SYSTEM, in capitals or not. It looks for nothing
// else in a block, so before the replay it misses, among others:
//
//   - a statement that holds none of those words whole, because the block builds it from parts,
//     or one that stands between "grant select (" in a quoted text or a comment and the next ")",
//     where that belongs to such a grant;
//   - a right on an object of information_schema that a statement names without its schema, after
//     a change of the search path, or with the name of the database before that of the schema;
//   - a comment that a block puts on a role;
//   - whatever a function does that a file makes and then calls, but for a REVOKE in its text;
//   - a block that changes nothing and only refuses some servers;
//   - a GRANT that a block makes only under a condition that a clean server does not meet, other
//     than that the role exists;
//   - a grant to dispatch_app or dispatch_row_limited that a block makes if the role exists, in a
//     file numbered below 20261225163000: whether the replay makes it depends on the server that
//     cuts.
//
// carried reports whether the cut takes a statement of this kind where neither guards nor
// dumpedBlocks declares it; blockHides looks inside a block. An undeclared GRANT outside a block
// passes only in the forms ON TABLE, with or without that word, ON SCHEMA and ON FUNCTION, never on
// schema_migrations or index_build_declarations, and only to roles that the baseline makes: pg_dump
// writes no grant that gives an owner what it holds by default, and the role that the cut runs as
// owns every object that the files make, so such a grant to it would be lost. pg_dump writes nothing
// that a file does in information_schema. Outside a block the cut refuses each undeclared GRANT and
// REVOKE on this schema, or on an object that the statement names with this schema, but it can take
// another statement that acts on an object there, such as CREATE TABLE or CREATE POLICY, and the
// baseline then lacks its work.
//
// An undeclared REVOKE outside a block passes only on named tables, columns of tables or functions,
// from PUBLIC or roles that the baseline makes, and without GRANT OPTION FOR or CASCADE. One from a
// role on a function must also give the function's arguments, because the cut cannot follow a
// function by its name alone. The cut refuses an undeclared function or procedure whose text holds
// the word REVOKE, because a migration that calls it takes a right away unseen.
//
// plainRevokes answers the REVOKE statements that the cut repeats after the baseline's objects and
// before the dumped rights, so a right that a later file gives back stays. pg_dump writes the rights
// that a role has, and never one that a file took away, so on a server whose default rights open new
// objects to the role, a baseline without them would leave the object open. The cut leaves PUBLIC
// out of one on a function, because the dump writes that itself. It follows a later rename of the
// object or the column, and leaves out an object that a later file drops. Where a DO block holds the
// name of such an object, in capitals or not, and the words DROP, RENAME or SET SCHEMA, the cut
// refuses and asks for a decision: guards if the object still has that name after the block, else
// dumpedBlocks, with a new migration that repeats the REVOKE where the block only gave the object
// another name or schema, or where the REVOKE names an object that is left.
//
// It does not follow SET SCHEMA or DROP SCHEMA outside a block, or an object that goes with another
// one through CASCADE: the first replay of the baseline then fails, or, where a later file makes an
// object of the same name, the baseline repeats one REVOKE too many. Three more objects can be gone
// in the same way: a partition that goes with its parent, the sequence of a serial column that goes
// with its table, and a column that an ALTER TABLE drops in a form that the parser cannot read.
// Where the first replay then stops with "does not exist", declare the REVOKE in dumpedBlocks and
// not in guards, which would repeat it too, also if the command names guards. Then add its file to
// the list in TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt, and to the names after roles
// in that test's call of declaredForNothing, because the cut does not ask for this declaration.
// Where the REVOKE also names an object that is left, that object loses it: a new migration must
// repeat the REVOKE for each such object, because for a function no proof shows that it is lost.
//
// It reads names alone, so three more forms mislead it. It takes a temporary table for the table of
// that name in public. After a later file renames the type of an argument, it repeats the REVOKE on
// the function with the old type, and does not know the function in a DROP that gives the new one.
// The first replay then stops with "does not exist" too, but the function is still there: a new
// migration must also repeat the REVOKE with the new type, because no check shows that it is lost.
// And it does not read a block that dumpedBlocks or guards holds, so it misses a rename there.
//
// A REVOKE that dumpedBlocks declares, and one of the newest baseline that retired holds, is in no
// baseline. Where a table, a sequence, a function, a type, a domain or a schema that it names is
// left after the files, and the baseline does not make the same REVOKE for it, the cut or the proof
// prints a line for the reviewer of the cut (leftOf), and does not stop: the migration that takes
// the right again can be newer than the source of the cut. None comes for a REVOKE from PUBLIC alone
// on a function, a type or a domain, because the dump writes that itself. The command cannot look
// for the object of such a REVOKE for three causes:
//
//   - a block gave the object, or the type of a function's argument, another name: no line names it;
//   - the REVOKE names all objects of a schema, or an object of another kind, such as a language or a
//     database: the line holds the REVOKE and says that the command did not look;
//   - the REVOKE stands inside a declared block or function: no line comes.
//
// The proof finds a lost REVOKE on a table or a sequence from the rights in two databases, one built
// by the source commit's set and one by the baseline, where new tables and sequences are open to
// PUBLIC and to each role that the baseline makes: the baseline may give no right that the set does
// not. Where the newest baseline holds a REVOKE from another role, the proof asks the new one for the
// same text. It refuses a lost REVOKE on a function too, but where a newer file names the function, it
// only prints the REVOKE for the reviewer of the cut.
//
// The proof misses two losses. One is a REVOKE on a function where both its file and a later file
// that hides it are newer than the newest baseline: the proof asks for it through plainRevokes, which
// also writes it, so one fault there is in both. The other is a statement that a person declares
// later for a file that the newest baseline covers: where the source commit lacks that file, the
// proof asks only for what that baseline holds.
//
// refuseWhatNoBaselineCarries refuses a replay that made what no baseline carries: each line that
// lostOutsideTheDump found (lost), a change of schema public's owner, and what follows. After the
// replay the cut also refuses, by the object and the role, each right on a table, a column other
// than a system column, a sequence, a function, a type or a schema that names a role other than
// PUBLIC, the object's owner and the roles that the baseline makes, and each change of the owner's
// own rights on such an object, since a server can lack the one role and give the other another
// name. It refuses each row policy that names a role other than PUBLIC and the roles that the
// baseline makes. It refuses a right on the database, and a relation, a function, a type or a
// schema that the files make and that belongs to another role than the one that the cut runs as. In
// its looks at rights and owners it passes over the objects of PostgreSQL's own schemas and of
// extensions. It reads no right on schema_migrations or index_build_declarations: those come from
// the runner after each run, and from the declared grants to dispatch_app. And it refuses a trigger
// of a foreign key or of another constraint that is not enabled, because pg_dump writes the state of
// no such trigger.
//
// lostOutsideTheDump answers each comment that the baseline would lose. It takes each comment that
// the baseline repeats away from the replay, in a transaction that it rolls back, and answers those
// that are left and that a database of no files does not hold. Such a comment is on the database, on
// an extension, on an object that belongs to an extension or to PostgreSQL, or on what PostgreSQL
// makes beside an object, such as the trigger of a partition or the row type of a table. It also
// answers what schema_migrations and index_build_declarations hold in the replay beyond, or short
// of, what the runner makes in a database of no files. The cut reads no right on them, and the dump leaves out
// everything else on those two tables too, so the cut refuses a replay where either is not as the
// runner makes it: one with a constraint, a row policy, a trigger, an index or a setting of its
// own; it can miss a change in the order of a table's columns, in its tablespace or in its access
// method. Nor does it see that a file took a comment away from an object of PostgreSQL itself.
//
// The cut replays the files two times, in two time zones that never have the same day, and compares
// the two databases. Each zone is less than 16 hours from UTC, because PostgreSQL does not read a
// larger offset back from a text. The second replay starts one minute after the first one ended, so
// a clock value that a file rounds to the minute differs too. A cell that differs varies: it needs a
// kind, and the plain value of the kind's clock must be what the files left (clockTime), or the cut
// stops. Where the two schemas or the two sequences differ, or rows differ as a whole, a statement
// wrote a value of its own run, and the cut stops too. It stops for each value that depends on the
// time zone of the server: a time without its zone in a timestamp with time zone, a fixed time with
// its zone that a file stores as text, JSON, a day or a time without a zone, and a clock in a column
// of any type but timestamp with time zone. There the baseline's plain clock would take the zone of
// the server that loads it. Two causes hide a value from it:
//
//   - the interval that a file adds to a clock is too short: the result still lies in the run of a
//     file that writes the column or the row;
//   - the file rounds a clock to a value that is equal in both replays. Such a step is longer than a
//     minute in a fixed zone, as in date_trunc('day', now(), 'UTC') or date_bin('1 hour',
//     clock_timestamp(), timestamptz '2000-01-01 00:00+00'). In each zone, it is a step such as 15
//     minutes, because the two zones differ by 26 hours and 30 minutes, or a week, a month, a quarter
//     or a year. The cut prints the file and the line of each date_bin and date_trunc that the newest
//     baseline does not cover, and does not stop for one (roundingsIn).
//
// joinedRights writes the columns of one table with the same right, role and grant option as one
// GRANT, in the order of the dump, where pg_dump writes one GRANT for each column, because each
// statement costs a new database blocks. A REVOKE ends the joining: a GRANT after it starts a new
// statement, and a grant WITH GRANT OPTION stays apart from one without.
//
// dumpFlags leave schema_migrations and index_build_declarations out of each dump: the runner makes
// them. The dump leaves out the rows of those two tables too. The proof finds a row that a covered
// file adds to schema_migrations or deletes from it. Neither the cut nor the proof reads the rows
// of index_build_declarations, so a baseline loses unseen each row that a covered file writes
// there, and each one that the runner writes for a marked index build that the baseline covers.
// They leave out the comments on the objects too. The cut reads these from a dump of their own
// (commentsIn) and writes them after the baseline's objects, and the proof compares them.
//
// compareCatalogs compares what two databases hold beside their dumps: the extensions, the
// sequences, the roles' settings in the database, the rights on schema_migrations and
// index_build_declarations, and the indexes. The proof does not compare a row policy, a
// constraint, an index or a trigger that a file which the baseline does not name puts on one of
// those two tables, so it can miss one that such a file makes in only one of the databases. On
// those two tables it leaves out which columns dispatch_reader may read, since the runner of each
// build that knows the role gives those itself. It also leaves out each right on a system column of
// those two tables, such as ctid.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"syscall"
)

const (
	exitDone     = 0
	exitFinding  = 1
	exitNoAnswer = 2
)

const urlFlag = "--database-url"

const holdsLogin = " has a value in the form of a login, and only " + urlFlag + " takes one"

var loginForm = regexp.MustCompile(`(?i)://|password\s*=|:[^/@ ]*@`)

const usage = `usage:
  baseline cut [--database-url <server> --recorded <name>=<file> ...] [--calibrate] [--calibration <directory>]
  baseline inventory --recorded <file> [--migrations <dir>] [--label <name>]
  baseline prove --database-url <server> --repo <checkout>`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "cut":
			return runNext(ctx, args[1:], stdout, stderr)
		case "inventory":
			return runInventory(args[1:], stdout, stderr)
		case "prove":
			return runProve(ctx, args[1:], stdout, stderr, embeddedHead)
		}
	}
	_, _ = fmt.Fprintf(stderr, "baseline: the first argument names no subcommand; give cut, inventory or prove\n%s\n", usage)
	return exitNoAnswer
}

func parseFlags(flags *flag.FlagSet, args []string, stderr io.Writer) bool {
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		if err != flag.ErrHelp {
			_, _ = fmt.Fprintf(stderr, "%s: a flag is unknown, missing its value, or has a value of the wrong type\n", flags.Name())
		}
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return false
	}
	taken := true
	flags.Visit(func(f *flag.Flag) {
		if name := "--" + f.Name; name != urlFlag && loginForm.MatchString(f.Value.String()) {
			_, _ = fmt.Fprintf(stderr, "%s: %s%s\n", flags.Name(), name, holdsLogin)
			taken = false
		}
	})
	return taken
}
