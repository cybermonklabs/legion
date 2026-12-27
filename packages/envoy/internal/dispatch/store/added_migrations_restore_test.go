package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	templateReaderRole    = "dispatch_seeded_reader"
	templateExistingRole  = "dispatch_seeded_existing"
	templateMemberRole    = "dispatch_seeded_membership"
	templateUnrelatedRole = "dispatch_seeded_unrelated"
)

type templateSetting struct {
	Login bool   `json:"login"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

func rolePolicyTemplateSet() fstest.MapFS {
	return craftedSet(map[string]string{
		"0001_t.up.sql": "create table t (c int primary key, k int not null, s int);\ninsert into t values (1, 10, 100), (-1, 20, 200);\n",
		"0002_role_policy.up.sql": "do $$ begin\n" +
			"if not exists (select from pg_roles where rolname = '" + templateReaderRole + "') then\n" +
			"create role " + templateReaderRole + " login createdb createrole connection limit 3 password 'fixture-not-a-secret';\nend if;\n" +
			"if not exists (select from pg_roles where rolname = '" + templateExistingRole + "') then\n" +
			"create role " + templateExistingRole + " nologin;\nend if;\n" +
			"if not exists (select from pg_roles where rolname = '" + templateMemberRole + "') then\n" +
			"create role " + templateMemberRole + " nologin;\nend if;\n" +
			"if not exists (select from pg_roles where rolname = '" + templateUnrelatedRole + "') then\n" +
			"create role " + templateUnrelatedRole + " nologin;\nend if;\nend $$;\n" +
			"grant " + templateMemberRole + " to " + templateExistingRole + " with admin true, inherit false, set true;\n" +
			"grant " + templateMemberRole + " to " + templateReaderRole + " with admin false, inherit true, set false granted by " + templateExistingRole + ";\n" +
			"grant " + templateReaderRole + " to current_user with set true, inherit false;\n" +
			"create policy t_read on t for select to " + templateReaderRole + ", " + templateExistingRole + " using (c > 0);\n" +
			"grant select (c) on t to " + templateReaderRole + ", " + templateExistingRole + ";\n" +
			"grant select (k) on t to " + templateMemberRole + ";\n" +
			"alter table t enable row level security;\n" +
			"create table owned_probe (c int);\ninsert into owned_probe values (1);\nalter table owned_probe owner to " + templateReaderRole + ";\n" +
			"do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$;\n",
	})
}

func templateRoleDependencies(ctx context.Context, q pgmigrate.Querier) (seededTemplateMade, error) {
	var written seededTemplateMade
	if err := q.QueryRow(ctx, `select
		exists (select from pg_catalog.pg_roles where oid >= 16384 and rolname <> current_user)
		or exists (select from pg_catalog.pg_auth_members
			where roleid = (select oid from pg_catalog.pg_roles where rolname = current_user)
			or member = (select oid from pg_catalog.pg_roles where rolname = current_user))
		or exists (select from pg_catalog.pg_shdepend d
			where d.dbid = (select oid from pg_catalog.pg_database where datname = current_database())
			and d.refclassid = 'pg_catalog.pg_authid'::regclass
			and d.refobjid not in (select oid from pg_catalog.pg_roles where rolname in (current_user, 'pg_database_owner')))
		or exists (select from pg_catalog.pg_db_role_setting s
			where s.setdatabase = 0 or s.setdatabase = (select oid from pg_catalog.pg_database where datname = current_database())
			and s.setrole not in (0, (select oid from pg_catalog.pg_roles where rolname = current_user)))
		or exists (select from pg_catalog.pg_roles where rolname = current_user
			and (not rolsuper or not rolinherit or not rolcreaterole or not rolcreatedb
				or not rolcanlogin or not rolreplication or not rolbypassrls or rolconnlimit <> -1 or rolvaliduntil is not null))`).Scan(&written.Isolated); err != nil {
		return written, err
	}
	rows, err := q.Query(ctx, `select s.setrole <> 0, split_part(x.setting, '=', 1),
		substring(x.setting from position('=' in x.setting) + 1)
		from pg_catalog.pg_db_role_setting s cross join lateral unnest(s.setconfig) x(setting)
		where s.setdatabase = (select oid from pg_catalog.pg_database where datname = current_database())
		and s.setrole in (0, (select oid from pg_catalog.pg_roles where rolname = current_user))
		order by s.setrole, x.setting`)
	if err != nil {
		return written, err
	}
	written.Settings, err = pgx.CollectRows(rows, pgx.RowToStructByPos[templateSetting])
	if err != nil {
		return written, err
	}
	written.IndexAttributes, err = readTemplateIndexAttributes(ctx, q)
	return written, err
}

type templateRoute struct {
	isolated      bool
	addedIsolated bool
}

func templateSetRoute(t *testing.T, set fs.FS) templateRoute {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return templateMigrationsRoute(migrations)
}

func clusterRoleStatement(statement pgmigrate.Statement) bool {
	switch s := statement.(type) {
	case pgmigrate.NoTable:
		return s.ChangesRole
	case pgmigrate.TableStatement:
		if s.Kind == pgmigrate.TableComment {
			return s.CommentScope != pgmigrate.CommentLocal
		}
		return (s.Kind == pgmigrate.TableGrant || s.Kind == pgmigrate.TableRevoke) && s.Table == (pgmigrate.RelationName{})
	}
	return false
}

func templateMigrationsRoute(base []pgmigrate.Migration, executable ...[]pgmigrate.Migration) templateRoute {
	var route templateRoute
	present := make(map[int]string, len(base))
	for _, migration := range base {
		present[migration.Version] = migration.SQL
		read := templateMigrationRoutes.get(migration.SQL, readTemplateMigrationRoute)
		route.isolated = route.isolated || read.isolated
		route.addedIsolated = route.addedIsolated || read.addedIsolated
	}
	for _, set := range executable {
		for _, migration := range set {
			if text, ok := present[migration.Version]; ok && text == migration.SQL {
				continue
			}
			route.isolated = route.isolated || templateMigrationRoutes.get(migration.SQL, readTemplateMigrationRoute).addedIsolated
		}
	}
	return route
}

var templateMigrationRoutes memo[templateRoute]

var templateDatabaseSetting = regexp.MustCompile(`(?is)^do\s+(\$(?:[a-z_][a-z_0-9]*)?\$)\s*begin\s+execute\s+format\s*\(\s*'alter\s+role\s+%I\s+in\s+database\s+%I\s+set\s+[a-z_][a-z_0-9]*\s*(?:=|to)\s*%L'\s*,\s*current_user\s*,\s*current_database\s*\(\s*\)\s*,\s*'(?:''|[^'])*'\s*\)\s*;\s*end\s*;?\s*(\$(?:[a-z_][a-z_0-9]*)?\$)\s*;?$`)

func readTemplateMigrationRoute(sql string) templateRoute {
	var route templateRoute
	reading, err := pgmigrate.ReadPieces(sql)
	if err != nil {
		return templateRoute{isolated: true, addedIsolated: true}
	}
	queries := pgmigrate.QueryFunctions()
	for _, piece := range reading.Pieces {
		if piece.Err != nil || len(piece.Placed) == 0 {
			route.isolated, route.addedIsolated = true, true
			continue
		}
		for _, call := range piece.Calls {
			if call.Placeholder != "" || call.SchemaPlaceholder != "" {
				route.isolated, route.addedIsolated = true, true
				continue
			}
			if (call.Schema == "" || call.Schema == "pg_catalog") && slices.Contains(queries, call.Name) &&
				(call.Name != "gin_clean_pending_list" || !templateGINCleanupTransfers(piece.Text)) {
				route.isolated, route.addedIsolated = true, true
			}
		}
		setting := templateDatabaseSetting.FindStringSubmatch(strings.TrimSpace(pgmigrate.WithoutComments(piece.Text)))
		databaseSetting := setting != nil && setting[1] == setting[2]
		for _, placed := range piece.Placed {
			transfers := templateStatementTransfers(placed, piece.Text)
			if !databaseSetting && !transfers {
				route.isolated = true
			}
			_, noTable := placed.Statement.(pgmigrate.NoTable)
			_, unknown := placed.Statement.(pgmigrate.Unclassified)
			if clusterRoleStatement(placed.Statement) || noTable && !transfers || unknown {
				route.addedIsolated = true
			}
		}
	}
	return route
}

func templateGINCleanupTransfers(text string) bool {
	statements, err := parsedStatements(text)
	if err != nil || len(statements) != 1 {
		return false
	}
	selected := statements[0].GetStmt().GetSelectStmt()
	if selected == nil || len(selected.TargetList) != 1 || len(selected.DistinctClause) != 0 ||
		selected.IntoClause != nil || len(selected.FromClause) != 0 || selected.WhereClause != nil ||
		len(selected.GroupClause) != 0 || selected.GroupDistinct || selected.HavingClause != nil ||
		len(selected.WindowClause) != 0 || len(selected.ValuesLists) != 0 || len(selected.SortClause) != 0 ||
		selected.LimitOffset != nil || selected.LimitCount != nil || selected.LimitOption != pg_query.LimitOption_LIMIT_OPTION_DEFAULT ||
		len(selected.LockingClause) != 0 || selected.WithClause != nil || selected.Op != pg_query.SetOperation_SETOP_NONE ||
		selected.All || selected.Larg != nil || selected.Rarg != nil {
		return false
	}
	target := selected.TargetList[0].GetResTarget()
	if target == nil || target.Name != "" || len(target.Indirection) != 0 {
		return false
	}
	call := target.Val.GetFuncCall()
	if call == nil || !templateCatalogName(call.Funcname, "gin_clean_pending_list") || len(call.Args) != 1 ||
		len(call.AggOrder) != 0 || call.AggFilter != nil || call.Over != nil || call.AggWithinGroup ||
		call.AggStar || call.AggDistinct || call.FuncVariadic || call.Funcformat != pg_query.CoercionForm_COERCE_EXPLICIT_CALL {
		return false
	}
	argument := call.Args[0]
	if cast := argument.GetTypeCast(); cast != nil {
		name := cast.TypeName
		if name == nil || !templateCatalogName(name.Names, "regclass") || name.TypeOid != 0 ||
			name.Setof || name.PctType || len(name.Typmods) != 0 || name.Typemod != -1 || len(name.ArrayBounds) != 0 {
			return false
		}
		argument = cast.Arg
	}
	literal := argument.GetAConst()
	return literal != nil && !literal.Isnull && literal.GetSval() != nil && literal.GetSval().Sval != ""
}

func templateCatalogName(names []*pg_query.Node, name string) bool {
	switch len(names) {
	case 1:
		return names[0].GetString_().GetSval() == name
	case 2:
		return names[0].GetString_().GetSval() == "pg_catalog" && names[1].GetString_().GetSval() == name
	}
	return false
}

func templateStatementTransfers(placed pgmigrate.Placed, text string) bool {
	switch s := placed.Statement.(type) {
	case pgmigrate.DML, pgmigrate.CreateTable, pgmigrate.CreateFunction, pgmigrate.AddColumn,
		pgmigrate.AlterColumnType, pgmigrate.AddIndexConstraint, pgmigrate.AttachPartition,
		pgmigrate.IndexBuildStatement, pgmigrate.IndexDropStatement, pgmigrate.RenameRelation,
		pgmigrate.DropConstraint, pgmigrate.Truncate, pgmigrate.RenameColumn:
		return true
	case pgmigrate.TableRewrite:
		return s.Kind == pgmigrate.RewriteSetExpression || s.Kind == pgmigrate.RewriteSetLogged
	case pgmigrate.TableStatement:
		switch s.Kind {
		case pgmigrate.TableCreateTrigger, pgmigrate.TableDropTrigger, pgmigrate.TableLock,
			pgmigrate.TableRename, pgmigrate.TableAlterIndexSet:
			return true
		case pgmigrate.TableSafeAlter:
			return !s.ChangesOwner
		case pgmigrate.TableComment:
			if s.CommentScope != pgmigrate.CommentLocal {
				return false
			}
			switch s.CommentTarget {
			case "table", "column", "index", "sequence", "view", "function", "procedure", "routine":
				return true
			}
		}
	case pgmigrate.NoTable:
		if s.ChangesRole {
			return false
		}
		switch s.DropKind {
		case pgmigrate.DropTable, pgmigrate.DropView, pgmigrate.DropSequence,
			pgmigrate.DropFunction, pgmigrate.DropProcedure, pgmigrate.DropRoutine:
			return true
		case 0:
			if placed.InBody {
				if placed.At < 0 || placed.At >= len(text) || placed.Template {
					return false
				}
				statements := pgmigrate.Statements(text[placed.At:])
				if len(statements) == 0 {
					return false
				}
				text = statements[0]
			}
			statements, err := parsedStatements(text)
			if err != nil || len(statements) != 1 {
				return false
			}
			return templateNoTableTransfers(statements[0].GetStmt())
		}
	}
	return false
}

func templateNoTableTransfers(node *pg_query.Node) bool {
	switch n := node.GetNode().(type) {
	case *pg_query.Node_ViewStmt:
		return n.ViewStmt.View.Relpersistence != "t"
	case *pg_query.Node_CreateSeqStmt:
		return n.CreateSeqStmt.Sequence.Relpersistence != "t" && n.CreateSeqStmt.OwnerId == 0
	case *pg_query.Node_AlterSeqStmt:
		options := n.AlterSeqStmt.Options
		return len(options) == 1 && options[0].GetDefElem().GetDefname() == "owned_by"
	case *pg_query.Node_VariableSetStmt:
		s := n.VariableSetStmt
		switch s.Name {
		case "lock_timeout", "statement_timeout", "check_function_bodies", "client_min_messages",
			"timezone", "application_name", "idle_in_transaction_session_timeout":
			return s.Kind != pg_query.VariableSetKind_VAR_RESET_ALL
		}
		return false
	case *pg_query.Node_ConstraintsSetStmt:
		return true
	case *pg_query.Node_CreateExtensionStmt:
		s := n.CreateExtensionStmt
		switch s.Extname {
		case "vector", "btree_gin", "pg_textsearch":
		default:
			return false
		}
		for _, option := range s.Options {
			def := option.GetDefElem()
			switch def.Defname {
			case "schema":
				if def.Arg.GetString_().GetSval() != "public" {
					return false
				}
			case "new_version":
				if s.Extname != "vector" || def.Arg.GetString_().GetSval() != vectorUpdateTarget {
					return false
				}
			default:
				return false
			}
		}
		return true
	case *pg_query.Node_AlterExtensionStmt:
		s := n.AlterExtensionStmt
		return s.Extname == "vector" && len(s.Options) == 1 &&
			s.Options[0].GetDefElem().GetDefname() == "new_version" &&
			s.Options[0].GetDefElem().GetArg().GetString_().GetSval() == vectorUpdateTarget
	}
	return false
}

type templateServer struct {
	admin  url.URL
	work   string
	socket string
	cmd    *exec.Cmd
	done   chan struct{}
	err    error
}

func startTemplateServer(t *testing.T, options ...string) *templateServer {
	t.Helper()
	inputs := make([]string, 3)
	for i, variable := range []string{"DISPATCH_TEMPLATE_PG_START", "DISPATCH_TEMPLATE_POSTGRES", "DISPATCH_TEMPLATE_LOCALE_CTYPE"} {
		value := os.Getenv(variable)
		if value == "" {
			t.Fatalf("%s is required for a role-dependent template; use its declared Bazel part or supply the pinned PostgreSQL input's absolute path", variable)
		}
		if !filepath.IsAbs(value) {
			value = runfilesPath(t, variable)
		}
		inputs[i] = value
	}
	work, err := os.MkdirTemp(os.Getenv("TMPDIR"), "ibpg-")
	if err != nil {
		t.Fatal(err)
	}
	socket, err := os.MkdirTemp("/tmp", "ibpg-")
	if err != nil {
		_ = os.RemoveAll(work)
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(work, "server.log"))
	if err != nil {
		_ = os.RemoveAll(socket)
		_ = os.RemoveAll(work)
		t.Fatal(err)
	}
	server := &templateServer{work: work, socket: socket, done: make(chan struct{}), admin: url.URL{
		Scheme: "postgres", User: url.User("postgres"), Path: "/postgres",
	}}
	query := url.Values{"host": {socket}, "sslmode": {"disable"}}
	server.admin.RawQuery = query.Encode()
	probe := server.admin
	query.Set("connect_timeout", "1")
	probe.RawQuery = query.Encode()
	script := `set -e
source "$1"
bin=${2%/*}
locales=${3%/*}
locales=${locales%/*}
pg_pin_locales_and_timezone isolated-template "$bin" "$locales" "$4/locale-bin"
pg_initdb "$bin" "$4/data"
pg_exec_server "$bin" "$4/data" "" "$5" -c max_connections=64 -c shared_buffers=16MB -c unix_socket_permissions=0700 "${@:6}"`
	args := []string{"-c", script, "isolated-template", inputs[0], inputs[1], inputs[2], work, socket}
	server.cmd = exec.Command("bash", append(args, options...)...)
	server.cmd.Stdout, server.cmd.Stderr = log, log
	server.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := server.cmd.Start(); err != nil {
		_ = log.Close()
		_ = os.RemoveAll(socket)
		_ = os.RemoveAll(work)
		t.Fatalf("start the isolated template server: %v", err)
	}
	go func() {
		server.err = server.cmd.Wait()
		_ = log.Close()
		close(server.done)
	}()
	ready := false
	defer func() {
		if !ready {
			_ = server.stop()
		}
	}()
	testwait.Until(t, "the isolated template server to accept a connection", func() (string, bool) {
		select {
		case <-server.done:
			text, _ := os.ReadFile(filepath.Join(work, "server.log"))
			t.Fatalf("the isolated template server exited before accepting a connection: %v\n%s", server.err, text)
		default:
		}
		conn, err := pgx.Connect(testwait.Context(t), probe.String())
		if err == nil {
			_ = conn.Close(context.Background())
			return "", true
		}
		text, _ := os.ReadFile(filepath.Join(work, "server.log"))
		return fmt.Sprintf("%v\n%s", err, text), false
	})
	ready = true
	return server
}

func (s *templateServer) stop() error {
	select {
	case <-s.done:
	default:
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGINT)
		if _, stopped := testwait.Within(s.done, testwait.CleanupShare()); !stopped {
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
			if _, stopped := testwait.Within(s.done, testwait.CleanupShare()); !stopped {
				return fmt.Errorf("the isolated template server in %s did not exit after SIGKILL", s.work)
			}
		}
	}
	if s.err != nil {
		text, _ := os.ReadFile(filepath.Join(s.work, "server.log"))
		return fmt.Errorf("the isolated template server exited: %w\n%s", s.err, text)
	}
	if err := os.RemoveAll(s.socket); err != nil {
		return err
	}
	return os.RemoveAll(s.work)
}

func isolatedTemplateAdmin(t *testing.T, options ...string) url.URL {
	t.Helper()
	server := startTemplateServer(t, options...)
	t.Cleanup(func() {
		if err := server.stop(); err != nil {
			t.Error(err)
		}
	})
	return server.admin
}

func copySeededTemplateRoleSettings(t *testing.T, admin url.URL, template, destination string) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(ctx, `select s.setrole <> 0, split_part(x.setting, '=', 1),
		substring(x.setting from position('=' in x.setting) + 1)
		from pg_db_role_setting s cross join lateral unnest(s.setconfig) x(setting)
		where s.setdatabase = (select oid from pg_database where datname = $1)
		and s.setrole in (0, (select oid from pg_roles where rolname = current_user))
		order by s.setrole, x.setting`, template)
	if err != nil {
		t.Fatalf("read the seeded template's database-specific defaults: %v", err)
	}
	settings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[templateSetting])
	if err != nil {
		t.Fatalf("read the seeded template's database-specific defaults: %v", err)
	}
	if err := applyTemplateSettings(ctx, conn, destination, settings); err != nil {
		t.Fatalf("copy the seeded template's database-specific defaults: %v", err)
	}
}

func applyTemplateSettings(ctx context.Context, conn *pgx.Conn, database string, settings []templateSetting) error {
	if len(settings) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, setting := range settings {
			target := "alter database " + pgx.Identifier{database}.Sanitize()
			if setting.Login {
				target = "alter role current_user in database " + pgx.Identifier{database}.Sanitize()
			}
			literal := "E'" + strings.ReplaceAll(strings.ReplaceAll(setting.Value, "\\", "\\\\"), "'", "''") + "'"
			if _, err := tx.Exec(ctx, target+" set "+pgx.Identifier{setting.Name}.Sanitize()+" to "+literal); err != nil {
				return fmt.Errorf("restore database-specific setting %q: %w", setting.Name, err)
			}
			var got string
			if err := tx.QueryRow(ctx, `select split_part(x.setting, '=', 1) || '=' || substring(x.setting from position('=' in x.setting) + 1)
				from pg_db_role_setting s cross join lateral unnest(s.setconfig) x(setting)
				where s.setdatabase = (select oid from pg_database where datname = $1)
				and s.setrole = case when $2 then (select oid from pg_roles where rolname = current_user) else 0 end
				and split_part(x.setting, '=', 1) = $3`, database, setting.Login, setting.Name).Scan(&got); err != nil {
				return err
			}
			if got != setting.Name+"="+setting.Value {
				return fmt.Errorf("unsupported seeded template: database-specific setting %q does not round-trip without changing its semantics", setting.Name)
			}
		}
		return nil
	})
}

func readSeededTemplateMade(t *testing.T, dump string) seededTemplateMade {
	t.Helper()
	text, err := os.ReadFile(strings.TrimSuffix(dump, ".dump") + ".keys")
	if err != nil {
		t.Fatalf("read the made keys beside %s: %v", dump, err)
	}
	var written seededTemplateMade
	if err := json.Unmarshal(text, &written); err != nil {
		t.Fatalf("read the made keys beside %s: %v", dump, err)
	}
	return written
}

func dumpSeededFixture(t *testing.T, base fixtureBase) string {
	t.Helper()
	store := openCountingCopy(t, base.admin, base.name)
	written, err := templateRoleDependencies(t.Context(), store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	written.Set = migrationSetDigest(t, base.files)
	scratch := t.TempDir()
	dump := filepath.Join(scratch, "base.dump")
	command := exec.CommandContext(t.Context(), "pg_dump", "--format=custom", "--compress=0", "--no-owner", "--file="+dump, "--dbname="+databaseOn(base.admin, store.Pool.Config().ConnConfig.Database))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dump the seeded fixture: %v\n%s", err, output)
	}
	metadata, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "base.keys"), metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	return dump
}

func testRolePolicyTemplateRestore(t *testing.T) {
	dump := runfilesPath(t, rolePolicySeededTemplate)
	if dump == "" {
		testdb.SkipOutsideCI(t, "%s is unset: the restore part needs the real writer's role/policy fixture dump", rolePolicySeededTemplate)
	}
	ctx := t.Context()
	set := rolePolicyTemplateSet()
	referenceAdmin := isolatedTemplateAdmin(t)
	reference, err := Open(ctx, testdb.DatabaseOn(t, referenceAdmin.String(), "", "dispatch_test"))
	if err != nil {
		t.Fatal(err)
	}
	withTestDeadline(t, reference)
	t.Cleanup(reference.Pool.Close)
	made, _, _ := migrateAndSeed(t, ctx, reference, set)
	want := factsOf(t, reference, databaseOn(referenceAdmin, reference.Pool.Config().ConnConfig.Database), made)
	requireTemplatePolicySemantics(t, reference)
	written := readSeededTemplateMade(t, dump)
	if !written.Isolated {
		t.Fatal("the real writer did not require faithful isolation for the canonical login membership, ownership and grantor")
	}
	admin := adminDatabaseURL(t)
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var login string
	if err := conn.QueryRow(ctx, "select current_user::text").Scan(&login); err != nil {
		t.Fatal(err)
	}
	loginBefore := templateRoleState(t, conn, login)
	if _, err := conn.Exec(ctx, "create role "+templateExistingRole+" login connection limit 7"); err != nil {
		t.Fatal(err)
	}
	dropRolesAtEnd(t, admin, templateExistingRole)
	existingBefore := templateRoleState(t, conn, templateExistingRole)
	missing := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	if err := restoreDumpError(t, missing, dump); err == nil || !strings.Contains(err.Error(), `role "`+templateReaderRole+`" does not exist`) {
		t.Fatalf("the actual writer's dump restored without its policy role, or failed for another reason: %v", err)
	} else {
		t.Logf("missing-role-before control: %v", err)
	}
	var restored [2]databaseFacts
	t.Run("concurrent destination copies", func(t *testing.T) {
		for i := range restored {
			t.Run(fmt.Sprintf("copy %d", i+1), func(t *testing.T) {
				t.Parallel()
				template := seededTemplateOf(t, "the role/policy fixture", set, rolePolicySeededTemplate, nil)
				store := openCountingCopy(t, template.admin, template.name)
				restored[i] = factsOf(t, store, databaseOn(template.admin, store.Pool.Config().ConnConfig.Database), template.made)
				requireTemplatePolicySemantics(t, store)
				requireTemplateDatabaseDefaults(t, store)
				head := craftedSet(fsFiles(set), map[string]string{
					"0003_membership.up.sql": "do $$ begin if not exists (select from pg_auth_members m join pg_roles r on r.oid = m.roleid where r.rolname = '" + templateReaderRole + "' and m.member = (select oid from pg_roles where rolname = current_user) and m.set_option and not m.inherit_option) then raise exception 'required login membership lost'; end if; end $$;\n",
				})
				migrations, err := pgmigrate.LoadBuilt(head, "migrations")
				if err != nil {
					t.Fatal(err)
				}
				if run := runAdded(t, ctx, store, migrations); len(run.refusals) != 0 {
					t.Fatalf("the real rule cannot use the canonical membership after transfer: %v", run.refusals)
				}
			})
		}
	})
	if after := templateRoleState(t, conn, login); after != loginBefore {
		t.Error("using the transferred template changed the shared login's authority or settings")
	}
	if after := templateRoleState(t, conn, templateExistingRole); after != existingBefore {
		t.Error("using the transferred template changed an existing shared role")
	}
	for _, role := range []string{templateReaderRole, templateMemberRole, templateUnrelatedRole} {
		var exists bool
		if err := conn.QueryRow(ctx, "select exists (select from pg_roles where rolname = $1)", role).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Errorf("using the transferred template imported role %q into the shared cluster", role)
		}
	}
	for i, got := range restored {
		if diff := schemaDiff(want.schema, got.schema); diff != "" {
			t.Errorf("role/policy copy %d differs from the independent migration/seed path (- migrated, + copied):\n%s", i+1, diff)
		}
		if !maps.Equal(want.rows, got.rows) {
			t.Errorf("role/policy copy %d has row counts %v, want %v", i+1, got.rows, want.rows)
		}
		if !slices.Equal(want.keys, got.keys) {
			t.Errorf("role/policy copy %d has made keys %v, want %v", i+1, got.keys, want.keys)
		}
	}
}

func templateRoleState(t *testing.T, q pgmigrate.Querier, role string) string {
	t.Helper()
	var state string
	if err := q.QueryRow(t.Context(), `select jsonb_build_object('role', to_jsonb(r),
		'settings', coalesce((select jsonb_agg(to_jsonb(s) order by s.setdatabase, s.setrole)
			from pg_db_role_setting s where s.setrole = r.oid), '[]'::jsonb),
		'memberships', coalesce((select jsonb_agg(to_jsonb(m) order by m.oid)
			from pg_auth_members m where r.oid in (m.roleid, m.member, m.grantor)), '[]'::jsonb))::text
		from pg_authid r where r.rolname = $1`, role).Scan(&state); err != nil {
		t.Fatalf("read the destination role's state: %v", err)
	}
	return state
}

func requireTemplatePolicySemantics(t *testing.T, store *Store) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local session authorization "+pgx.Identifier{templateReaderRole}.Sanitize()); err != nil {
			return err
		}
		var visible []int32
		if err := tx.QueryRow(ctx, "select array_agg(k order by k) from public.t").Scan(&visible); err != nil {
			return err
		}
		if !slices.Equal(visible, []int32{10}) {
			return fmt.Errorf("the restored policy and inherited column grant expose %v, want only [10]", visible)
		}
		for _, statement := range []string{"select s from public.t", "set local role " + pgx.Identifier{templateMemberRole}.Sanitize()} {
			err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
				_, err := savepoint.Exec(ctx, statement)
				return err
			})
			if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				return fmt.Errorf("%s was allowed or refused for another reason: %v", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("use the restored policy, inherited grant and SET FALSE membership as its role: %v", err)
	}
	var faithful bool
	if err := store.Pool.QueryRow(ctx, `select
		exists (select from pg_auth_members m join pg_roles r on r.oid = m.roleid
			where r.rolname = $1 and m.member = (select oid from pg_roles where rolname = current_user)
			and m.set_option and not m.inherit_option and not m.admin_option
			and m.grantor = (select oid from pg_roles where rolname = current_user))
		and exists (select from pg_auth_members m join pg_roles r on r.oid = m.roleid
			join pg_roles u on u.oid = m.member join pg_roles g on g.oid = m.grantor
			where r.rolname = $2 and u.rolname = $1 and g.rolname = $3
			and not m.admin_option and m.inherit_option and not m.set_option)
		and exists (select from pg_roles where rolname = $1 and rolcanlogin and rolcreatedb
			and rolcreaterole and rolinherit and rolconnlimit = 3 and not rolsuper and not rolbypassrls)
		and exists (select from pg_class c join pg_roles r on r.oid = c.relowner
			where c.oid = 'public.owned_probe'::regclass and r.rolname = $1)`,
		templateReaderRole, templateMemberRole, templateExistingRole).Scan(&faithful); err != nil {
		t.Fatal(err)
	}
	if !faithful {
		t.Error("the canonical login membership, grantor, role attributes or required owner changed")
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended('dispatch-template-grantor-probe', 0))"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "revoke admin option for "+templateMemberRole+" from "+templateExistingRole+" cascade"); err != nil {
		t.Fatal(err)
	}
	var remains bool
	if err := tx.QueryRow(ctx, `select exists (select from pg_auth_members m join pg_roles r on r.oid = m.roleid
		join pg_roles u on u.oid = m.member where r.rolname = $1 and u.rolname = $2)`,
		templateMemberRole, templateReaderRole).Scan(&remains); err != nil {
		t.Fatal(err)
	}
	if remains {
		t.Error("REVOKE CASCADE did not remove the membership issued by the administrator role")
	}
}

func requireTemplateDatabaseDefaults(t *testing.T, store *Store) {
	t.Helper()
	var got string
	if err := store.Pool.QueryRow(t.Context(), "show statement_timeout").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "30s" {
		t.Errorf("a counting copy of the transferred fixture starts statement_timeout at %s, want 30s", got)
	}
	for _, pinned := range pinnedSettings {
		if !pinned.startup {
			continue
		}
		if err := store.Pool.QueryRow(t.Context(), "select current_setting($1)", pinned.name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != pinned.value {
			t.Errorf("a counting copy starts %s at %q, want %q", pinned.name, got, pinned.value)
		}
	}
}

func TestSeededTemplateCopiesPreserveDatabaseDefaults(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if deadline, bounded := t.Deadline(); !bounded || time.Until(deadline) >= 24*time.Hour {
		t.Fatal("the private checkpoint observation requires a test deadline below checkpoint_timeout=1d")
	}
	admin := isolatedTemplateAdmin(t, "-c", "autovacuum=off", "-c", "shared_preload_libraries=", "-c", "checkpoint_timeout=1d", "-c", "max_wal_size=1GB")
	ladder := ladderOver(t, admin, ladderTestSet)
	template := ladder.template(t, admin, 1)
	for _, statement := range []string{
		"alter database " + template + " set statement_timeout = '45s'",
		"alter database " + template + " set lock_timeout = '11s'",
		"alter database " + template + " set application_name = E'catalog=it''s\\\\exact'",
		"alter role current_user in database " + template + " set statement_timeout = '30s'",
	} {
		adminExec(t, admin, statement)
	}
	observer, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close(context.Background()) })
	var templateBytes int64
	if err := observer.QueryRow(ctx, "select pg_database_size($1)", template).Scan(&templateBytes); err != nil {
		t.Fatal(err)
	}
	if templateBytes > 16<<20 {
		t.Fatalf("the private checkpoint observation requires its three tiny source copies to stay below automatic WAL checkpoint volume; the source holds %d bytes, want at most 16 MiB", templateBytes)
	}
	if _, err := observer.Exec(ctx, "checkpoint"); err != nil {
		t.Fatalf("complete the private server's setup checkpoint: %v", err)
	}
	checkpoint := func(t *testing.T) string {
		t.Helper()
		var lsn string
		if err := observer.QueryRow(t.Context(), "select checkpoint_lsn::text from pg_control_checkpoint()").Scan(&lsn); err != nil {
			t.Fatalf("read the private server's latest completed checkpoint: %v", err)
		}
		return lsn
	}
	requireCopyCheckpoint := func(t *testing.T, name, before string, want bool) {
		t.Helper()
		after := checkpoint(t)
		if changed := before != after; changed != want {
			t.Errorf("%s changed the private server's completed checkpoint from %s to %s: %t, want %t", name, before, after, changed, want)
		}
		t.Logf("%s: completed checkpoint %s -> %s", name, before, after)
	}
	adminPool, err := testdb.OpenAdminPool(admin.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adminPool.Close)
	for _, control := range []struct {
		name           string
		create         func(testing.TB, string, string, string, ...string) string
		wantCheckpoint bool
	}{
		{name: "a file-copy-only control", create: testdb.DatabaseOn, wantCheckpoint: true},
		{name: "a WAL-logged-only control", create: testdb.WALLoggedDatabaseOn},
		{
			name: "a pooled file-copy-only control",
			create: func(t testing.TB, _ string, template, prefix string, set ...string) string {
				return adminPool.DatabaseOn(t, template, prefix, set...)
			},
			wantCheckpoint: true,
		},
	} {
		before := checkpoint(t)
		copied := control.create(t, admin.String(), template, "dispatch_test")
		requireCopyCheckpoint(t, control.name, before, control.wantCheckpoint)
		conn, err := pgx.Connect(ctx, copied)
		if err != nil {
			t.Fatal(err)
		}
		var missing string
		var ownJITOff bool
		err = conn.QueryRow(ctx, `select current_setting('application_name'), coalesce((
			select bool_or(c = 'jit=off')
			from pg_database d
			join pg_db_role_setting r on r.setdatabase = d.oid and r.setrole = 0, unnest(r.setconfig) c
			where d.datname = current_database()), false)`).Scan(&missing, &ownJITOff)
		_ = conn.Close(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if missing == "catalog=it's\\exact" {
			t.Fatalf("%s kept the template's database default %q", control.name, missing)
		}
		if !ownJITOff {
			t.Errorf("%s holds no jit = off of its own (pg_db_role_setting); want the one WithoutJIT writes", control.name)
		}
	}
	listed := func(t *testing.T, names []string) []string {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), admin.String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		var present []string
		if err := conn.QueryRow(t.Context(), "select coalesce(array_agg(datname::text order by datname), '{}') from pg_database where datname = any($1)", names).Scan(&present); err != nil {
			t.Fatal(err)
		}
		return present
	}
	for _, row := range []struct {
		name    string
		version int
		open    func(*testing.T, url.URL, string) *Store
	}{
		{name: "a direct copy", version: 1, open: openTemplateCopy},
		{name: "a later ladder rung", version: 2, open: openTemplateCopy},
		{name: "a WAL-logged direct copy", version: 1, open: openWALLoggedTemplateCopy},
	} {
		var copies []string
		t.Run(row.name, func(t *testing.T) {
			source := ladder.template(t, admin, row.version)
			store := row.open(t, admin, source)
			destination := store.Pool.Config().ConnConfig.Database
			copies = append(copies, destination)
			for _, setting := range []struct {
				name, want string
			}{
				{name: "statement_timeout", want: "30s"},
				{name: "lock_timeout", want: "11s"},
				{name: "application_name", want: "catalog=it's\\exact"},
			} {
				var got string
				if err := store.Pool.QueryRow(t.Context(), "select current_setting($1)", setting.name).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != setting.want {
					t.Errorf("%s starts %s at %q, want %q", row.name, setting.name, got, setting.want)
				}
			}
			adminExec(t, admin, "alter role current_user in database "+pgx.Identifier{destination}.Sanitize()+" reset statement_timeout")
			conn, err := pgx.ConnectConfig(t.Context(), store.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			var got string
			if err := conn.QueryRow(t.Context(), "show statement_timeout").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != "45s" {
				t.Errorf("after resetting the login's default, %s starts statement_timeout at %q, want the database's 45s", row.name, got)
			}
			if _, err := store.Pool.Exec(t.Context(), "insert into things (id) values (1)"); err != nil {
				t.Fatalf("write a row into %s: %v", row.name, err)
			}
			sibling := row.open(t, admin, source)
			siblingName := sibling.Pool.Config().ConnConfig.Database
			copies = append(copies, siblingName)
			if siblingName == destination {
				t.Fatalf("two copies of %s are both %s; want a database of each copy's own", source, destination)
			}
			if present := listed(t, copies); len(present) != 2 {
				t.Fatalf("the server lists %v of %s's copies %v while its test runs; want both", present, row.name, copies)
			}
			if _, err := sibling.Pool.Exec(t.Context(), "insert into things (id) values (2)"); err != nil {
				t.Fatalf("write a row into the second copy of %s: %v", row.name, err)
			}
			for _, copied := range []struct {
				what  string
				store *Store
				want  string
			}{
				{what: "the copy written before the second was made", store: store, want: "1"},
				{what: "the copy made after the first was written", store: sibling, want: "2"},
			} {
				var ids string
				if err := copied.store.Pool.QueryRow(t.Context(), "select coalesce(string_agg(id::text, ',' order by id), '') from things").Scan(&ids); err != nil {
					t.Fatal(err)
				}
				if ids != copied.want {
					t.Errorf("%s, %s, holds things %q; want only its own row %q", row.name, copied.what, ids, copied.want)
				}
			}
		})
		if left := listed(t, copies); len(left) != 0 {
			t.Errorf("%s left %v on the server after its test ended; want every copy it made dropped", row.name, left)
		}
	}
}

func TestAddedMigrationsCountingCopyPreservesCatalogDefaults(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, rolePolicyTemplateSet(), nil)
	admin := base.admin
	for _, statement := range []string{
		"alter database " + base.name + " set statement_timeout = '45s'",
		"alter database " + base.name + " set lock_timeout = '11s'",
		"alter database " + base.name + " set enable_partition_pruning = on",
		"alter database " + base.name + " set constraint_exclusion = partition",
		"alter database " + base.name + " set max_parallel_workers_per_gather = 1",
		"alter database " + base.name + " set debug_parallel_query = on",
		"alter database " + base.name + " with allow_connections false",
	} {
		adminExec(t, admin, statement)
	}
	store := openCountingCopy(t, admin, base.name)
	requireTemplatePolicySemantics(t, store)
	for _, setting := range []struct {
		name, want string
	}{
		{name: "statement_timeout", want: "30s"},
		{name: "lock_timeout", want: "11s"},
		{name: "enable_partition_pruning", want: "off"},
		{name: "constraint_exclusion", want: "off"},
		{name: "max_parallel_workers_per_gather", want: "0"},
		{name: "debug_parallel_query", want: "off"},
	} {
		var got string
		if err := store.Pool.QueryRow(t.Context(), "select current_setting($1)", setting.name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != setting.want {
			t.Errorf("a counting-copy session starts %s at %q, want %q", setting.name, got, setting.want)
		}
	}
}

func TestAddedMigrationsIsolateEachRoleMutatingConsumer(t *testing.T) {
	t.Parallel()
	admin := adminDatabaseURL(t)
	conn, err := pgx.Connect(t.Context(), admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var login string
	if err := conn.QueryRow(t.Context(), "select current_user::text").Scan(&login); err != nil {
		t.Fatal(err)
	}
	loginBefore := templateRoleState(t, conn, login)
	base := newFixtureBase(t, craftedSet(map[string]string{
		"0001_t.up.sql": "create table t (c int primary key);\ninsert into t values (1);\n",
	}), nil)
	for _, route := range []string{"crafted rows", "seeded templates"} {
		for _, body := range []string{"top level", "do body", "called function"} {
			t.Run(route+"/"+body, func(t *testing.T) {
				role := "ib_consumer_" + randomDatabaseSuffix(t)
				if _, err := conn.Exec(t.Context(), "create role "+role+" nologin connection limit 7"); err != nil {
					t.Fatal(err)
				}
				dropRolesAtEnd(t, admin, role)
				before := templateRoleState(t, conn, role)
				applied := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
				t.Run("concurrent consumers", func(t *testing.T) {
					var consumers sync.WaitGroup
					for i := range applied {
						consumers.Go(func() {
							t.Run(fmt.Sprintf("consumer %d", i+1), func(t *testing.T) {
								ready := sync.OnceFunc(func() { close(applied[i]) })
								defer ready()
								limit := 3 + i
								create := "create role " + role + " nologin;\n"
								if body != "top level" {
									create = "if not exists (select from pg_roles where rolname = '" + role + "') then " + create + " end if;\n"
								}
								statements := create + "alter role " + role + " connection limit " + fmt.Sprint(limit) + ";\n" +
									"grant " + role + " to current_user with set true, inherit false;\n"
								switch body {
								case "do body":
									statements = "do $$ begin " + statements + " end $$;\n"
								case "called function":
									statements = "create function ib_role() returns void language plpgsql as $$ begin " + statements + " end $$;\nselect ib_role();\n"
								}
								row := addedRow{name: body, added: one(statements)}
								var store *Store
								if route == "crafted rows" {
									store = requireAddedRow(t, base, row)
								} else {
									head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base.files), row.added), "migrations")
									if err != nil {
										t.Fatal(err)
									}
									template := seededTemplateOf(t, "a role-free base with role-mutating additions", base.files, "", head)
									store = openCountingCopy(t, template.admin, template.name)
									if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
										t.Fatalf("the role-mutating addition was refused: %v", run.refusals)
									}
								}
								ready()
								testwait.Receive(t, "the other role-mutating consumer to finish applying", applied[1-i])
								var faithful bool
								if err := store.Pool.QueryRow(t.Context(), `select
								exists (select from pg_roles where rolname = $1 and rolconnlimit = $2 and not rolcanlogin)
								and exists (select from pg_auth_members m join pg_roles r on r.oid = m.roleid
									where r.rolname = $1 and m.member = (select oid from pg_roles where rolname = current_user)
									and m.grantor = (select oid from pg_roles where rolname = current_user)
									and m.set_option and not m.inherit_option and not m.admin_option)`, role, limit).Scan(&faithful); err != nil {
									t.Fatal(err)
								}
								if !faithful {
									t.Errorf("consumer %d lost its private role attributes or canonical current_user membership", i+1)
								}
							})
						})
					}
					consumers.Wait()
				})
				if after := templateRoleState(t, conn, role); after != before {
					t.Error("a role-mutating consumer changed the pre-existing shared role")
				}
			})
		}
	}
	if after := templateRoleState(t, conn, login); after != loginBefore {
		t.Error("a role-mutating consumer changed the shared login's authority or settings")
	}
	for _, privilege := range []struct {
		name, statement, query string
	}{
		{name: "database grant", statement: "grant create on database postgres to public;\n",
			query: "select exists (select from pg_database cross join lateral aclexplode(datacl) a where datname = 'postgres' and a.grantee = 0 and a.privilege_type = 'CREATE')"},
		{name: "tablespace grant", statement: "grant create on tablespace pg_default to public;\n",
			query: "select exists (select from pg_tablespace cross join lateral aclexplode(spcacl) a where spcname = 'pg_default' and a.grantee = 0 and a.privilege_type = 'CREATE')"},
		{name: "parameter grant", statement: "grant set on parameter log_statement to public;\n",
			query: "select exists (select from pg_parameter_acl cross join lateral aclexplode(paracl) a where parname = 'log_statement' and a.grantee = 0 and a.privilege_type = 'SET')"},
		{name: "database revoke", statement: "revoke create on database postgres from public;\n",
			query: "select not exists (select from pg_database cross join lateral aclexplode(datacl) a where datname = 'postgres' and a.grantee = 0 and a.privilege_type = 'CREATE')"},
	} {
		t.Run(privilege.name, func(t *testing.T) {
			baseSet, err := pgmigrate.LoadBuilt(base.files, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base.files), one(privilege.statement)), "migrations")
			if err != nil {
				t.Fatal(err)
			}
			if !templateMigrationsRoute(baseSet, head).isolated {
				t.Fatal("a cluster-wide privilege change selected the shared cluster")
			}
			var before bool
			if err := conn.QueryRow(t.Context(), privilege.query).Scan(&before); err != nil {
				t.Fatal(err)
			}
			for _, route := range []string{"crafted rows", "seeded templates"} {
				t.Run(route, func(t *testing.T) {
					var store *Store
					if route == "crafted rows" {
						store = requireAddedRow(t, base, addedRow{name: privilege.name, added: one(privilege.statement)})
					} else {
						template := seededTemplateOf(t, "a role-free base with a cluster-wide privilege change", base.files, "", head)
						if !template.isolated {
							t.Fatal("a cluster-wide privilege consumer selected the shared cluster")
						}
						store = openCountingCopy(t, template.admin, template.name)
						if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
							t.Fatalf("the cluster-wide privilege change was refused: %v", run.refusals)
						}
					}
					var applied bool
					if err := store.Pool.QueryRow(t.Context(), privilege.query).Scan(&applied); err != nil {
						t.Fatal(err)
					}
					if !applied {
						t.Error("the private consumer did not apply its cluster-wide privilege change")
					}
				})
			}
			var after bool
			if err := conn.QueryRow(t.Context(), privilege.query).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Error("a cluster-wide privilege consumer changed the shared cluster")
			}
		})
	}
}

func TestAddedMigrationsReuseRoleFreeSeededTemplates(t *testing.T) {
	t.Parallel()
	t.Run("a dormant role-free function", func(t *testing.T) {
		set := craftedSet(map[string]string{
			"0001_t.up.sql": "create table t (c int);\ninsert into t values (1);\ncreate function ib_no_roles() returns int language sql as $$ select 1 $$;\n",
		})
		if templateSetRoute(t, set).isolated {
			t.Error("a role-free executable base selected a private cluster")
		}
	})
	for _, row := range []struct {
		name, sql string
		isolated  bool
	}{
		{name: "dump-carried database login setting", sql: "do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$;"},
		{name: "another database setting", sql: "do $$ begin execute format('alter role %I in database postgres set statement_timeout = %L', current_user, '30s'); end $$;", isolated: true},
		{name: "setting beside a role change", sql: "do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); create role ib_setting_role; end $$;", isolated: true},
		{name: "sequence column dependency", sql: "alter sequence public.t_c_seq owned by public.t.c;"},
		{name: "sequence role ownership", sql: "alter sequence public.t_c_seq owner to ib_sequence_owner;", isolated: true},
		{name: "table constraint without role work", sql: "alter table t add constraint t_positive check (c > 0);"},
		{name: "table role ownership", sql: "alter table t owner to ib_table_owner;", isolated: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			set := craftedSet(map[string]string{"0001_probe.up.sql": row.sql})
			if got := templateSetRoute(t, set).isolated; got != row.isolated {
				t.Errorf("the executable base requires isolation=%t, want %t", got, row.isolated)
			}
		})
	}
	t.Run("shared comment and ownership decisions", func(t *testing.T) {
		if !clusterRoleStatement(pgmigrate.TableStatement{Kind: pgmigrate.TableComment}) {
			t.Error("an unread comment scope selected shared execution")
		}
		for _, row := range []struct {
			name, sql   string
			base, added bool
		}{
			{name: "role comment", sql: "comment on role postgres is 'fixture';", base: true, added: true},
			{name: "database comment", sql: "comment on database postgres is 'fixture';", base: true, added: true},
			{name: "tablespace comment", sql: "comment on tablespace pg_default is 'fixture';", base: true, added: true},
			{name: "unlisted comment", sql: "comment on publication ib_p is 'fixture';", base: true, added: true},
			{name: "spaced built-in owner", sql: `alter table t owner to "pg_database_owner";`, base: true},
			{name: "adjacent built-in owner", sql: `alter table t owner to"pg_database_owner";`, base: true},
			{name: "own table comment", sql: "comment on table t is 'fixture';"},
			{name: "ordinary safe alter", sql: "alter table t set (fillfactor = 90);"},
			{name: "ordinary column addition", sql: "alter table t add column c2 integer;"},
			{name: "ownership words in a value", sql: "alter table t add constraint ib_note check (' owner to ' <> '');"},
		} {
			for _, body := range []struct {
				name, sql string
			}{
				{name: "top level", sql: row.sql},
				{name: "nested do", sql: "do $$ begin begin " + row.sql + " end; end $$;"},
				{name: "dormant function", sql: "create function ib_effect() returns void language plpgsql as $$ begin " + row.sql + " end $$;"},
				{name: "dormant procedure", sql: "create procedure ib_effect() language plpgsql as $$ begin " + row.sql + " end $$;"},
			} {
				t.Run(row.name+"/"+body.name, func(t *testing.T) {
					reading, err := pgmigrate.ReadPieces(body.sql)
					if err != nil || len(reading.Pieces) == 0 {
						t.Fatalf("read the decision witness: %v", err)
					}
					for _, piece := range reading.Pieces {
						if piece.Err != nil {
							t.Fatalf("read the decision witness's piece: %v", piece.Err)
						}
					}
					base := craftedSet(map[string]string{
						"0001_t.up.sql":      "create table t (c int);\ninsert into t values (1);\n",
						"0003_effect.up.sql": body.sql,
					})
					if got := templateSetRoute(t, base).isolated; got != row.base {
						t.Errorf("the executable base requires isolation=%t, want %t", got, row.base)
					}
					baseSet, err := pgmigrate.LoadBuilt(base, "migrations")
					if err != nil {
						t.Fatal(err)
					}
					head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base), map[string]string{"0002_read.up.sql": "select 1;"}), "migrations")
					if err != nil {
						t.Fatal(err)
					}
					if got := templateMigrationsRoute(baseSet, head).isolated; got != row.base {
						t.Errorf("the complete base with a lower-version addition requires isolation=%t, want %t", got, row.base)
					}
					base = craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int);\ninsert into t values (1);\n"})
					baseSet, err = pgmigrate.LoadBuilt(base, "migrations")
					if err != nil {
						t.Fatal(err)
					}
					head, err = pgmigrate.LoadBuilt(craftedSet(fsFiles(base), map[string]string{"0002_effect.up.sql": body.sql}), "migrations")
					if err != nil {
						t.Fatal(err)
					}
					if got := templateMigrationsRoute(baseSet, head).isolated; got != row.added {
						t.Errorf("the addition requires isolation=%t, want %t", got, row.added)
					}
				})
			}
		}
	})
	probe := "ib_cached_" + randomDatabaseSuffix(t)
	set := craftedSet(map[string]string{
		"0001_t.up.sql": "create table " + probe + " (c int);\ninsert into " + probe + " values (1);\n" +
			"comment on table " + probe + " is 'reusable';\nalter table " + probe + " set (fillfactor = 90);\n",
	})
	first := seededTemplateOf(t, "a role-free cache probe", set, "", nil)
	adminExec(t, first.admin, "alter database "+first.name+" with allow_connections true")
	conn, err := pgx.Connect(t.Context(), databaseOn(first.admin, first.name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), "insert into "+probe+" values (2)"); err != nil {
		_ = conn.Close(context.Background())
		t.Fatal(err)
	}
	_ = conn.Close(context.Background())
	adminExec(t, first.admin, "alter database "+first.name+" with allow_connections false")
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(set), one("grant select on table "+probe+" to public;\n")), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	second := seededTemplateOf(t, "the same role-free cache probe with a table grant", set, "", head)
	if second.isolated {
		t.Error("a table grant in the counting copy selected a private cluster")
	}
	store := openCountingCopy(t, second.admin, second.name)
	if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
		t.Fatalf("the table grant was refused: %v", run.refusals)
	}
	var got []int32
	if err := store.Pool.QueryRow(t.Context(), "select array_agg(c order by c) from "+probe).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []int32{1, 2}) {
		t.Errorf("the next safe consumer did not reuse the seeded base: rows %v, want [1 2]", got)
	}
}

func TestAddedMigrationsIsolationFollowsRoleChangesInABaseFunction(t *testing.T) {
	t.Parallel()
	base := craftedSet(map[string]string{
		"0001_f.up.sql": "create function ib_make_role() returns void language plpgsql as $$ begin create role ib_called nologin; grant ib_called to current_user with set true, inherit false; end $$;\n",
	})
	baseSet, err := pgmigrate.LoadBuilt(base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base), one("select ib_make_role();\n")), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if !templateMigrationsRoute(baseSet, head).isolated {
		t.Error("a call into the base's role-mutating function selected the shared cluster")
	}
	t.Run("a trigger fired by an added update", func(t *testing.T) {
		role := "ib_trigger_" + randomDatabaseSuffix(t)
		base := craftedSet(map[string]string{
			"0001_t.up.sql": "create table t (c int primary key);\ninsert into t values (1);\n" +
				"create view v as select * from t;\n" +
				"create table p (c int) partition by range (c);\n" +
				"create table p1 partition of p for values from (0) to (10);\ninsert into p values (1);\n" +
				"create function ib_make_role() returns trigger language plpgsql as $$ begin create role " + role + " nologin; grant " + role + " to current_user with set true, inherit false; return new; end $$;\n" +
				"create trigger ib_make_role before update on t for each row execute function ib_make_role();\n" +
				"create trigger ib_make_role before update on p1 for each row execute function ib_make_role();\n",
		})
		source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), base, nil, true)
		dump := dumpSeededFixture(t, source)
		if readSeededTemplateMade(t, dump).Isolated {
			t.Fatal("the dormant trigger changed the seeded database's role dependencies")
		}
		for _, row := range []struct {
			name, sql, table string
			dumped           bool
		}{
			{name: "direct without dump", sql: "update public.t set c = c + 1;\n", table: "t"},
			{name: "direct with dump", sql: "update public.t set c = c + 1;\n", table: "t", dumped: true},
			{name: "updatable view with dump", sql: "update public.v set c = c + 1;\n", table: "t", dumped: true},
			{name: "updatable view without dump", sql: "update public.v set c = c + 1;\n", table: "t"},
			{name: "renamed target with dump", sql: "alter table t rename to renamed;\nupdate public.renamed set c = c + 1;\n", table: "renamed", dumped: true},
			{name: "renamed target without dump", sql: "alter table t rename to renamed;\nupdate public.renamed set c = c + 1;\n", table: "renamed"},
			{name: "partition parent with dump", sql: "update public.p set c = c + 1;\n", table: "p", dumped: true},
			{name: "partition parent without dump", sql: "update public.p set c = c + 1;\n", table: "p"},
		} {
			t.Run(row.name, func(t *testing.T) {
				head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base), one(row.sql)), "migrations")
				if err != nil {
					t.Fatal(err)
				}
				dumpVariable := ""
				if row.dumped {
					dumpVariable = dump
				}
				template := seededTemplateOf(t, "a dormant role-mutating base trigger", base, dumpVariable, head)
				if !template.isolated {
					t.Fatal("the base trigger's consumer selected the shared cluster")
				}
				store := openCountingCopy(t, template.admin, template.name)
				if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
					t.Fatalf("the update that fires the role-mutating trigger was refused: %v", run.refusals)
				}
				var faithful bool
				if err := store.Pool.QueryRow(t.Context(), `select
					exists (select from pg_roles where rolname = $1)
					and exists (select from pg_auth_members m join pg_roles r on r.oid = m.roleid
						where r.rolname = $1 and m.member = (select oid from pg_roles where rolname = current_user)
						and m.set_option and not m.inherit_option)
					and exists (select from `+pgx.Identifier{row.table}.Sanitize()+` where c = 2)`, role).Scan(&faithful); err != nil {
					t.Fatal(err)
				}
				if !faithful {
					t.Error("the added update did not run the base trigger with its private role membership")
				}
			})
		}
	})
	t.Run("a lower version calls an already applied higher version", func(t *testing.T) {
		role := "ib_higher_" + randomDatabaseSuffix(t)
		base := craftedSet(map[string]string{
			"0001_t.up.sql": "create table t (c int);\ninsert into t values (1);\n",
			"0003_f.up.sql": "create function ib_make_role() returns void language plpgsql as $$ begin create role " + role + " nologin; grant " + role + " to current_user with set true, inherit false; end $$;\n",
		})
		source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), base, nil, true)
		dump := dumpSeededFixture(t, source)
		if readSeededTemplateMade(t, dump).Isolated {
			t.Fatal("the dormant function changed the seeded database's role dependencies")
		}
		head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base), one("select ib_make_role();\n")), "migrations")
		if err != nil {
			t.Fatal(err)
		}
		template := seededTemplateOf(t, "an already-applied higher-version role function", base, dump, head)
		if !template.isolated {
			t.Fatal("the lower-version call into the base selected the shared cluster")
		}
		store := openCountingCopy(t, template.admin, template.name)
		if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
			t.Fatalf("the lower-version call was refused: %v", run.refusals)
		}
		var faithful bool
		if err := store.Pool.QueryRow(t.Context(), `select exists
			(select from pg_auth_members m join pg_roles r on r.oid = m.roleid
			where r.rolname = $1 and m.member = (select oid from pg_roles where rolname = current_user)
			and m.set_option and not m.inherit_option)`, role).Scan(&faithful); err != nil {
			t.Fatal(err)
		}
		if !faithful {
			t.Error("the lower-version addition lost the higher-version function's private membership")
		}
	})
}

func TestAddedMigrationsTemplateConsumerPreservesBaseClusterPrivileges(t *testing.T) {
	t.Parallel()
	base := craftedSet(map[string]string{
		"0001_t.up.sql": "create table t (c int);\ninsert into t values (1);\ngrant create on database postgres to public;\n",
	})
	source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), base, nil, true)
	dump := dumpSeededFixture(t, source)
	if readSeededTemplateMade(t, dump).Isolated {
		t.Fatal("the database grant unexpectedly changed the writer's role dependencies")
	}
	const query = "select exists (select from pg_database cross join lateral aclexplode(datacl) a where datname = 'postgres' and a.grantee = 0 and a.privilege_type = 'CREATE')"
	reference := openCountingCopy(t, source.admin, source.name)
	var want bool
	if err := reference.Pool.QueryRow(t.Context(), query).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if !want {
		t.Fatal("the independently migrated base did not apply its database grant")
	}
	admin := adminDatabaseURL(t)
	conn, err := pgx.Connect(t.Context(), admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var login string
	if err := conn.QueryRow(t.Context(), "select current_user::text").Scan(&login); err != nil {
		t.Fatal(err)
	}
	loginBefore := templateRoleState(t, conn, login)
	var before bool
	if err := conn.QueryRow(t.Context(), query).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		sql  string
	}{
		{name: "base alone"},
		{name: "with a private addition", sql: "create role ib_grant_consumer nologin;\ngrant ib_grant_consumer to current_user with set true, inherit false;\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base), one(row.sql)), "migrations")
			if err != nil {
				t.Fatal(err)
			}
			template := seededTemplateOf(t, "a base with a cluster-wide database grant", base, dump, head)
			if !template.isolated {
				t.Fatal("the base's database grant selected the shared cluster")
			}
			store := openCountingCopy(t, template.admin, template.name)
			if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
				t.Fatalf("the database grant's consumer was refused: %v", run.refusals)
			}
			var got bool
			if err := store.Pool.QueryRow(t.Context(), query).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("the template consumer's database grant is %t, want the independently migrated base's %t", got, want)
			}
		})
	}
	var after bool
	if err := conn.QueryRow(t.Context(), query).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Error("the base's database grant changed the shared cluster")
	}
	if templateRoleState(t, conn, login) != loginBefore {
		t.Error("the template consumer changed the shared login's authority, settings or memberships")
	}
}

func TestAddedMigrationsReplaySharedCommentsAndBuiltinOwnershipPrivately(t *testing.T) {
	t.Parallel()
	base := craftedSet(map[string]string{
		"0001_t.up.sql": `create table t (c int);
insert into t values (1);
create table owned_spaced (c int);
create table owned_adjacent (c int);
alter table owned_spaced owner to "pg_database_owner";
alter table owned_adjacent owner to"pg_database_owner";
comment on role postgres is 'ib_required_role_comment';
comment on database postgres is 'ib_required_database_comment';
`,
	})
	if !templateSetRoute(t, base).isolated {
		t.Fatal("the executable base selected shared execution")
	}
	sharedAdmin := adminDatabaseURL(t)
	shared, err := pgx.Connect(t.Context(), sharedAdmin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close(context.Background())
	sharedDescriptions := func() string {
		t.Helper()
		var state string
		if err := shared.QueryRow(t.Context(), `select jsonb_build_array(
			shobj_description((select oid from pg_roles where rolname = 'postgres'), 'pg_authid'),
			shobj_description((select oid from pg_database where datname = 'postgres'), 'pg_database'))::text`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := sharedDescriptions()
	var login string
	if err := shared.QueryRow(t.Context(), "select current_user::text").Scan(&login); err != nil {
		t.Fatal(err)
	}
	loginBefore := templateRoleState(t, shared, login)
	const catalogState = `select
		coalesce(shobj_description((select oid from pg_roles where rolname = 'postgres'), 'pg_authid') = 'ib_required_role_comment', false),
		coalesce(shobj_description((select oid from pg_database where datname = 'postgres'), 'pg_database') = 'ib_required_database_comment', false),
		(select count(*) = 2 from pg_class c join pg_roles r on r.oid = c.relowner
			where c.oid in ('public.owned_spaced'::regclass, 'public.owned_adjacent'::regclass)
			and r.rolname = 'pg_database_owner'
			and c.relowner = (select oid from pg_roles where rolname = 'pg_database_owner'))`
	requireState := func(t *testing.T, q pgmigrate.Querier, want bool) {
		t.Helper()
		var roleComment, databaseComment, ownership bool
		if err := q.QueryRow(t.Context(), catalogState).Scan(&roleComment, &databaseComment, &ownership); err != nil {
			t.Fatal(err)
		}
		if roleComment != want || databaseComment != want || ownership != want {
			t.Fatalf("catalog state: role comment=%t database comment=%t built-in owners=%t, want each %t", roleComment, databaseComment, ownership, want)
		}
	}
	source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), base, nil, true)
	reference := openCountingCopy(t, source.admin, source.name)
	requireState(t, reference.Pool, true)
	dump := dumpSeededFixture(t, source)
	if readSeededTemplateMade(t, dump).Isolated {
		t.Fatal("the narrow fixture unexpectedly has a metadata role dependency")
	}
	t.Run("a private raw restore loses the required state", func(t *testing.T) {
		admin := isolatedTemplateAdmin(t)
		databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
		restoreDump(t, databaseURL, dump)
		conn, err := pgx.Connect(t.Context(), databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		requireState(t, conn, false)
	})
	const assertion = `do $$ begin
if shobj_description((select oid from pg_roles where rolname = 'postgres'), 'pg_authid') is distinct from 'ib_required_role_comment'
or shobj_description((select oid from pg_database where datname = 'postgres'), 'pg_database') is distinct from 'ib_required_database_comment'
or (select count(*) from pg_class c join pg_roles r on r.oid = c.relowner
	where c.oid in ('public.owned_spaced'::regclass, 'public.owned_adjacent'::regclass)
	and r.rolname = 'pg_database_owner'
	and c.relowner = (select oid from pg_roles where rolname = 'pg_database_owner')) <> 2
then raise exception 'required base catalog state was lost'; end if;
end $$;
`
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base), map[string]string{"0002_assert.up.sql": assertion}), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"without dump", "with dump"} {
		t.Run(route, func(t *testing.T) {
			input := ""
			if route == "with dump" {
				input = dump
			}
			template := seededTemplateOf(t, "a base with shared comments and built-in ownership", base, input, head)
			if !template.isolated {
				t.Fatal("the catalog-dependent base selected shared replay")
			}
			store := openCountingCopy(t, template.admin, template.name)
			requireState(t, store.Pool, true)
			if run := runAdded(t, t.Context(), store, head); len(run.refusals) != 0 {
				t.Fatalf("the catalog-dependent addition was refused: %v", run.refusals)
			}
			requireState(t, store.Pool, true)
		})
	}
	if after := sharedDescriptions(); after != before {
		t.Error("the private fixture changed a shared description")
	}
	if templateRoleState(t, shared, login) != loginBefore {
		t.Error("the private fixture changed the shared login's authority, memberships or settings")
	}
}
