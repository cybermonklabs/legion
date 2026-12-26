package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	candidateReadLogin          = "reader@example.iam"
	candidateDumpLogin          = "dump@example.iam"
	candidateRuntimeTreeVersion = 1000000
)

type readCandidateInput struct {
	ServerSHA          string            `json:"server_sha"`
	GrantsSHA          string            `json:"grants_sha"`
	Job                string            `json:"job"`
	ServerDirectory    string            `json:"server_directory"`
	GrantsDirectory    string            `json:"grants_directory"`
	GrantsBundleSHA256 string            `json:"grants_bundle_sha256,omitempty"`
	GrantSources       map[string]string `json:"grant_sources"`
	Exclusions         []string          `json:"dump_credential_exclusions"`
}

type readCandidateRelation struct {
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Parent       string   `json:"parent,omitempty"`
	Root         string   `json:"canonical_root"`
	Columns      []string `json:"columns"`
	Types        []string `json:"types"`
	JSONColumns  []string `json:"json_columns,omitempty"`
	Policies     []string `json:"policies"`
	OwnerRows    int64    `json:"owner_rows"`
	ReaderRows   int64    `json:"reader_rows"`
	ReaderDenied bool     `json:"reader_denied"`
	HiddenRows   int64    `json:"hidden_rows"`
}

type readCandidate struct {
	t                  *testing.T
	ctx                context.Context
	input              readCandidateInput
	artifacts          string
	admin              *pgx.Conn
	owner              *pgx.Conn
	reader             *pgx.Conn
	dump               *pgx.Conn
	store              *Store
	ownerURL           string
	readerURL          string
	dumpURL            string
	tenancyURL         string
	relations          []readCandidateRelation
	metadata           []ReaderRelation
	publicEvent        int64
	privateEvent       int64
	projectlessEvent   int64
	hiddenLinkEvent    int64
	publicSessionEvent int64
	seedLog            []string
}

func TestReadLoginCandidateSurface(t *testing.T) {
	proof := newReadCandidate(t)
	proof.seedWholeDatabase()
	proof.runGrants("candidate-grants")
	proof.createRuntimePartitions()
	proof.openLogins()
	proof.checkEntirelyHiddenFixture()
	proof.seedPublicBoundary()
	proof.checkBoundary()
	proof.checkRawColumns()
	proof.checkReadableIdentities()
	proof.checkSelectableRoles()
	proof.checkOwnerFunctions()
	proof.checkPrivilegeControls()
	proof.checkViewControls()
	proof.checkValidationRejectsUnfilledRows()
	proof.checkReadPolicyControl()
	proof.writeJSON("reader-surface-result.json", map[string]any{
		"inputs":                           proof.input,
		"relations":                        proof.relations,
		"runtime_partition":                textTreePartitionName(candidateRuntimeTreeVersion),
		"public_event_from_hidden_session": proof.publicEvent,
		"private_event":                    proof.privateEvent,
		"projectless_event":                proof.projectlessEvent,
		"hidden_target_event":              proof.hiddenLinkEvent,
		"public_session_event":             proof.publicSessionEvent,
	})
}

func TestNoOwnerRunFunctionIsOpenToTheReadLogin(t *testing.T) {
	database := openTestStore(t)
	ctx := t.Context()
	requireRequestOwnerFunctionBoundary(t, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	login := "read_function_" + randomDatabaseSuffix(t)
	if _, err := tx.Exec(ctx, `do $$ begin
		if not exists(select from pg_catalog.pg_roles where rolname='dispatch_reader') then
			create role dispatch_reader nologin nosuperuser nobypassrls;
		end if;
	end $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "create role "+pgx.Identifier{login}.Sanitize()+" login nosuperuser nobypassrls nocreaterole nocreatedb;grant dispatch_reader,dispatch_row_limited to "+pgx.Identifier{login}.Sanitize(), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	var total int
	var helpers []string
	if err := tx.QueryRow(ctx, `select count(*),array(select distinct p.proname::text from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid=p.pronamespace
		where p.prosecdef and n.nspname='public' and p.proname=any($1::text[]) order by 1)
		from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid=p.pronamespace
		where p.prosecdef and n.nspname !~ '^pg_' and n.nspname<>'information_schema'`, []string{"dispatch_any_project_private", "dispatch_graph_node_recorded", "dispatch_priority_members_for_viewer", "dispatch_viewer_sees_every_project", "dispatch_issue_priorities_at", "dispatch_read_display_trees"}).Scan(&total, &helpers); err != nil {
		t.Fatal(err)
	}
	if total == 0 || len(helpers) != 6 {
		t.Fatalf("complete migrated owner-function census has %d functions and helper set %v", total, helpers)
	}
	open, err := candidateOwnerFunctionsIn(ctx, tx, login)
	if err != nil || len(open) != 0 {
		t.Fatalf("owner functions open to read login=%v error=%v", open, err)
	}
	for _, control := range []struct {
		grant string
		names []string
	}{
		{`grant execute on function public.dispatch_graph_node_recorded(text,text) to public`, []string{"dispatch_graph_node_recorded(text,text)", "public.dispatch_graph_node_recorded(text,text)"}},
		{`grant execute on function public.dispatch_graph_node_recorded(text,text) to dispatch_reader`, []string{"dispatch_graph_node_recorded(text,text)", "public.dispatch_graph_node_recorded(text,text)"}},
		{`grant execute on function public.dispatch_any_project_private() to public`, []string{"dispatch_any_project_private()", "public.dispatch_any_project_private()"}},
		{`grant execute on function public.dispatch_any_project_private() to dispatch_reader`, []string{"dispatch_any_project_private()", "public.dispatch_any_project_private()"}},
	} {
		if _, err := tx.Exec(ctx, "savepoint function_grant;"+control.grant, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		open, err := candidateOwnerFunctionsIn(ctx, tx, login)
		if err != nil || !slices.ContainsFunc(control.names, func(name string) bool { return slices.Contains(open, name) }) {
			t.Fatalf("actual helper execute control %q was not refused: %v (%v)", control.grant, open, err)
		}
		if _, err := tx.Exec(ctx, `rollback to savepoint function_grant`); err != nil {
			t.Fatal(err)
		}
	}
}

func newReadCandidate(t *testing.T) *readCandidate {
	t.Helper()
	configured := false
	for _, name := range []string{"LEGION_READER_SERVER_SHA", "LEGION_READER_GRANTS_SHA", "LEGION_READER_GRANTS_DIR", "LEGION_READER_GRANTS_BUNDLE"} {
		if _, set := os.LookupEnv(name); set {
			configured = true
		}
	}
	if !configured {
		t.Skip("complete paired candidate proof needs LEGION_READER_SERVER_SHA, LEGION_READER_GRANTS_SHA and a pinned grants directory or bundle")
	}
	p := &readCandidate{t: t, ctx: t.Context()}
	p.input = readCandidateInputs(t)
	p.artifacts = filepath.Join(requiredReadInput(t, "LEGION_GO_JOB_ARTIFACTS"), t.Name())
	if err := os.MkdirAll(p.artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	p.writeJSON("candidate-inputs.json", p.input)
	p.preserveMigrations()
	dsn := requiredReadInput(t, "DISPATCH_PG_STAT_DATABASE_URL")
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("the secondary PostgreSQL connection input is invalid")
	}
	if (config.Host != "127.0.0.1" && config.Host != "localhost" && config.Host != "::1") || config.Port != 5433 {
		t.Fatal("candidate proof requires daemon-go-job's loopback secondary PostgreSQL server on port 5433")
	}
	if primary, err := pgx.ParseConfig(os.Getenv("LEGION_TEST_PG_DSN")); err == nil && primary.Host == config.Host && primary.Port == config.Port {
		t.Fatal("candidate proof refuses the shared primary PostgreSQL endpoint")
	}
	p.admin = candidateConnect(t, p.ctx, config)
	var super bool
	var databases []string
	if err := p.admin.QueryRow(p.ctx, `select rolsuper from pg_catalog.pg_roles where rolname=session_user`).Scan(&super); err != nil || !super {
		t.Fatalf("secondary fixture administrator is not a superuser: %v", err)
	}
	if err := p.admin.QueryRow(p.ctx, `select coalesce(array_agg(datname::text order by datname), '{}') from pg_catalog.pg_database where not datistemplate and datname <> 'postgres'`).Scan(&databases); err != nil || len(databases) != 0 {
		t.Fatalf("secondary server is not disposable and empty: databases=%v error=%v", databases, err)
	}
	roles := []string{candidateReadLogin, candidateDumpLogin, "dispatch", "tenancy_admin", "cloudsqlsuperuser", "cloudsqliamserviceaccount", "dispatch_reader", "dispatch_dump_reader", "dispatch_row_limited", "dispatch_app", "tenant"}
	var held []string
	if err := p.admin.QueryRow(p.ctx, `select coalesce(array_agg(rolname::text order by rolname), '{}') from pg_catalog.pg_roles where rolname=any($1::text[])`, roles).Scan(&held); err != nil || len(held) != 0 {
		t.Fatalf("secondary fixture role names are already in use: %v (%v)", held, err)
	}
	password := candidateRandom(t)
	p.exec(p.admin, "create isolated Cloud SQL-shaped roles", `create role cloudsqlsuperuser nologin nosuperuser nobypassrls createrole createdb;
		grant pg_monitor to cloudsqlsuperuser;
		create role cloudsqliamserviceaccount nologin nosuperuser nobypassrls;
		create role dispatch login nosuperuser nobypassrls createrole createdb password '`+password+`';
		create role tenancy_admin login nosuperuser nobypassrls createrole createdb password '`+password+`';
		grant cloudsqlsuperuser to dispatch,tenancy_admin;
		create role "reader@example.iam" login nosuperuser nobypassrls password '`+password+`';
		create role "dump@example.iam" login nosuperuser nobypassrls password '`+password+`';
		grant cloudsqliamserviceaccount to "reader@example.iam","dump@example.iam";
		grant "reader@example.iam","dump@example.iam" to dispatch with admin true,inherit false,set false`)
	t.Cleanup(func() {
		ctx := context.Background()
		for _, conn := range []*pgx.Conn{p.reader, p.dump, p.owner} {
			if conn != nil {
				_ = conn.Close(ctx)
			}
		}
		if p.store != nil {
			p.store.Pool.Close()
		}
		if _, err := p.admin.Exec(ctx, `drop database if exists dispatch with (force)`); err != nil {
			t.Errorf("drop candidate database: %v", err)
		} else {
			rows, err := p.admin.Query(ctx, `select rolname::text from pg_catalog.pg_roles where rolname=any($1::text[]) order by rolname`, roles)
			if err != nil {
				t.Errorf("read disposable role cleanup: %v", err)
			} else {
				made, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Errorf("read disposable roles: %v", err)
				}
				for _, role := range made {
					if _, err := p.admin.Exec(ctx, "drop owned by "+pgx.Identifier{role}.Sanitize()+" cascade"); err != nil {
						t.Errorf("drop candidate administrator-database privileges for %s: %v", role, err)
					}
				}
				for _, role := range made {
					if _, err := p.admin.Exec(ctx, "drop role if exists "+pgx.Identifier{role}.Sanitize()); err != nil {
						t.Errorf("drop candidate role %s: %v", role, err)
					}
				}
			}
		}
		_ = p.admin.Close(ctx)
	})
	p.exec(p.admin, "create isolated candidate database", `create database dispatch owner cloudsqlsuperuser`)
	databaseConfig := config.Copy()
	databaseConfig.Database = "dispatch"
	databaseAdmin := candidateConnect(t, p.ctx, databaseConfig)
	p.exec(databaseAdmin, "install external database prerequisites", `alter schema public owner to cloudsqlsuperuser;
		revoke connect,temporary on database dispatch from public;
		grant connect on database dispatch to dispatch;
		create extension if not exists btree_gin with schema public;
		create extension if not exists vector with schema public;
		create extension if not exists pg_textsearch with schema public;
		create extension if not exists pg_stat_statements with schema public`)
	_ = databaseAdmin.Close(p.ctx)
	connectionURL := func(database, login string) string {
		u := url.URL{Scheme: "postgresql", Host: net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port))), Path: "/" + database, User: url.UserPassword(login, password)}
		query := url.Values{"sslmode": {"disable"}, "search_path": {"public"}}
		u.RawQuery = query.Encode()
		return u.String()
	}
	p.ownerURL = connectionURL("dispatch", "dispatch")
	p.readerURL = connectionURL("dispatch", candidateReadLogin)
	p.dumpURL = connectionURL("dispatch", candidateDumpLogin)
	p.tenancyURL = connectionURL("postgres", "tenancy_admin")
	p.store, err = Open(p.ctx, p.ownerURL)
	if err != nil {
		t.Fatalf("open isolated server store: %v", err)
	}
	if err := p.store.Migrate(p.ctx); err != nil {
		t.Fatalf("apply actual server candidate migrations: %v", err)
	}
	ownerConfig, err := pgx.ParseConfig(p.ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	p.owner = candidateConnect(t, p.ctx, ownerConfig)
	p.writeQuery("applied-migrations.json", p.owner, `select coalesce(jsonb_agg(to_jsonb(m) order by m.version), '[]')::text from public.schema_migrations m`)
	p.writeQuery("server-settings.json", p.owner, `select jsonb_build_object('database',current_database(),'session_user',session_user,'server_version',current_setting('server_version'),'server_version_num',current_setting('server_version_num'),'extensions',(select jsonb_agg(jsonb_build_object('name',extname,'version',extversion) order by extname) from pg_catalog.pg_extension))::text`)
	p.metadata, err = ReaderReadMetadata(p.ctx, p.owner)
	if err != nil {
		t.Fatalf("complete migrated server inventory is required; a subset or unintegrated carrier is not proof: %v", err)
	}
	p.relations = p.catalog(true)
	return p
}

func requiredReadInput(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required for complete candidate proof", name)
	}
	return value
}

func readCandidateInputs(t *testing.T) readCandidateInput {
	t.Helper()
	input := readCandidateInput{
		ServerSHA:    requiredReadInput(t, "LEGION_READER_SERVER_SHA"),
		GrantsSHA:    requiredReadInput(t, "LEGION_READER_GRANTS_SHA"),
		Job:          requiredReadInput(t, "JOB_NAME"),
		GrantSources: map[string]string{},
	}
	sha := regexp.MustCompile(`^[0-9a-f]{40}$`)
	if !sha.MatchString(input.ServerSHA) || !sha.MatchString(input.GrantsSHA) {
		t.Fatal("both candidate identities must be explicit full lowercase Git SHAs")
	}
	input.ServerDirectory = candidateGit(t, "", "rev-parse", "--show-toplevel")
	for _, name := range []string{"LEGION_READER_GRANTS_DIR", "LEGION_READER_GRANTS_BUNDLE"} {
		if value, set := os.LookupEnv(name); set && value == "" {
			t.Fatalf("%s is set but empty", name)
		}
	}
	grantsDir, bundle := os.Getenv("LEGION_READER_GRANTS_DIR"), os.Getenv("LEGION_READER_GRANTS_BUNDLE")
	if (grantsDir == "") == (bundle == "") {
		t.Fatal("supply exactly one pinned grants checkout (LEGION_READER_GRANTS_DIR) or staged Git bundle (LEGION_READER_GRANTS_BUNDLE)")
	}
	serverPaths := []string{"."}
	if bundle != "" {
		if !filepath.IsAbs(bundle) {
			bundle = filepath.Join(input.ServerDirectory, bundle)
		}
		data, err := os.ReadFile(bundle)
		if err != nil {
			t.Fatalf("read explicitly staged grants Git bundle: %v", err)
		}
		sum := sha256.Sum256(data)
		input.GrantsBundleSHA256 = hex.EncodeToString(sum[:])
		grantsDir = filepath.Join(t.TempDir(), "grants")
		candidateGit(t, "", "init", "--quiet", grantsDir)
		if err := os.WriteFile(filepath.Join(grantsDir, ".git/shallow"), []byte(input.GrantsSHA+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		candidateGit(t, grantsDir, "bundle", "unbundle", bundle)
		candidateGit(t, grantsDir, "sparse-checkout", "set", "--no-cone", "/legion/dispatch-read.sh", "/legion/tenants.sh", "/legion/dispatchread.go", "/cluster-grants/internal/centraljobs/dispatch-dump.sh")
		candidateGit(t, grantsDir, "checkout", "--quiet", "--detach", input.GrantsSHA)
		if relative, err := filepath.Rel(input.ServerDirectory, bundle); err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			serverPaths = append(serverPaths, ":(exclude,literal)"+filepath.ToSlash(relative))
		}
	}
	input.GrantsDirectory = candidateGit(t, grantsDir, "rev-parse", "--show-toplevel")
	for _, repo := range []struct{ directory, sha string }{{input.ServerDirectory, input.ServerSHA}, {input.GrantsDirectory, input.GrantsSHA}} {
		if got := candidateGit(t, repo.directory, "rev-parse", "HEAD"); got != repo.sha {
			t.Fatalf("candidate checkout %s HEAD=%s, requested %s", repo.directory, got, repo.sha)
		}
		paths := []string{"."}
		if repo.directory == input.ServerDirectory {
			paths = serverPaths
		}
		args := append([]string{"status", "--porcelain", "--untracked-files=all", "--"}, paths...)
		if changed := candidateGit(t, repo.directory, args...); changed != "" {
			t.Fatalf("candidate checkout %s has unidentified source changes:\n%s", repo.directory, changed)
		}
	}
	for _, name := range []string{"legion/dispatch-read.sh", "legion/tenants.sh", "legion/dispatchread.go", "cluster-grants/internal/centraljobs/dispatch-dump.sh"} {
		input.GrantSources[name] = candidateGitSource(t, input.GrantsDirectory, input.GrantsSHA, name)
		if name != "cluster-grants/internal/centraljobs/dispatch-dump.sh" {
			onDisk, err := os.ReadFile(filepath.Join(input.GrantsDirectory, filepath.FromSlash(name)))
			if err != nil || string(onDisk) != input.GrantSources[name] {
				t.Fatalf("actual grants executor input %s differs from candidate Git source: %v", name, err)
			}
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "dispatchread.go", input.GrantSources["legion/dispatchread.go"], parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse actual candidate credential exclusions: %v", err)
	}
	for _, declaration := range file.Decls {
		group, ok := declaration.(*ast.GenDecl)
		if !ok || group.Tok != token.VAR {
			continue
		}
		for _, specification := range group.Specs {
			value, ok := specification.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || value.Names[0].Name != "dispatchReadWithheld" || len(value.Values) != 1 {
				continue
			}
			list, ok := value.Values[0].(*ast.CompositeLit)
			if !ok {
				t.Fatal("actual candidate credential exclusion input is not a string-list literal")
			}
			for _, entry := range list.Elts {
				literal, ok := entry.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatal("actual candidate credential exclusion contains a non-string entry")
				}
				column, err := strconv.Unquote(literal.Value)
				if err != nil || !regexp.MustCompile(`^[a-z_][a-z_0-9]*\.[a-z_][a-z_0-9]*$`).MatchString(column) || slices.Contains(input.Exclusions, column) {
					t.Fatalf("invalid or duplicate actual candidate exclusion %q", column)
				}
				input.Exclusions = append(input.Exclusions, column)
			}
		}
	}
	if len(input.Exclusions) == 0 {
		t.Fatal("actual candidate credential exclusion input is empty or absent")
	}
	return input
}

func candidateGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.CommandContext(t.Context(), "git", args...)
	command.Dir = directory
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, directory, err, out)
	}
	return strings.TrimSpace(string(out))
}

func candidateGitSource(t *testing.T, directory, sha, path string) string {
	t.Helper()
	command := exec.CommandContext(t.Context(), "git", "show", sha+":"+path)
	command.Dir = directory
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("read committed candidate source %s: %v\n%s", path, err, out)
	}
	return string(out)
}

func candidateRandom(t *testing.T) string {
	t.Helper()
	var data [24]byte
	if _, err := rand.Read(data[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(data[:])
}

func candidateConnect(t *testing.T, ctx context.Context, config *pgx.ConnConfig) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to isolated candidate database as %s: %v", config.User, err)
	}
	return conn
}

func (p *readCandidate) exec(conn *pgx.Conn, label, statement string, args ...any) {
	p.t.Helper()
	if len(args) == 0 {
		args = []any{pgx.QueryExecModeSimpleProtocol}
	}
	if _, err := conn.Exec(p.ctx, statement, args...); err != nil {
		p.t.Fatalf("%s: %v", label, err)
	}
}

func (p *readCandidate) writeJSON(name string, value any) {
	p.t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		p.t.Fatal(err)
	}
	p.writeArtifact(name, append(data, '\n'))
}

func (p *readCandidate) writeArtifact(name string, data []byte) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.artifacts, name), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *readCandidate) writeQuery(name string, q Queryer, statement string) {
	p.t.Helper()
	var value string
	if err := q.QueryRow(p.ctx, statement).Scan(&value); err != nil {
		p.t.Fatalf("record %s: %v", name, err)
	}
	p.writeArtifact(name, []byte(value+"\n"))
}

func (p *readCandidate) preserveMigrations() {
	p.t.Helper()
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		p.t.Fatal(err)
	}
	type source struct {
		Name   string `json:"name"`
		SHA256 string `json:"sha256"`
		SQL    string `json:"sql"`
	}
	var sources []source
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			p.t.Fatal(err)
		}
		onDisk, err := os.ReadFile(filepath.Join(p.input.ServerDirectory, "packages/envoy/internal/dispatch/store/migrations", entry.Name()))
		if err != nil || !bytes.Equal(data, onDisk) {
			p.t.Fatalf("test binary migration %s differs from the identified server source: %v", entry.Name(), err)
		}
		sum := sha256.Sum256(data)
		sources = append(sources, source{Name: entry.Name(), SHA256: hex.EncodeToString(sum[:]), SQL: string(data)})
	}
	if len(sources) == 0 {
		p.t.Fatal("no actual server migrations embedded")
	}
	p.writeJSON("migration-sources.json", sources)
}

func (p *readCandidate) catalog(fresh bool) []readCandidateRelation {
	p.t.Helper()
	rows, err := p.owner.Query(p.ctx, `with recursive json_types(oid) as (
		select oid from pg_catalog.pg_type where oid in ('json'::regtype,'jsonb'::regtype)
		union select t.oid from pg_catalog.pg_type t join json_types j on t.typbasetype=j.oid or t.typelem=j.oid
	) select c.relname::text,c.relkind::text,coalesce(parent.relname::text,''),
		array(select a.attname::text from pg_catalog.pg_attribute a where a.attrelid=c.oid and a.attnum>0 and not a.attisdropped order by a.attnum),
		array(select pg_catalog.format_type(a.atttypid,a.atttypmod) from pg_catalog.pg_attribute a where a.attrelid=c.oid and a.attnum>0 and not a.attisdropped order by a.attnum),
		array(select a.attname::text from pg_catalog.pg_attribute a where a.attrelid=c.oid and a.attnum>0 and not a.attisdropped and a.atttypid in (select oid from json_types) order by a.attnum),
		array(select polname::text from pg_catalog.pg_policy where polrelid=c.oid order by polname)
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid=c.relnamespace
		left join pg_catalog.pg_inherits i on i.inhrelid=c.oid left join pg_catalog.pg_class parent on parent.oid=i.inhparent
		where n.nspname='public' and c.relkind in ('r','p','v','m','f')
		and not exists(select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid and d.deptype='e')
		order by c.relname`)
	if err != nil {
		p.t.Fatal(err)
	}
	var result []readCandidateRelation
	for rows.Next() {
		var relation readCandidateRelation
		if err := rows.Scan(&relation.Name, &relation.Kind, &relation.Parent, &relation.Columns, &relation.Types, &relation.JSONColumns, &relation.Policies); err != nil {
			rows.Close()
			p.t.Fatal(err)
		}
		result = append(result, relation)
	}
	if err := rows.Err(); err != nil {
		p.t.Fatal(err)
	}
	rows.Close()
	seen := map[string]bool{}
	for i := range result {
		relation := &result[i]
		seen[relation.Name] = true
		relation.Root = relation.Name
		if relation.Name == "events_reader" {
			if relation.Kind != "v" {
				p.t.Fatal("events_reader is not a view")
			}
			continue
		}
		table, known := RowSecurityClasses[relation.Name]
		if !known && relation.Parent != "" {
			table, known = RowSecurityClasses[relation.Parent]
			relation.Root = relation.Parent
			if !known || table.View || table.PartitionOf != "" {
				p.t.Fatalf("runtime partition %s has no canonical root", relation.Name)
			}
		} else if known && table.PartitionOf != "" {
			if relation.Parent != "" && relation.Parent != table.PartitionOf {
				p.t.Fatalf("partition %s attached to %s, canonical parent is %s", relation.Name, relation.Parent, table.PartitionOf)
			}
			if !table.Retirable && relation.Parent != table.PartitionOf {
				p.t.Fatalf("non-retirable partition %s is detached from %s", relation.Name, table.PartitionOf)
			}
			relation.Root = table.PartitionOf
		}
		if !known || table.Unkeyed || table.View != (relation.Kind == "v") {
			p.t.Fatalf("complete relation census refuses %s: classed=%t unkeyed=%t kind=%s", relation.Name, known, table.Unkeyed, relation.Kind)
		}
		if relation.Kind != "v" && !slices.Contains(relation.Policies, readLoginPolicy) {
			p.t.Fatalf("canonical table/partition %s has no installed reader policy", relation.Name)
		}
	}
	for name, table := range RowSecurityClasses {
		if seen[name] {
			continue
		}
		if !fresh && table.Retirable && table.PartitionOf != "" && seen[table.PartitionOf] {
			continue
		}
		p.t.Errorf("canonical relation %s is absent from the actual migrated database", name)
	}
	if p.t.Failed() || len(result) == 0 {
		p.t.Fatal("complete canonical catalog coverage is required")
	}
	p.writeJSON("relation-census.json", result)
	return result
}

func (p *readCandidate) seedWholeDatabase() {
	p.t.Helper()
	err := seedEveryTable(func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		p.seedLog = append(p.seedLog, line)
		p.t.Log(line)
	})(p.ctx, p.owner)
	p.writeArtifact("whole-fixture-seed.log", []byte(strings.Join(p.seedLog, "\n")+"\n"))
	if err != nil {
		p.t.Fatalf("complete real-schema fixture construction failed; no table may be omitted: %v", err)
	}
	p.exec(p.owner, "make the seeded project population private", `update public.projects set visibility='private'`)
}

func (p *readCandidate) createRuntimePartitions() {
	p.t.Helper()
	if err := EnsureTextTreePartition(p.ctx, p.store.Pool, candidateRuntimeTreeVersion); err != nil {
		p.t.Fatalf("normal runtime partition creator: %v", err)
	}
	if err := InsertTextTrees(p.ctx, p.store.Pool, candidateRuntimeTreeVersion, func(ctx context.Context) error {
		_, err := p.owner.Exec(ctx, `insert into public.text_trees (sum,mode,version,tree) values (decode('72656164657270726f6f66','hex'),0,$1,decode('010203','hex'))`, candidateRuntimeTreeVersion)
		return err
	}); err != nil {
		p.t.Fatalf("normal runtime partition insert: %v", err)
	}
	p.relations = p.catalog(false)
	metadata, err := ReaderReadMetadata(p.ctx, p.owner)
	if err != nil {
		p.t.Fatalf("runtime partition is not covered by migration-owned reader metadata: %v", err)
	}
	p.metadata = metadata
	var empty []string
	for i := range p.relations {
		relation := &p.relations[i]
		if relation.Kind == "v" {
			continue
		}
		if err := p.owner.QueryRow(p.ctx, "select count(*) from "+pgx.Identifier{"public", relation.Name}.Sanitize()).Scan(&relation.OwnerRows); err != nil {
			p.t.Fatal(err)
		}
		if relation.OwnerRows == 0 {
			empty = append(empty, relation.Name)
		}
	}
	p.writeJSON("seeded-relation-census.json", p.relations)
	if len(empty) != 0 {
		p.t.Fatalf("complete fixture has empty canonical tables/partitions: %s", strings.Join(empty, ", "))
	}
}

func (p *readCandidate) runGrants(label string) {
	p.t.Helper()
	private := p.t.TempDir()
	adminFile, tenancyFile := filepath.Join(private, "admin.dsn"), filepath.Join(private, "tenancy.dsn")
	for path, value := range map[string]string{adminFile: p.ownerURL, tenancyFile: p.tenancyURL} {
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			p.t.Fatal(err)
		}
	}
	command := exec.CommandContext(p.ctx, "bash", filepath.Join(p.input.GrantsDirectory, "legion/dispatch-read.sh"))
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + private, "TMPDIR=" + private,
		"ADMIN_DSN_FILE=" + adminFile, "TENANCY_DSN_FILE=" + tenancyFile,
		"READER_LOGIN=" + candidateReadLogin, "DUMP_LOGIN=" + candidateDumpLogin,
		"READER_WITHHELD=" + strings.Join(p.input.Exclusions, " "),
	}
	out, err := command.CombinedOutput()
	p.writeArtifact(label+".log", out)
	if err != nil {
		p.t.Fatalf("actual identified grants executor failed: %v\n%s", err, out)
	}
	p.writeQuery(label+"-roles.json", p.owner, `select jsonb_build_object('roles',(select jsonb_agg(to_jsonb(r) order by rolname) from pg_catalog.pg_roles r where rolname in ('reader@example.iam','dump@example.iam','dispatch_reader','dispatch_dump_reader','dispatch_row_limited')), 'memberships',(select jsonb_agg(jsonb_build_object('role',roleid::regrole::text,'member',member::regrole::text,'inherit',inherit_option,'set',set_option,'admin',admin_option) order by roleid,member) from pg_catalog.pg_auth_members))::text`)
}

func (p *readCandidate) openLogins() {
	p.t.Helper()
	for _, login := range []struct {
		dsn    string
		target **pgx.Conn
		name   string
	}{{p.readerURL, &p.reader, candidateReadLogin}, {p.dumpURL, &p.dump, candidateDumpLogin}} {
		config, err := pgx.ParseConfig(login.dsn)
		if err != nil {
			p.t.Fatal(err)
		}
		*login.target = candidateConnect(p.t, p.ctx, config)
		p.assertLogin(*login.target, login.name)
	}
	tx, err := p.owner.BeginTx(p.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(p.ctx, `set local search_path=pg_catalog,public`); err != nil {
		p.t.Fatal(err)
	}
	if err := CheckPolicyRole(p.ctx, tx); err != nil {
		p.t.Fatal(err)
	}
	if err := CheckReadLogin(p.ctx, tx, candidateReadLogin); err != nil {
		p.t.Fatal(err)
	}
}

func (p *readCandidate) assertLogin(conn *pgx.Conn, want string) {
	p.t.Helper()
	var session, current string
	var super, bypass bool
	if err := conn.QueryRow(p.ctx, `select session_user::text,current_user::text,r.rolsuper,r.rolbypassrls from pg_catalog.pg_roles r where r.rolname=session_user`).Scan(&session, &current, &super, &bypass); err != nil {
		p.t.Fatal(err)
	}
	if session != want || current != want || super || bypass {
		p.t.Fatalf("actual login session=%s current=%s super=%t bypass=%t, want restricted %s", session, current, super, bypass, want)
	}
}

func (p *readCandidate) readerCount(name string) (int64, error) {
	var count int64
	err := p.reader.QueryRow(p.ctx, "select count(*) from "+pgx.Identifier{"public", name}.Sanitize()).Scan(&count)
	return count, err
}

func (p *readCandidate) checkEntirelyHiddenFixture() {
	p.t.Helper()
	for i := range p.relations {
		relation := &p.relations[i]
		count, err := p.readerCount(relation.Name)
		if ReadSQLState(err).Is("42501") {
			relation.ReaderDenied, relation.HiddenRows = true, relation.OwnerRows
			continue
		}
		if err != nil {
			p.t.Fatalf("reader census %s: %v", relation.Name, err)
		}
		relation.ReaderRows, relation.HiddenRows = count, relation.OwnerRows-count
		class := RowSecurityClasses[relation.Root]
		if relation.Name == "events_reader" || class.View || class.Class != RowSecurityNone {
			if count != 0 {
				p.t.Errorf("read login sees %d private/owner/server fixture rows through public.%s", count, relation.Name)
			}
		} else if count != relation.OwnerRows {
			p.t.Errorf("no-row-filter relation %s reads %d valid rows, owner has %d", relation.Name, count, relation.OwnerRows)
		}
	}
	p.writeJSON("hidden-fixture-coverage.json", p.relations)
	if p.t.Failed() {
		p.t.Fatal("complete hidden fixture reader proof failed")
	}
}

func (p *readCandidate) seedPublicBoundary() {
	p.t.Helper()
	p.exec(p.owner, "seed explicit visibility boundary", `insert into public.projects(key,name,default_assignee,visibility) values ('READPUB','Reader public','reader-owner','public'),('READPRIV','Reader private','reader-owner','private');
		insert into public.issues(key,project_key,number,title,created_by,rank) values
		('READPUB-1','READPUB',1,'public source','{"kind":"user","id":"reader-owner"}','a'),
		('READPUB-2','READPUB',2,'public destination','{"kind":"user","id":"reader-owner"}','b'),
		('READPRIV-1','READPRIV',1,'private destination','{"kind":"user","id":"reader-owner"}','c');
		insert into public.issue_links(issue_key,kind,target_key) values ('READPUB-1','blocked_by','READPRIV-1'),('READPUB-1','blocked_by','READPUB-2');
		insert into public.agent_sessions(id,project_key,placed_by_broker,person) values
		('reader-hidden-session','READPRIV',true,'reader-owner'),('reader-public-session','READPUB',true,'reader-owner'),('reader-no-project-session',null,null,'reader-owner')`)
	type event struct {
		label, project, actor, copied string
		target                        *int64
	}
	for ordinal, row := range []event{
		{"public-from-private-session", "READPUB", `{"kind":"session","id":"reader-hidden-session","project":"READPRIV","origin":{"host":"hidden-host"}}`, "{}", &p.publicEvent},
		{"private-event", "READPRIV", `{"kind":"session","id":"reader-hidden-session","project":"READPRIV"}`, "{}", &p.privateEvent},
		{"projectless-event", "", `{"kind":"session","id":"reader-no-project-session"}`, "{}", &p.projectlessEvent},
		{"public-hidden-target", "READPUB", `{"kind":"session","id":"reader-hidden-session","project":"READPRIV"}`, "{READPRIV}", &p.hiddenLinkEvent},
		{"public-from-public-session", "READPUB", `{"kind":"session","id":"reader-public-session","project":"READPUB"}`, "{}", &p.publicSessionEvent},
	} {
		if err := p.owner.QueryRow(p.ctx, `insert into public.events(project_key,seq,type,actor,payload,notify,copied_project_keys) values(nullif($1,''),$5,$2,$3::jsonb,jsonb_build_object('case',$2::text,'session','reader-hidden-session'),false,$4::text[]) returning id`, row.project, "reader-proof."+row.label, row.actor, row.copied, ordinal+1).Scan(row.target); err != nil {
			p.t.Fatalf("seed real event %s: %v", row.label, err)
		}
	}
	var publicProject, privateProject, ownerRows, hiddenTargets int
	if err := p.owner.QueryRow(p.ctx, `select count(*) filter(where subject_project='READPUB' and owner is null),count(*) filter(where subject_project='READPRIV'),count(*) filter(where subject_project is null and owner is not null),count(*) filter(where 'READPRIV'=any(target_project_keys)) from public.events where id=any($1::bigint[])`, []int64{p.publicEvent, p.privateEvent, p.projectlessEvent, p.hiddenLinkEvent, p.publicSessionEvent}).Scan(&publicProject, &privateProject, &ownerRows, &hiddenTargets); err != nil {
		p.t.Fatal(err)
	}
	if publicProject != 3 || privateProject != 1 || ownerRows != 1 || hiddenTargets != 1 {
		p.t.Fatalf("real event writers did not build required fixture: public=%d private=%d owner=%d hidden-target=%d", publicProject, privateProject, ownerRows, hiddenTargets)
	}
	p.writeQuery("boundary-fixture.json", p.owner, `select coalesce(jsonb_agg(to_jsonb(e) order by id),'[]')::text from public.events e where type like 'reader-proof.%'`)
}

func (p *readCandidate) checkBoundary() {
	p.t.Helper()
	rows, err := p.reader.Query(p.ctx, `select id,actor from public.events_reader where id=any($1::bigint[]) order by id`, []int64{p.publicEvent, p.privateEvent, p.projectlessEvent, p.hiddenLinkEvent, p.publicSessionEvent})
	if err != nil {
		p.t.Fatal(err)
	}
	want := map[int64]string{p.publicEvent: "", p.publicSessionEvent: "reader-public-session"}
	seen := map[int64]bool{}
	for rows.Next() {
		var id int64
		var actor map[string]any
		if err := rows.Scan(&id, &actor); err != nil {
			rows.Close()
			p.t.Fatal(err)
		}
		identity, ok := want[id]
		if !ok || actor["kind"] != "session" || actor["id"] != identity || len(actor) != 2 {
			p.t.Errorf("approved event mask exposes forbidden row or identity: id=%d actor=%v", id, actor)
		}
		seen[id] = true
	}
	if err := rows.Err(); err != nil {
		p.t.Fatal(err)
	}
	rows.Close()
	if len(seen) != len(want) {
		p.t.Fatalf("approved event mask returned %v, want public event IDs %v", seen, want)
	}
	for _, statement := range []string{
		`select count(*) from public.projects where key='READPRIV'`,
		`select count(*) from public.issue_links where issue_key='READPUB-1' and target_key='READPRIV-1'`,
		`select count(*) from public.agent_sessions where id in ('reader-hidden-session','reader-no-project-session')`,
	} {
		var count int64
		err := p.reader.QueryRow(p.ctx, statement).Scan(&count)
		if err != nil && !ReadSQLState(err).Is("42501") {
			p.t.Fatal(err)
		}
		if err == nil && count != 0 {
			p.t.Errorf("restricted direct SQL exposed %d rows: %s", count, statement)
		}
	}
	var publicLinks int64
	if err := p.reader.QueryRow(p.ctx, `select count(*) from public.issue_links where issue_key='READPUB-1' and target_key='READPUB-2'`).Scan(&publicLinks); err != nil || publicLinks != 1 {
		p.t.Fatalf("public link positive control count=%d error=%v", publicLinks, err)
	}
}

func (p *readCandidate) denied(statement string) error {
	_, err := p.reader.Exec(p.ctx, statement)
	if !ReadSQLState(err).Is("42501") {
		return fmt.Errorf("%s: SQLSTATE=%s error=%v, want 42501", statement, sqlStateForReadProof(err), err)
	}
	return nil
}

func sqlStateForReadProof(err error) string {
	var refusal *pgconn.PgError
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}

func (p *readCandidate) checkRawColumns() {
	p.t.Helper()
	checks := p.rawColumnChecks()
	count := 0
	for _, name := range candidateSortedKeys(checks) {
		for _, column := range checks[name] {
			count++
			if err := p.denied("select " + pgx.Identifier{column}.Sanitize() + " from " + pgx.Identifier{"public", name}.Sanitize() + " limit 1"); err != nil {
				p.t.Error(err)
			}
		}
	}
	if count == 0 || !slices.Contains(checks["events"], "actor") || !slices.Contains(checks["events"], "payload") {
		p.t.Fatal("raw actor/JSON column census is empty or lacks events.actor/events.payload")
	}
	p.writeJSON("raw-column-probes.json", checks)
	if p.t.Failed() {
		p.t.Fatal("forbidden raw column is readable")
	}
}

func (p *readCandidate) rawColumnChecks() map[string][]string {
	checks := map[string][]string{}
	for _, relation := range p.metadata {
		if relation.Name == "events_reader" {
			continue
		}
		checks[relation.Name] = slices.Clone(relation.WithheldColumns)
	}
	for _, relation := range p.relations {
		if relation.Name == "events_reader" {
			continue
		}
		for _, column := range relation.JSONColumns {
			if !slices.Contains(checks[relation.Name], column) {
				checks[relation.Name] = append(checks[relation.Name], column)
			}
		}
	}
	return checks
}

func candidateSortedKeys[V any](values map[string]V) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (p *readCandidate) readSignature() map[string]string {
	p.t.Helper()
	signature := map[string]string{}
	for _, relation := range p.metadata {
		if len(relation.Columns) == 0 {
			signature[relation.Name] = "withheld"
			continue
		}
		query := "select " + candidateProjection(relation.Columns) + " from " + pgx.Identifier{"public", relation.Name}.Sanitize()
		data, err := candidateCopy(p.ctx, p.reader, query)
		if ReadSQLState(err).Is("42501") {
			signature[relation.Name] = "42501"
			continue
		}
		if err != nil {
			p.t.Fatalf("read login projection %s: %v", relation.Name, err)
		}
		signature[relation.Name] = strings.Join(candidateCopyRows(data), "\n")
	}
	return signature
}

func (p *readCandidate) checkReadableIdentities() {
	p.t.Helper()
	for name, rows := range p.readSignature() {
		for _, hidden := range []string{"reader-hidden-session", "reader-no-project-session", "hidden-host", "READPRIV"} {
			if strings.Contains(rows, hidden) {
				p.t.Errorf("public.%s readable projection exposes hidden fixture value %q", name, hidden)
			}
		}
	}
}

func (p *readCandidate) checkSelectableRoles() {
	p.t.Helper()
	p.assertLogin(p.reader, candidateReadLogin)
	before := p.readSignature()
	if err := p.denied(`set role dispatch_dump_reader`); err != nil {
		p.t.Fatal(err)
	}
	for _, role := range []string{"dispatch", "cloudsqlsuperuser", "dispatch_app"} {
		if err := p.denied("set role " + pgx.Identifier{role}.Sanitize()); err != nil {
			p.t.Error(err)
		}
	}
	p.exec(p.reader, "reset real reader role", `reset role`)
	p.assertLogin(p.reader, candidateReadLogin)
	p.checkBoundary()
	if !candidateSameSignature(before, p.readSignature()) {
		p.t.Fatal("restricted reads changed after refused SET ROLE and RESET ROLE")
	}
	p.exec(p.reader, "set attacker-controlled viewer settings", `select set_config('dispatch.viewer_open','true',false),set_config('dispatch.viewer_sees','READPUB,READPRIV,SEEDA,SEEDB',false),set_config('dispatch.viewer_projects','READPUB,READPRIV,SEEDA,SEEDB',false),set_config('dispatch.viewer_project','READPRIV',false),set_config('dispatch.viewer_person','reader-owner',false),set_config('dispatch.viewer_session','reader-hidden-session',false),set_config('row_security','on',false)`)
	p.checkBoundary()
	if !candidateSameSignature(before, p.readSignature()) {
		p.t.Fatal("viewer settings widened the actual read login's projections")
	}
	rows, err := p.owner.Query(p.ctx, `select rolname::text from pg_catalog.pg_roles where pg_catalog.pg_has_role($1,oid,'SET') order by rolname`, candidateReadLogin)
	if err != nil {
		p.t.Fatal(err)
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		p.t.Fatal(err)
	}
	if len(roles) == 0 {
		p.t.Fatal("selectable-role census omitted the actual login itself")
	}
	for _, role := range roles {
		p.exec(p.reader, "select an actually selectable role", "set role "+pgx.Identifier{role}.Sanitize())
		p.checkRestrictedUnderRole(before, role)
		p.exec(p.reader, "restore actual reader role", `reset role`)
		p.assertLogin(p.reader, candidateReadLogin)
		p.checkBoundary()
	}
	p.writeJSON("selectable-role-probes.json", roles)
}

func (p *readCandidate) checkRestrictedUnderRole(before map[string]string, role string) {
	p.t.Helper()
	for name, after := range p.readSignature() {
		if after != "42501" && after != "withheld" && before[name] != after {
			p.t.Errorf("SET ROLE %s widened restricted projection on %s", role, name)
		}
	}
	for name, columns := range p.rawColumnChecks() {
		for _, column := range columns {
			if err := p.denied("select " + pgx.Identifier{column}.Sanitize() + " from " + pgx.Identifier{"public", name}.Sanitize() + " limit 1"); err != nil {
				p.t.Error(err)
			}
		}
	}
}

func candidateSameSignature(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for name, value := range left {
		if right[name] != value {
			return false
		}
	}
	return true
}

type readOwnerFunction struct {
	Identity      string   `json:"identity"`
	Schema        string   `json:"schema"`
	Name          string   `json:"name"`
	Result        string   `json:"result"`
	ExecutableBy  []string `json:"executable_by"`
	PublicExecute bool     `json:"public_execute"`
}

func (p *readCandidate) ownerFunctions() ([]readOwnerFunction, error) {
	rows, err := p.owner.Query(p.ctx, `with recursive reachable(oid) as (
		select oid from pg_catalog.pg_roles where rolname=$1
		union select m.roleid from pg_catalog.pg_auth_members m join reachable r on r.oid=m.member
	) select p.oid::regprocedure::text,n.nspname::text,p.proname::text,coalesce(pg_catalog.pg_get_function_result(p.oid),''),
		array(select r.rolname::text from reachable path join pg_catalog.pg_roles r using(oid) where pg_catalog.has_function_privilege(r.oid,p.oid,'EXECUTE') order by r.rolname),
		exists(select from pg_catalog.aclexplode(coalesce(p.proacl,pg_catalog.acldefault('f',p.proowner))) acl where acl.grantee=0 and acl.privilege_type='EXECUTE')
		from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid=p.pronamespace
		where p.prosecdef and n.nspname !~ '^pg_' and n.nspname<>'information_schema' order by n.nspname,p.proname,p.oid`, candidateReadLogin)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[readOwnerFunction])
}

func (p *readCandidate) ownerFunctionRefusal() error {
	functions, err := p.ownerFunctions()
	if err != nil {
		return err
	}
	for _, function := range functions {
		if len(function.ExecutableBy) != 0 || function.PublicExecute {
			return fmt.Errorf("owner-run function %s (%s) is executable through roles %v, PUBLIC=%t", function.Identity, function.Result, function.ExecutableBy, function.PublicExecute)
		}
	}
	return nil
}

func (p *readCandidate) checkOwnerFunctions() {
	p.t.Helper()
	functions, err := p.ownerFunctions()
	if err != nil {
		p.t.Fatal(err)
	}
	p.writeJSON("owner-function-census.json", functions)
	required := map[string]bool{"dispatch_any_project_private": false, "dispatch_graph_node_recorded": false, "dispatch_priority_members_for_viewer": false, "dispatch_viewer_sees_every_project": false, "dispatch_issue_priorities_at": false, "dispatch_read_display_trees": false, "activity": false, "statements": false}
	for _, function := range functions {
		if function.Schema != "public" && function.Schema != "legion_read" {
			continue
		}
		if _, ok := required[function.Name]; ok {
			required[function.Name] = true
		}
	}
	for name, found := range required {
		if !found {
			p.t.Errorf("complete owner-function census lacks actual migrated helper %s", name)
		}
	}
	if len(functions) == 0 {
		p.t.Fatal("complete owner-function census is empty")
	}
	if err := p.ownerFunctionRefusal(); err != nil {
		p.t.Fatal(err)
	}
	for _, statement := range []string{`select * from legion_read.activity()`, `select * from legion_read.statements()`, `select public.dispatch_any_project_private()`, `select public.dispatch_graph_node_recorded('issue','READPRIV-1')`, `select * from public.dispatch_read_display_trees(1, array[decode('00','hex')], array[0::smallint])`} {
		if err := p.denied(statement); err != nil {
			p.t.Error(err)
		}
	}
}

func (p *readCandidate) checkFunctionControls() {
	p.t.Helper()
	for _, control := range []struct{ name, grant string }{
		{"public-function-execute", `grant execute on function legion_read.activity() to public`},
		{"inherited-function-execute", `grant execute on function legion_read.statements() to dispatch_reader`},
		{"boolean-graph-helper-execute", `grant execute on function public.dispatch_graph_node_recorded(text,text) to dispatch_reader`},
		{"boolean-privacy-helper-execute", `grant execute on function public.dispatch_any_project_private() to dispatch_reader`},
	} {
		tx, err := p.owner.Begin(p.ctx)
		if err != nil {
			p.t.Fatal(err)
		}
		if _, err := tx.Exec(p.ctx, control.grant); err != nil {
			_ = tx.Rollback(p.ctx)
			p.t.Fatal(err)
		}
		functions, err := candidateOwnerFunctionsIn(p.ctx, tx, candidateReadLogin)
		_ = tx.Rollback(p.ctx)
		if err != nil {
			p.t.Fatal(err)
		}
		if len(functions) == 0 {
			p.t.Fatalf("%s negative control did not trip effective owner-function refusal", control.name)
		}
		p.writeJSON(control.name+".json", functions)
	}
}

func candidateOwnerFunctionsIn(ctx context.Context, q Queryer, login string) ([]string, error) {
	rows, err := q.Query(ctx, `with recursive reachable(oid) as(select oid from pg_catalog.pg_roles where rolname=$1 union select m.roleid from pg_catalog.pg_auth_members m join reachable r on r.oid=m.member)
		select distinct p.oid::regprocedure::text from pg_catalog.pg_proc p cross join reachable r where p.prosecdef and pg_catalog.has_function_privilege(r.oid,p.oid,'EXECUTE') order by 1`, login)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (p *readCandidate) checkPrivilegeControls() {
	p.t.Helper()
	p.exec(p.owner, "grant forbidden actor for raw-column control", `grant select(actor) on public.events to dispatch_reader`)
	if err := p.denied(`select actor from public.events limit 1`); err == nil {
		p.t.Fatal("raw actor grant did not fail its own SQLSTATE assertion")
	}
	var actor map[string]any
	if err := p.reader.QueryRow(p.ctx, `select actor from public.events where id=$1`, p.publicEvent).Scan(&actor); err != nil || actor["id"] != "reader-hidden-session" {
		p.t.Fatalf("raw-column control did not expose hidden actor: actor=%v error=%v", actor, err)
	}
	p.exec(p.owner, "restore raw-column boundary", `revoke select(actor) on public.events from dispatch_reader`)
	if err := p.denied(`select actor from public.events limit 1`); err != nil {
		p.t.Fatal(err)
	}
	p.exec(p.admin, "grant forbidden dump role for real-login control", `grant dispatch_dump_reader to "reader@example.iam" with admin false,inherit false,set true`)
	if err := p.denied(`set role dispatch_dump_reader`); err == nil {
		p.t.Fatal("role membership control did not fail the real-login SET ROLE refusal assertion")
	}
	p.exec(p.reader, "reset controlled role", `reset role`)
	p.exec(p.admin, "restore role boundary", `revoke dispatch_dump_reader from "reader@example.iam"`)
	if err := p.denied(`set role dispatch_dump_reader`); err != nil {
		p.t.Fatal(err)
	}
	p.exec(p.reader, "reset restored real login", `reset role`)
	p.assertLogin(p.reader, candidateReadLogin)
	p.checkBoundary()
	p.checkFunctionControls()
}

func (p *readCandidate) checkViewControls() {
	p.t.Helper()
	var definition string
	if err := p.owner.QueryRow(p.ctx, `select pg_catalog.pg_get_viewdef('public.events_reader'::regclass,false)`).Scan(&definition); err != nil {
		p.t.Fatal(err)
	}
	p.exec(p.owner, "make unapproved raw actor view", `create view public.reader_unapproved_actor_probe as select actor,payload from public.events`)
	p.runGrants("unapproved-dependent-view-grants")
	if err := p.denied(`select * from public.reader_unapproved_actor_probe`); err != nil {
		p.t.Fatal(err)
	}
	p.exec(p.owner, "remove unapproved test view", `drop view public.reader_unapproved_actor_probe`)
	p.exec(p.owner, "remove approved mask and row predicates control", `create or replace view public.events_reader as select id,issue_key,seq,type,actor,created_at,artifact_id,project_key from public.events`)
	var leaked int64
	if err := p.reader.QueryRow(p.ctx, `select count(*) from public.events_reader where id=any($1::bigint[])`, []int64{p.privateEvent, p.projectlessEvent, p.hiddenLinkEvent}).Scan(&leaked); err != nil || leaked != 3 {
		p.t.Fatalf("approved-view negative control did not expose all forbidden fixture rows: %d (%v)", leaked, err)
	}
	var actor string
	if err := p.reader.QueryRow(p.ctx, `select actor->>'id' from public.events_reader where id=$1`, p.publicEvent).Scan(&actor); err != nil || actor != "reader-hidden-session" {
		p.t.Fatalf("unmasked approved view did not expose hidden session: %q (%v)", actor, err)
	}
	p.exec(p.owner, "restore actual approved view", `create or replace view public.events_reader with(security_barrier=true,security_invoker=false) as `+definition)
	p.checkBoundary()
}

func (p *readCandidate) checkValidationRejectsUnfilledRows() {
	p.t.Helper()
	before := p.readSignature()
	tag, err := p.owner.Exec(p.ctx, `update public.events set subject_project=null,owner=null where id=$1`, p.publicEvent)
	state := sqlStateForReadProof(err)
	if err != nil {
		if state != "23514" && state != "23502" {
			p.t.Fatalf("unfilled-row write failed for a reason other than validation: %v", err)
		}
		p.writeJSON("unfilled-row-validation.json", map[string]any{"sqlstate": state, "constraint_enforced": true})
		return
	}
	if tag.RowsAffected() != 1 {
		p.t.Fatal("unfilled-row probe did not reach the actual fixture event")
	}
	var project, owner *string
	if err := p.owner.QueryRow(p.ctx, `select subject_project,owner from public.events where id=$1`, p.publicEvent).Scan(&project, &owner); err != nil {
		p.t.Fatal(err)
	}
	if project == nil && owner == nil {
		p.t.Fatal("final validated schema admitted a genuinely unfilled event")
	}
	if !candidateSameSignature(before, p.readSignature()) {
		p.t.Fatal("a key-maintained unfilled-row write changed restricted reads")
	}
	p.writeJSON("unfilled-row-validation.json", map[string]any{"sqlstate": "", "writer_restamped": true, "project": project, "owner": owner})
}

func (p *readCandidate) checkReadPolicyControl() {
	p.t.Helper()
	var actual string
	if err := p.owner.QueryRow(p.ctx, `select pg_catalog.pg_get_expr(polqual,polrelid,false) from pg_catalog.pg_policy where polrelid='public.issues'::regclass and polname=$1`, readLoginPolicy).Scan(&actual); err != nil {
		p.t.Fatal(err)
	}
	p.exec(p.owner, "admit all issue rows for restrictive-policy control", "alter policy "+pgx.Identifier{readLoginPolicy}.Sanitize()+" on public.issues using(true)")
	var exposed int64
	err := p.reader.QueryRow(p.ctx, `select count(*) from public.issues where key='READPRIV-1'`).Scan(&exposed)
	p.exec(p.owner, "restore actual issue reader policy", "alter policy "+pgx.Identifier{readLoginPolicy}.Sanitize()+" on public.issues using("+actual+")")
	if err != nil || exposed != 1 {
		p.t.Fatalf("admit-all reader-policy control failed to expose private issue: count=%d error=%v", exposed, err)
	}
	p.checkBoundary()
}
