package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"
)

// PostgreSQL itself refuses each write of another owner's table: each judged file runs logged in as
// its owner's role (scratchRun), which is no superuser and holds, on each other owner's relation,
// SELECT, REFERENCES and TRIGGER alone, and on each other owner's sequence SELECT alone
// (grantReads). So the file's role writes another owner's table on no path, the paths that run
// stored code the rules do not read included. The rules still judge each statement first: they give
// the diagnostics, judge the search_path rules, judge stored code that runs after the file, and judge
// the code that runs with another owner's rights, that owner's trigger functions, in the file's
// session and after it. The check never uses SET ROLE for this, since a file can undo it with RESET
// ROLE or set_config('role', …).

// checkSchema is the run's schema of the check, owned by the superuser: the snapshot the backstop
// reads (snapshot) and the one function (run) that runs, inside a file's transaction and with event
// triggers off, a statement the rules admitted and that the file's role may not run
// (tokenStatement), or an act of the check, each bound to a token that the run's
// superuser connection wrote and committed before, in a table no login role can read. A file gains
// nothing from either: snapshot reads the catalogs, and run runs only a statement the check bound
// to a token. userNamespacesSQL leaves the schema out of every read of the database's objects.
const checkSchema = "edited_migrations_check"

// makeCheckSchema makes the run's schema of the check.
func (r *scratchRun) makeCheckSchema(ctx context.Context) error {
	ddl := `create schema ` + checkSchema + `;
revoke all on schema ` + checkSchema + ` from public;
grant usage on schema ` + checkSchema + ` to public;
create table ` + checkSchema + `.tokens (token text primary key, statement text not null);
revoke all on table ` + checkSchema + `.tokens from public;
create function ` + checkSchema + `.run(token text) returns void language plpgsql security definer set event_triggers = off as $run$
declare
	stmt text;
begin
	delete from ` + checkSchema + `.tokens t where t.token operator(pg_catalog.=) $1 returning t.statement into stmt;
	if stmt is null then
		raise exception 'edited-migrations: no statement is bound to this token' using errcode = '42501';
	end if;
	execute stmt;
end
$run$;
revoke all on function ` + checkSchema + `.run(text) from public;
grant execute on function ` + checkSchema + `.run(text) to public;
create function ` + checkSchema + `.snapshot(platform oid)
	returns table (catalog text, key text, owner oid, classid oid, objid oid, objsub integer, hash text)
	language sql stable security definer set search_path = pg_catalog as $snapshot$
select s.catalog::text, s.key::text, s.owner::oid, s.classid::oid, s.objid::oid, s.objsub::integer, s.hash::text
from (` + snapshotQuery + `) s(catalog, key, owner, classid, objid, objsub, hash)
$snapshot$;
revoke all on function ` + checkSchema + `.snapshot(oid) from public;
grant execute on function ` + checkSchema + `.snapshot(oid) to public;`
	if _, err := r.super.Exec(ctx, ddl, pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("make the schema of the check: %w", err)
	}
	return nil
}

// login is the configuration of a connection to the run's database that logs in as owner's role.
func (r *scratchRun) login(owner string) (*pgx.ConnConfig, error) {
	config, err := pgx.ParseConfig(r.url)
	if err != nil {
		return nil, errors.New("the Postgres URL does not parse")
	}
	config.User, config.Password = r.roles[owner], r.password
	return config, nil
}

// grantReads gives each owner's role what PostgreSQL needs to run the statements the rules admit,
// and no write of another owner's object: platform owns each schema of the database's objects, each
// role may create in each schema, in the database (a schema or a publication of its own tables, which
// the rules judge) and in its temporary schema, and PUBLIC holds SELECT, REFERENCES and TRIGGER on
// each relation and SELECT on each sequence, now and, by each role's default privileges, for those a
// later file makes. It runs on the superuser session that marks the base (markBase).
func (s *session) grantReads() error {
	rows, err := s.q().Query(s.ctx, `select pg_catalog.quote_ident(nspname) from pg_catalog.pg_namespace where oid in (`+userNamespacesSQL+`) and nspname !~ '^pg_temp_' order by nspname`)
	if err != nil {
		return fmt.Errorf("read the schemas: %w", err)
	}
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the schemas: %w", err)
	}
	var grants strings.Builder
	fmt.Fprintf(&grants, "grant create, temporary on database %s to public;\n", pgx.Identifier{s.run.database}.Sanitize())
	for _, schema := range schemas {
		if platform := s.run.roles["platform"]; platform != "" {
			fmt.Fprintf(&grants, "alter schema %s owner to %s;\n", schema, pgx.Identifier{platform}.Sanitize())
		}
		fmt.Fprintf(&grants, "grant usage, create on schema %s to public;\n", schema)
		fmt.Fprintf(&grants, "grant select, references, trigger on all tables in schema %s to public;\n", schema)
		fmt.Fprintf(&grants, "grant select on all sequences in schema %s to public;\n", schema)
	}
	roles := []string{"current_user"}
	for _, owner := range slices.Sorted(maps.Keys(s.run.roles)) {
		if owner != unowned {
			role := pgx.Identifier{s.run.roles[owner]}.Sanitize()
			roles = append(roles, role)
			// The rules admit a COPY from a server file, which a role that is no superuser runs only
			// with pg_read_server_files. No role may write a server file (pg_write_server_files):
			// it could write the data file of another owner's table, which no privilege guards.
			fmt.Fprintf(&grants, "grant pg_read_server_files to %s;\n", role)
		}
	}
	for _, role := range roles {
		fmt.Fprintf(&grants, "alter default privileges for role %s grant select, references, trigger on tables to public;\n", role)
		fmt.Fprintf(&grants, "alter default privileges for role %s grant select on sequences to public;\n", role)
		fmt.Fprintf(&grants, "alter default privileges for role %s grant usage, create on schemas to public;\n", role)
	}
	if _, err := s.q().Exec(s.ctx, grants.String(), pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("grant the owners' reads: %w", err)
	}
	return nil
}

// triggerFunctionsSQL selects each trigger function of the database's objects outside every
// extension, as the regprocedure text ALTER FUNCTION reads: R3 judges a trigger function's writes by
// its owner, so each one runs with its owner's rights (definers).
var triggerFunctionsSQL = `select p.oid::regprocedure::text from pg_catalog.pg_proc p
	where p.pronamespace in (` + userNamespacesSQL + `) and p.prorettype = 'pg_catalog.trigger'::pg_catalog.regtype and not p.prosecdef
		and not ` + isExtensionMemberSQL("pg_proc", "p.oid")

// definers makes each trigger function that is not yet SECURITY DEFINER one, where oids is nil, or
// each of oids that is a trigger function. A trigger function the file's role does not own goes
// through the run's token (runToken).
func (s *session) definers(oids []uint32) (bool, error) {
	query := triggerFunctionsSQL
	var args []any
	if oids != nil {
		query += " and p.oid = any ($1)"
		args = append(args, oids)
	}
	rows, err := s.q().Query(s.ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("read the trigger functions: %w", err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("read the trigger functions: %w", err)
	}
	for _, function := range functions {
		if err := s.asSuperuser("alter function " + function + " security definer"); err != nil {
			return false, fmt.Errorf("give trigger function %s its owner's rights: %w", function, err)
		}
	}
	return len(functions) > 0, nil
}

// executionRoles gives each function that both functions baselines list (functionBaselines.known)
// an execution role of its own: a NOLOGIN member of its owner's role that also holds the writes its
// lines name, and that no login role is a member of. The function belongs to that role and runs as
// SECURITY DEFINER, so its baseline writes run and no owner's role holds them. The run reads the
// role as the function's owner for every rule and mark (scratchRun.owners).
func (s *session) executionRoles(functions functionBaselines) error {
	keys := slices.Collect(func(yield func(tables.BaselineKey) bool) {
		for key := range functions.head {
			if key.Rule == "owner" && key.Holder.Kind == "function" && !yield(key) {
				return
			}
		}
	})
	slices.SortFunc(keys, func(a, b tables.BaselineKey) int { return strings.Compare(a.Holder.Name, b.Holder.Name) })
	for _, key := range keys {
		rows, err := s.q().Query(s.ctx, `select p.oid, p.oid::regprocedure::text, p.proowner from pg_catalog.pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname = $1 and not `+isExtensionMemberSQL("pg_proc", "p.oid")+` order by p.oid`, key.Holder.Name)
		if err != nil {
			return fmt.Errorf("read function %s: %w", key.Holder.Name, err)
		}
		type function struct {
			oid, owner uint32
			signature  string
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (function, error) {
			var f function
			return f, row.Scan(&f.oid, &f.signature, &f.owner)
		})
		if err != nil {
			return fmt.Errorf("read function %s: %w", key.Holder.Name, err)
		}
		for _, f := range found {
			owner := s.run.owner(f.owner)
			writes := functions.known(routine{object: object{name: relation{schema: "public", name: key.Holder.Name}}})
			if owner == "" || owner == unowned || len(writes) == 0 {
				continue
			}
			role := fmt.Sprintf("%sx_%d", s.run.rolePrefix(), f.oid)
			var ddl strings.Builder
			fmt.Fprintf(&ddl, "create role %s nologin;\n", pgx.Identifier{role}.Sanitize())
			fmt.Fprintf(&ddl, "grant %s to %s;\n", pgx.Identifier{s.run.roles[owner]}.Sanitize(), pgx.Identifier{role}.Sanitize())
			for _, table := range writes {
				fmt.Fprintf(&ddl, "grant select, insert, update, delete on table %s to %s;\n", pgx.Identifier{"public", table}.Sanitize(), pgx.Identifier{role}.Sanitize())
			}
			fmt.Fprintf(&ddl, "alter function %s owner to %s;\n", f.signature, pgx.Identifier{role}.Sanitize())
			fmt.Fprintf(&ddl, "alter function %s security definer;\n", f.signature)
			if _, err := s.q().Exec(s.ctx, ddl.String(), pgx.QueryExecModeSimpleProtocol); err != nil {
				return fmt.Errorf("give function %s its execution role: %w", f.signature, err)
			}
			var oid uint32
			if err := s.q().QueryRow(s.ctx, "select oid from pg_catalog.pg_roles where rolname = $1", role).Scan(&oid); err != nil {
				return fmt.Errorf("read the execution role of %s: %w", f.signature, err)
			}
			s.run.owners[oid] = owner
			s.run.execution[oid] = true
		}
	}
	return nil
}

// asSuperuser runs sql, an act of the check, in the session: as it is on a superuser session, and
// through a token on a login session (runToken).
func (s *session) asSuperuser(sql string) error {
	if s.login == "" {
		_, err := s.q().Exec(s.ctx, sql, pgx.QueryExecModeSimpleProtocol)
		return err
	}
	return s.runToken(sql)
}

// runToken runs one statement, which the rules admitted or which is an act of the check, in the
// file's transaction with a superuser's rights: the run's superuser connection binds it to a new
// token and commits, and the session calls the schema of the check's run with that token, which
// deletes the token and runs the statement.
func (s *session) runToken(sql string) error {
	token, err := randomHex(16)
	if err != nil {
		return err
	}
	if _, err := s.run.super.Exec(s.ctx, "insert into "+checkSchema+".tokens (token, statement) values ($1, $2)", token, sql); err != nil {
		return fmt.Errorf("bind the statement to a token: %w", err)
	}
	_, err = s.q().Exec(s.ctx, "select "+checkSchema+".run($1)", token)
	return err
}

// deniedObject matches PostgreSQL's refusal of a privilege on an object, or of a change of an
// object its role does not own, with the object's kind and name.
var deniedObject = regexp.MustCompile(`^(?:permission denied for|must be owner of) (table|relation|sequence|view|materialized view|foreign table|index|function|procedure|schema|type|domain|extension|event trigger|publication) (.+)$`)

// postgresRefusal is the refusal of statement, which PostgreSQL raised err for. Where PostgreSQL
// refused the file's role a privilege on an object or a change of an object it does not own, the
// refusal names the object, its owner and the file's owner, as a rule's refusal does, and carries
// PostgreSQL's message after.
func (s *session) postgresRefusal(statement int, err error) error {
	var pgError *pgconn.PgError
	if !errors.As(err, &pgError) {
		return fmt.Errorf("PostgreSQL refused statement %d: %w", statement, err)
	}
	refusal := fmt.Sprintf("PostgreSQL refused statement %d: %s (SQLSTATE %s)", statement, pgError.Message, pgError.Code)
	if pgError.Code != "42501" || s.login == "" {
		return errors.New(refusal)
	}
	match := deniedObject.FindStringSubmatch(pgError.Message)
	if match == nil {
		return fmt.Errorf("owner %q may not run statement %d: %s", s.login, statement, refusal)
	}
	kind, name := match[1], strings.Trim(match[2], `"`)
	if kind == "relation" {
		kind = "table"
	}
	owner := s.ownerOfNamed(kind, name)
	if owner == s.login {
		return fmt.Errorf("owner %q may not run statement %d: it reaches %s %q, the file's own, through code that runs with another owner's rights; %s", s.login, statement, kind, name, refusal)
	}
	return fmt.Errorf("owner %q cannot write or alter %s %q, owned by %q; %s", s.login, kind, name, owner, refusal)
}

// ownerOfNamed reads, in the file's session as the statements before the refused one left it, the
// owner ID of the object of kind named name that PostgreSQL's message names by its bare name: a
// relation as the session's search_path resolves the name, the file's temporary relations first,
// and otherwise the object of that name in public, else in another schema. It answers unowned where
// it finds none.
func (s *session) ownerOfNamed(kind, name string) string {
	var query string
	switch kind {
	case "function", "procedure":
		query = `select p.proowner from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid = p.pronamespace where p.proname = $1 order by n.nspname <> 'public', p.oid limit 1`
	case "schema":
		query = `select nspowner from pg_catalog.pg_namespace where nspname = $1`
	case "type", "domain":
		query = `select t.typowner from pg_catalog.pg_type t join pg_catalog.pg_namespace n on n.oid = t.typnamespace where t.typname = $1 order by n.nspname <> 'public', t.oid limit 1`
	case "extension", "event trigger", "publication":
		return "platform"
	default:
		query = `select case when c.relkind in ('i', 'I') then t.relowner else c.relowner end from pg_catalog.pg_class c
			join pg_catalog.pg_namespace n on n.oid = c.relnamespace left join pg_catalog.pg_index i on i.indexrelid = c.oid
			left join pg_catalog.pg_class t on t.oid = i.indrelid where c.relname = $1
			order by c.oid is distinct from pg_catalog.to_regclass(pg_catalog.quote_ident($1)), n.nspname <> 'public', c.oid limit 1`
	}
	var oid uint32
	if err := s.q().QueryRow(s.ctx, query, name).Scan(&oid); err != nil {
		return unowned
	}
	if owner := s.run.owner(oid); owner != "" {
		return owner
	}
	return unowned
}

// tokenStatement reports whether stmt, which the rules admitted, runs through the run's token
// (runToken) rather than as the file's role. It is decided from the statement and the catalog before
// it runs, never from a refusal, so a statement PostgreSQL refused for a write the rules did not see
// is never run again with a superuser's rights. Each such statement evaluates no stored text: with
// event triggers off in the token's function, a trigger statement calls no function, and an
// extension statement runs the extension's own script from the server. They are:
//   - a drop, rename, comment or extension dependency of a trigger on another owner's table, which R3
//     gives to its function's owner (TRIGGER covers its create, and the rest need the table's owner);
//   - for platform, a CREATE EXTENSION of an extension version that is not trusted, a change of an
//     extension that platform's role does not own, and each statement of an event trigger.
//
// A statement that changes the owner among other subcommands runs without its owner changes
// (withoutOwnerChanges), and a change of a function that an execution role owns runs as the file's
// role on the function lent to it (lentFunctions): each of those can make PostgreSQL run stored code,
// which must run with the file's rights.
func (s *session) tokenStatement(stmt *pg.RawStmt) (bool, error) {
	switch n := stmt.Stmt.Node.(type) {
	case *pg.Node_DropStmt:
		switch kind := n.DropStmt.RemoveType; {
		case kind == pg.ObjectType_OBJECT_TRIGGER:
			for _, object := range n.DropStmt.Objects {
				if theirs, err := s.othersTable(memberTarget(object)); theirs || err != nil {
					return theirs, err
				}
			}
		case s.login == "platform" && kind == pg.ObjectType_OBJECT_EXTENSION:
			for _, object := range n.DropStmt.Objects {
				if superuser, err := s.extensionOfSuperuser(object.GetString_().GetSval()); superuser || err != nil {
					return superuser, err
				}
			}
		case s.login == "platform" && kind == pg.ObjectType_OBJECT_EVENT_TRIGGER:
			return true, nil
		}
	case *pg.Node_RenameStmt:
		switch kind := n.RenameStmt.RenameType; {
		case kind == pg.ObjectType_OBJECT_TRIGGER:
			return s.othersTable(relationOf(n.RenameStmt.Relation), relation{})
		case s.login == "platform" && kind == pg.ObjectType_OBJECT_EVENT_TRIGGER:
			return true, nil
		}
	case *pg.Node_CommentStmt:
		return s.namedObjectToken(n.CommentStmt.Objtype, n.CommentStmt.Object)
	case *pg.Node_SecLabelStmt:
		return s.namedObjectToken(n.SecLabelStmt.Objtype, n.SecLabelStmt.Object)
	case *pg.Node_AlterObjectDependsStmt:
		if n.AlterObjectDependsStmt.ObjectType == pg.ObjectType_OBJECT_TRIGGER {
			return s.othersTable(relationOf(n.AlterObjectDependsStmt.Relation), relation{})
		}
		return s.namedObjectToken(n.AlterObjectDependsStmt.ObjectType, n.AlterObjectDependsStmt.Object)
	case *pg.Node_AlterObjectSchemaStmt:
		return s.namedObjectToken(n.AlterObjectSchemaStmt.ObjectType, n.AlterObjectSchemaStmt.Object)
	case *pg.Node_CreateExtensionStmt:
		if s.login == "platform" {
			return s.untrustedExtension(n.CreateExtensionStmt)
		}
	case *pg.Node_AlterExtensionStmt:
		if s.login == "platform" {
			return s.extensionOfSuperuser(n.AlterExtensionStmt.Extname)
		}
	case *pg.Node_AlterExtensionContentsStmt:
		if s.login == "platform" {
			return s.extensionOfSuperuser(n.AlterExtensionContentsStmt.Extname)
		}
	case *pg.Node_CreateEventTrigStmt, *pg.Node_AlterEventTrigStmt:
		return s.login == "platform", nil
	}
	return false, nil
}

// namedObjectToken is tokenStatement's answer for a statement that names object, of kind.
func (s *session) namedObjectToken(kind pg.ObjectType, object *pg.Node) (bool, error) {
	switch {
	case kind == pg.ObjectType_OBJECT_TRIGGER:
		return s.othersTable(memberTarget(object))
	case s.login == "platform" && kind == pg.ObjectType_OBJECT_EXTENSION:
		return s.extensionOfSuperuser(object.GetString_().GetSval())
	case s.login == "platform" && kind == pg.ObjectType_OBJECT_EVENT_TRIGGER:
		return true, nil
	}
	return false, nil
}

// othersTable reports whether table, the table of a trigger, is another owner's than the file's.
func (s *session) othersTable(table, _ relation) (bool, error) {
	if table.name == "" {
		return false, nil
	}
	o, err := s.relation(table, 0)
	if err != nil || !o.found() {
		return false, err
	}
	return o.owner != s.login, nil
}

// withoutOwnerChanges is the text of an ALTER TABLE that changes the owner among other
// subcommands (ownerChange), without those owner changes: the check judged them, and PostgreSQL
// runs the rest as the file's role, so the relation keeps its owner's mark.
func withoutOwnerChanges(stmt *pg.AlterTableStmt) (string, error) {
	rest := proto.Clone(stmt).(*pg.AlterTableStmt)
	rest.Cmds = slices.DeleteFunc(rest.Cmds, func(cmd *pg.Node) bool {
		return cmd.GetAlterTableCmd().GetSubtype() == pg.AlterTableType_AT_ChangeOwner
	})
	text, err := pgquery.Deparse(&pg.ParseResult{Stmts: []*pg.RawStmt{{Stmt: &pg.Node{Node: &pg.Node_AlterTableStmt{AlterTableStmt: rest}}}}})
	if err != nil {
		return "", fmt.Errorf("write the ALTER TABLE without its owner changes: %w", err)
	}
	return text, nil
}

// lentFunction is a function an execution role owns (executionRoles), which a statement of its
// owner changes: the check lends it to the file's role for that statement (lend) and gives it back
// to its role after (giveBack).
type lentFunction struct {
	oid  uint32
	role string // the execution role, as regrole's text
}

// lentFunctions are the functions an execution role owns that stmt changes: a drop, rename, comment,
// extension dependency, schema move, ALTER FUNCTION, CREATE OR REPLACE of any overload of the name,
// or GRANT or REVOKE. The rules judged the statement as the function's owner's. A superuser's
// session, which the backstop's tests take, borrows nothing.
func (s *session) lentFunctions(stmt *pg.RawStmt) ([]lentFunction, error) {
	if s.login == "" {
		return nil, nil
	}
	var named []*pg.ObjectWithArgs
	switch n := stmt.Stmt.Node.(type) {
	case *pg.Node_DropStmt:
		if functionObject(n.DropStmt.RemoveType) {
			for _, object := range n.DropStmt.Objects {
				named = append(named, object.GetObjectWithArgs())
			}
		}
	case *pg.Node_RenameStmt:
		if functionObject(n.RenameStmt.RenameType) {
			named = append(named, n.RenameStmt.Object.GetObjectWithArgs())
		}
	case *pg.Node_CommentStmt:
		if functionObject(n.CommentStmt.Objtype) {
			named = append(named, n.CommentStmt.Object.GetObjectWithArgs())
		}
	case *pg.Node_SecLabelStmt:
		if functionObject(n.SecLabelStmt.Objtype) {
			named = append(named, n.SecLabelStmt.Object.GetObjectWithArgs())
		}
	case *pg.Node_AlterObjectDependsStmt:
		if functionObject(n.AlterObjectDependsStmt.ObjectType) {
			named = append(named, n.AlterObjectDependsStmt.Object.GetObjectWithArgs())
		}
	case *pg.Node_AlterObjectSchemaStmt:
		if functionObject(n.AlterObjectSchemaStmt.ObjectType) {
			named = append(named, n.AlterObjectSchemaStmt.Object.GetObjectWithArgs())
		}
	case *pg.Node_AlterFunctionStmt:
		named = append(named, n.AlterFunctionStmt.Func)
	case *pg.Node_CreateFunctionStmt:
		if n.CreateFunctionStmt.Replace {
			named = append(named, &pg.ObjectWithArgs{Objname: n.CreateFunctionStmt.Funcname, ArgsUnspecified: true})
		}
	case *pg.Node_GrantStmt:
		if functionObject(n.GrantStmt.Objtype) {
			for _, object := range n.GrantStmt.Objects {
				named = append(named, object.GetObjectWithArgs())
			}
		}
	}
	var lent []lentFunction
	for _, function := range named {
		name := qualifiedName(function.GetObjname())
		if name.name == "" {
			continue
		}
		rows, err := s.q().Query(s.ctx, `select p.oid, p.proowner, p.proowner::pg_catalog.regrole::text from pg_catalog.pg_proc p
			join pg_catalog.pg_namespace n on n.oid = p.pronamespace
			where p.proname = $1 and case when $2 = '' then n.nspname = any (pg_catalog.current_schemas(true)) else n.nspname = $2 end
			order by p.oid`, name.name, name.schema)
		if err != nil {
			return nil, fmt.Errorf("read the catalog: %w", err)
		}
		var f lentFunction
		var owner uint32
		_, err = pgx.ForEachRow(rows, []any{&f.oid, &owner, &f.role}, func() error {
			if s.run.execution[owner] && !slices.ContainsFunc(lent, func(l lentFunction) bool { return l.oid == f.oid }) {
				lent = append(lent, f)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read the catalog: %w", err)
		}
	}
	return lent, nil
}

// lend gives each function of lent to the file's role, an act of the check through the token.
func (s *session) lend(lent []lentFunction) error {
	for _, f := range lent {
		signature, _, err := s.signature(f.oid)
		if err == nil {
			err = s.runToken("alter function " + signature + " owner to " + pgx.Identifier{s.run.roles[s.login]}.Sanitize())
		}
		if err != nil {
			return fmt.Errorf("lend function %d to the file's role: %w", f.oid, err)
		}
	}
	return nil
}

// giveBack gives each function of lent that still exists back to its execution role, as SECURITY
// DEFINER, under whatever name and schema the statement left it.
func (s *session) giveBack(lent []lentFunction) error {
	for _, f := range lent {
		signature, found, err := s.signature(f.oid)
		if err == nil && found {
			err = s.runToken("alter function " + signature + " owner to " + f.role)
			if err == nil {
				err = s.runToken("alter function " + signature + " security definer")
			}
		}
		if err != nil {
			return fmt.Errorf("give function %d back to its execution role: %w", f.oid, err)
		}
	}
	return nil
}

// signature is the regprocedure text of the function oid, and whether it exists.
func (s *session) signature(oid uint32) (string, bool, error) {
	var signature string
	err := s.q().QueryRow(s.ctx, "select oid::pg_catalog.regprocedure::text from pg_catalog.pg_proc where oid = $1", oid).Scan(&signature)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the catalog: %w", err)
	}
	return signature, true, nil
}

// extensionOfSuperuser reports whether the extension named name exists and belongs to another role
// than platform's: an extension the base made, or one the token made (untrustedExtension).
func (s *session) extensionOfSuperuser(name string) (bool, error) {
	var owner uint32
	err := s.q().QueryRow(s.ctx, "select extowner from pg_catalog.pg_extension where extname = $1", name).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the catalog: %w", err)
	}
	return owner != s.run.platform, nil
}

// untrustedExtension reports whether the version of the extension that stmt creates, its VERSION
// option or else its default version, is not trusted, so only a superuser may create it.
func (s *session) untrustedExtension(stmt *pg.CreateExtensionStmt) (bool, error) {
	version := ""
	for _, option := range stmt.Options {
		if def := option.GetDefElem(); def.GetDefname() == "new_version" {
			version = def.GetArg().GetString_().GetSval()
		}
	}
	var trusted bool
	err := s.q().QueryRow(s.ctx, `select v.trusted from pg_catalog.pg_available_extension_versions v
		join pg_catalog.pg_available_extensions e on e.name = v.name
		where v.name = $1 and v.version = coalesce(nullif($2, ''), e.default_version)`, stmt.Extname, version).Scan(&trusted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the catalog: %w", err)
	}
	return !trusted, nil
}
