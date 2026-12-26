package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	messageIDReaderCompanionVersion = 20261223233630
	messageIDReaderCompanionFile    = "20261223233630_message_id_values.up.sql"
	messageIDReaderPrivateValue     = "f66920ca-fd3c-4a19-bf7b-2dbdc54fdb21"
	messageIDReaderInstance         = "347fb0b6-3673-4322-bf64-96326bcd183c"
)

var messageIDReaderSafeColumns = []struct{ table, column string }{
	{"event_message_ids", "event_id"},
	{"event_message_ids", "message_id_form"},
	{"duty_holds", "build_holder"},
	{"outbox_message_id_state", "id"},
	{"outbox_message_id_state", "event_cutoff"},
	{"outbox_message_id_state", "cutoff_at"},
	{"server_process_message_id_forms", "instance"},
}

func TestTheMessageIDReaderGrantsSurviveBothMigrationOrders(t *testing.T) {
	t.Parallel()
	companionSQL := messageIDReaderCompanionSQL(t)
	canonical, err := fs.ReadFile(migrationFiles, "migrations/"+readerGrantFile)
	if err != nil {
		t.Fatal(err)
	}
	canonicalSQL := string(canonical)
	t.Logf("canonical migration %s sha256:%x; companion fixture %s sha256:%x", readerGrantFile,
		sha256.Sum256(canonical), messageIDReaderCompanionFile, sha256.Sum256([]byte(companionSQL)))
	withoutTail := canonicalSQL
	for _, c := range messageIDReaderSafeColumns {
		grant := fmt.Sprintf("grant select (%s) on %s to dispatch_reader;", c.column, c.table)
		if strings.Count(withoutTail, grant) != 1 {
			t.Fatalf("construct the omitted-tail control: want exactly one literal %s", grant)
		}
		withoutTail = strings.Replace(withoutTail, grant, "null;", 1)
	}
	st := openMessageIDReaderStore(t)

	t.Run("control omits only canonical companion tail", func(t *testing.T) {
		tx := readerTx(t, st)
		readerSQL(t, tx, companionSQL)
		eventID := seedMessageIDReaderRows(t, tx)
		var present bool
		if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&present); err != nil || present {
			t.Fatalf("control: companion created the initially absent reader role = %t, error %v", present, err)
		}
		readerSQL(t, tx, withoutTail)
		probe := readerProbeRole(t, tx)
		columns := readColumnCensus(t, tx)
		for _, c := range messageIDReaderSafeColumns {
			if readable, exists := columns[c.table+"."+c.column]; !exists || readable {
				t.Errorf("control: omitted-tail census %s.%s exists = %t, readable = %t; want true, false", c.table, c.column, exists, readable)
			}
		}
		query := "select event_id::text from public.event_message_ids"
		if _, err := messageIDReaderRead(t, tx, probe, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("control: omitted-tail read of seeded event %d = %v; want SQLSTATE 42501", eventID, err)
		}
	})

	var firstACL, firstHistory string
	for _, history := range []struct {
		name, initial  string
		canonicalFirst bool
		deployed       bool
	}{
		{name: "fresh ascending role absent", initial: "absent"},
		{name: "fresh ascending existing role", initial: "present"},
		{name: "fresh ascending former wide grants", initial: "wide"},
		{name: "deployed companion then canonical role absent", initial: "absent", deployed: true},
		{name: "deployed companion then canonical existing role", initial: "present", deployed: true},
		{name: "deployed companion then former wide grants then canonical", initial: "wide after companion", deployed: true},
		{name: "deployed canonical then companion role absent", initial: "absent", canonicalFirst: true, deployed: true},
		{name: "deployed canonical then companion existing role", initial: "present", canonicalFirst: true, deployed: true},
		{name: "deployed canonical then companion former wide grants", initial: "wide", canonicalFirst: true, deployed: true},
	} {
		t.Run(history.name, func(t *testing.T) {
			tx := readerTx(t, st)
			var present bool
			if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&present); err != nil || present {
				t.Fatalf("private-cluster reader role initially present = %t, error %v; want absent", present, err)
			}
			if history.initial == "present" || history.initial == "wide" {
				readerSQL(t, tx, "create role dispatch_reader nologin")
			}
			formerWide := func() {
				t.Helper()
				readerSQL(t, tx, `grant select on all tables in schema public to dispatch_reader;
					alter default privileges grant select on tables to dispatch_reader;
					alter default privileges grant usage on schemas to dispatch_reader`)
				var wide string
				if err := tx.QueryRow(t.Context(), readerWideGrants).Scan(&wide); err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{"table issues", "default r", "default n"} {
					if !strings.Contains(wide, want) {
						t.Fatalf("former grants fixture = %q; want %q", wide, want)
					}
				}
			}
			if history.initial == "wide" {
				formerWide()
			}
			var legacyID int64
			var legacyRow string
			if history.deployed {
				if err := tx.QueryRow(t.Context(), `insert into events (seq, type, actor, payload, notify)
					values (0, 'message-id.reader-legacy', '{"kind":"system","id":"test"}', '{}', false)
					returning id`).Scan(&legacyID); err != nil {
					t.Fatal(err)
				}
				if err := tx.QueryRow(t.Context(), `select to_jsonb(e)::text from events e where id = $1`, legacyID).Scan(&legacyRow); err != nil {
					t.Fatal(err)
				}
			}
			if history.canonicalFirst {
				readerSQL(t, tx, canonicalSQL)
				if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&present); err != nil || !present {
					t.Fatalf("canonical migration reader role present = %t, error %v; want present", present, err)
				}
				readerSQL(t, tx, companionSQL)
			} else {
				readerSQL(t, tx, companionSQL)
				wantPresent := history.initial == "present" || history.initial == "wide"
				if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&present); err != nil || present != wantPresent {
					t.Fatalf("companion migration reader role present = %t, initial = %s, error %v; companion must not create it", present, history.initial, err)
				}
				if history.initial == "wide after companion" {
					readerSQL(t, tx, "create role dispatch_reader nologin")
					formerWide()
				}
				readerSQL(t, tx, canonicalSQL)
			}
			if history.deployed {
				var row string
				var hasCompanion bool
				if err := tx.QueryRow(t.Context(), `select to_jsonb(e)::text, m.event_id is not null
					from events e left join event_message_ids m on m.event_id = e.id where e.id = $1`, legacyID).Scan(&row, &hasCompanion); err != nil {
					t.Fatal(err)
				}
				if row != legacyRow || hasCompanion {
					t.Errorf("preceding-build event changed: before %s, after %s, companion = %t; want unchanged without a companion", legacyRow, row, hasCompanion)
				}
			}
			eventID := seedMessageIDReaderRows(t, tx)
			probe := readerProbeRole(t, tx)
			readerSQL(t, tx, "set local role "+probe)
			var superuser, owns, member bool
			if err := tx.QueryRow(t.Context(), `select r.rolsuper,
				exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
				  and c.relname in ('event_message_ids', 'duty_holds', 'outbox_message_id_state', 'server_process_message_id_forms')
				  and pg_has_role(current_user, c.relowner, 'USAGE')),
				pg_has_role(current_user, 'dispatch_reader', 'USAGE')
				from pg_roles r where r.rolname = current_user`).Scan(&superuser, &owns, &member); err != nil || superuser || owns || !member {
				t.Fatalf("reader probe superuser = %t, inherits owner = %t, inherits reader = %t, error %v; want false, false, true", superuser, owns, member, err)
			}
			readerSQL(t, tx, "reset role")
			assertMessageIDReaderGrants(t, tx, probe, eventID)
			if firstHistory == "" {
				for _, control := range []struct{ name, sql string }{
					{"direct private grant", "grant select (message_id_value) on event_message_ids to dispatch_reader"},
					{"public private grant", "grant select (message_id_value) on event_message_ids to public"},
					{"protected table grant", "grant select on event_message_ids to dispatch_reader"},
					{"missing event_id grant", "revoke select (event_id) on event_message_ids from dispatch_reader"},
				} {
					t.Run(control.name, func(t *testing.T) {
						child, err := tx.Begin(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
						readerSQL(t, child, control.sql)
						columns := readColumnCensus(t, child)
						if control.name == "missing event_id grant" {
							if readable, exists := columns["event_message_ids.event_id"]; !exists || readable {
								t.Errorf("control: revoked event_id exists = %t, readable = %t; want true, false", exists, readable)
							}
							if _, err := messageIDReaderRead(t, child, probe, "select event_id::text from public.event_message_ids"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
								t.Errorf("control: revoked safe read = %v; want SQLSTATE 42501", err)
							}
							return
						}
						if !columns["event_message_ids.message_id_value"] || !slices.Contains(readableCredentials(columns), "event_message_ids.message_id_value") {
							t.Error("control: census did not detect private-value exposure")
						}
						got, err := messageIDReaderRead(t, child, probe, "select message_id_value::text from public.event_message_ids")
						if err != nil || got != messageIDReaderPrivateValue {
							t.Errorf("control: granted private read = %q, error %v; want the seeded value %q", got, err, messageIDReaderPrivateValue)
						}
						if control.name == "protected table grant" {
							var wide string
							if err := child.QueryRow(t.Context(), readerWideGrants).Scan(&wide); err != nil || !strings.Contains(wide, "table event_message_ids") {
								t.Errorf("control: wide-grant census = %q, error %v; want table event_message_ids", wide, err)
							}
						}
					})
				}
				assertMessageIDReaderGrants(t, tx, probe, eventID)
			}
			var acl string
			if err := tx.QueryRow(t.Context(), messageIDReaderACL).Scan(&acl); err != nil {
				t.Fatal(err)
			}
			if firstHistory == "" {
				firstHistory, firstACL = history.name, acl
			} else if acl != firstACL {
				t.Errorf("final ACLs differ from %s:\nfirst:\n%s\n%s:\n%s", firstHistory, firstACL, history.name, acl)
			}
		})
	}
}

func messageIDReaderCompanionSQL(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", messageIDReaderCompanionFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func seedMessageIDReaderRows(t *testing.T, tx pgx.Tx) int64 {
	t.Helper()
	var eventID int64
	if err := tx.QueryRow(t.Context(), `insert into events (seq, type, actor, payload, notify)
		values (0, 'message-id.reader-proof', '{"kind":"system","id":"test"}', '{}', false)
		returning id`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `insert into event_message_ids (event_id, message_id_value, message_id_form)
		values ($1, $2::uuid, 2)`, eventID, messageIDReaderPrivateValue); err != nil {
		t.Fatal(err)
	}
	readerSQL(t, tx, fmt.Sprintf(`insert into duty_holds (name, holder, expires_at, build_holder)
		values ('reader-message-id-proof', '%s', '2026-12-24T00:00:00Z', '%s');
		insert into server_process_message_id_forms (instance) values ('%s')`,
		messageIDReaderInstance, messageIDReaderInstance, messageIDReaderInstance))
	if _, err := tx.Exec(t.Context(), `update outbox_message_id_state
		set event_cutoff = $1, cutoff_at = '2026-12-23T23:36:30Z' where id`, eventID); err != nil {
		t.Fatal(err)
	}
	return eventID
}

func messageIDReaderRead(t *testing.T, tx pgx.Tx, role, query string) (string, error) {
	t.Helper()
	child, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
	readerSQL(t, child, "set local role "+role)
	var value string
	err = child.QueryRow(t.Context(), query).Scan(&value)
	return value, err
}

func assertMessageIDReaderGrants(t *testing.T, tx pgx.Tx, probe string, eventID int64) {
	t.Helper()
	columns := readColumnCensus(t, tx)
	for _, c := range messageIDReaderSafeColumns {
		if readable, exists := columns[c.table+"."+c.column]; !exists || !readable {
			t.Errorf("safe column %s.%s exists = %t, readable = %t; want true, true", c.table, c.column, exists, readable)
		}
	}
	if readable, exists := columns["event_message_ids.message_id_value"]; !exists || readable {
		t.Errorf("private column exists = %t, readable = %t; want true, false", exists, readable)
	}
	if got := readableCredentials(columns); len(got) != 0 {
		t.Errorf("reader can read withheld columns %v", got)
	}
	var privateShape bool
	if err := tx.QueryRow(t.Context(), `select a.atttypid = 'uuid'::regtype and a.attnotnull and d.oid is null
		from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attrelid = 'public.event_message_ids'::regclass and a.attname = 'message_id_value'
		and a.attnum > 0 and not a.attisdropped`).Scan(&privateShape); err != nil || !privateShape {
		t.Errorf("private value is uuid NOT NULL without a default = %t, error %v; want true", privateShape, err)
	}
	for _, read := range []struct{ query, want string }{
		{"select event_id::text from public.event_message_ids", strconv.FormatInt(eventID, 10)},
		{"select message_id_form::text from public.event_message_ids", "2"},
		{"select build_holder::text from public.duty_holds where build_holder is not null", messageIDReaderInstance},
		{"select id::text from public.outbox_message_id_state", "true"},
		{"select event_cutoff::text from public.outbox_message_id_state", strconv.FormatInt(eventID, 10)},
		{`select to_char(cutoff_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS') from public.outbox_message_id_state`, "2026-12-23T23:36:30"},
		{"select instance::text from public.server_process_message_id_forms", messageIDReaderInstance},
	} {
		if got, err := messageIDReaderRead(t, tx, probe, read.query); err != nil || got != read.want {
			t.Errorf("%s as the nonowner reader member = %q, error %v; want %q", read.query, got, err, read.want)
		}
	}
	for _, query := range []string{
		"select message_id_value from public.event_message_ids",
		"select * from public.event_message_ids",
	} {
		if err := readAs(t, tx, probe, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s = %v; want SQLSTATE 42501", query, err)
		}
	}
	var wide string
	if err := tx.QueryRow(t.Context(), readerWideGrants).Scan(&wide); err != nil || wide != "" {
		t.Errorf("remaining table/default grants = %q, error %v; want none", wide, err)
	}
	var publicOrDefault string
	if err := tx.QueryRow(t.Context(), messageIDReaderPublicOrDefault).Scan(&publicOrDefault); err != nil || publicOrDefault != "" {
		t.Errorf("remaining PUBLIC/default access = %q, error %v; want none", publicOrDefault, err)
	}
}

const messageIDReaderPublicOrDefault = `
select coalesce(string_agg(g, ', ' order by g), '') from (
  select format('PUBLIC table %s', c.oid::regclass) as g
    from pg_class c cross join lateral aclexplode(coalesce(c.relacl, acldefault('r', c.relowner))) x
   where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f')
     and x.grantee = 0 and x.privilege_type = 'SELECT'
  union all
  select format('PUBLIC column %s.%s', c.relname, a.attname)
    from pg_class c join pg_attribute a on a.attrelid = c.oid
    cross join lateral aclexplode(a.attacl) x
   where c.relnamespace = 'public'::regnamespace and a.attnum > 0 and not a.attisdropped
     and x.grantee = 0 and x.privilege_type = 'SELECT'
  union all
  select format('default %s for %s', d.defaclobjtype, x.grantee::regrole)
    from pg_default_acl d cross join lateral aclexplode(d.defaclacl) x
   where d.defaclobjtype in ('r', 'n') and x.grantee in (0, 'dispatch_reader'::regrole)
) grants`

const messageIDReaderACL = `
select coalesce(string_agg(g, E'\n' order by g), '') from (
  select format('table %s %s %s %s %s', c.relname, x.grantor::regrole, x.grantee::regrole,
                x.privilege_type, x.is_grantable) as g
    from pg_class c cross join lateral aclexplode(coalesce(c.relacl, acldefault('r', c.relowner))) x
   where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f')
  union all
  select format('column %s.%s %s %s %s %s', c.relname, a.attname, x.grantor::regrole,
                x.grantee::regrole, x.privilege_type, x.is_grantable)
    from pg_class c join pg_attribute a on a.attrelid = c.oid
    cross join lateral aclexplode(a.attacl) x
   where c.relnamespace = 'public'::regnamespace and a.attnum > 0 and not a.attisdropped
  union all
  select format('schema %s %s %s %s %s', n.nspname, x.grantor::regrole, x.grantee::regrole,
                x.privilege_type, x.is_grantable)
    from pg_namespace n cross join lateral aclexplode(coalesce(n.nspacl, acldefault('n', n.nspowner))) x
   where n.nspname = 'public'
  union all
  select format('default %s %s %s %s %s %s', d.defaclrole::regrole, d.defaclnamespace::regnamespace,
                d.defaclobjtype, x.grantee::regrole, x.privilege_type, x.is_grantable)
    from pg_default_acl d cross join lateral aclexplode(d.defaclacl) x
) acl`

func openMessageIDReaderStore(t *testing.T) *Store {
	t.Helper()
	setupStarted := time.Now()
	phaseStarted := setupStarted
	phase := "locate Postgres and create directories"
	finishPhase := func(next string) {
		t.Helper()
		now := time.Now()
		t.Logf("private reader-grant setup: phase=%q elapsed=%s total=%s at=%s next=%q",
			phase, now.Sub(phaseStarted), now.Sub(setupStarted), now.UTC().Format(time.RFC3339Nano), next)
		phase, phaseStarted = next, now
	}
	defer finishPhase("return")
	postgres := ""
	env := []string{"TZ=UTC"}
	if rel := os.Getenv("DISPATCH_TEST_POSTGRES"); rel != "" {
		root := os.Getenv("TEST_SRCDIR")
		if root == "" || !filepath.IsLocal(rel) {
			t.Fatal("DISPATCH_TEST_POSTGRES must name the pinned Postgres binary in TEST_SRCDIR")
		}
		postgres = filepath.Join(root, rel)
		env = append(env, "LOCPATH="+filepath.Join(filepath.Dir(postgres), "..", "share", "locale"))
	} else {
		config, err := exec.LookPath("pg_config")
		if err != nil {
			t.Fatalf("find pg_config for the private reader-grant cluster: %v", err)
		}
		output, err := exec.CommandContext(testwait.Context(t), config, "--bindir").Output()
		if err != nil {
			t.Fatalf("read the native Postgres binary directory: %v", err)
		}
		postgres = filepath.Join(strings.TrimSpace(string(output)), "postgres")
		if locales := os.Getenv("LOCPATH"); locales != "" {
			env = append(env, "LOCPATH="+locales)
		}
	}
	if path := os.Getenv("PATH"); path != "" {
		env = append(env, "PATH="+path)
	}
	data := filepath.Join(t.TempDir(), "data")
	sockets := testtmp.Dir(t, ".s.PGSQL.5432")
	ctx := testwait.Context(t)
	if deadline, bounded := ctx.Deadline(); bounded {
		t.Logf("private reader-grant setup context deadline: %s", deadline.UTC().Format(time.RFC3339Nano))
	}
	finishPhase("initdb")
	initdb := exec.CommandContext(ctx, filepath.Join(filepath.Dir(postgres), "initdb"),
		"-D", data, "-U", "postgres", "--auth=trust", "--encoding=UTF8", "--locale=en_US.utf8", "--no-sync",
		"-c", "dynamic_shared_memory_type=mmap")
	initdb.Env = env
	if out, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("init the private reader-grant Postgres: %v\n%s", err, out)
	}
	finishPhase("start Postgres")
	cmd := exec.Command(postgres, "-D", data, "-p", "5432", "-c", "listen_addresses=",
		"-c", "unix_socket_directories="+sockets, "-c", "shared_preload_libraries=pg_textsearch",
		"-c", "pg_textsearch.compress_segments=off", "-c", "dynamic_shared_memory_type=mmap",
		"-c", "fsync=off", "-c", "max_connections=100",
		"-c", "log_min_duration_statement=25ms", "-c", "log_lock_waits=on",
		"-c", "log_line_prefix=%m [%p] db=%d app=%a xid=%x ")
	cmd.Env = env
	server := cmdtest.Start(t, "private reader-grant Postgres", cmd)
	t.Cleanup(func() {
		defer func() {
			t.Logf("private reader-grant Postgres log:\n%s", server.Output)
		}()
		select {
		case <-server.Exited:
		default:
			server.Terminate(t)
			if _, exited := testwait.Within(server.Exited, testwait.CleanupShare()); !exited {
				t.Fatalf("private reader-grant Postgres did not exit within %s after SIGTERM", testwait.CleanupShare())
			}
		}
		if !server.Cmd.ProcessState.Success() {
			t.Errorf("private reader-grant Postgres exited with %v:\n%s", server.Cmd.ProcessState, server.Output)
		}
	})
	finishPhase("wait for Postgres to accept a connection")
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		Path:     "/postgres",
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(sockets), "+", "%20"),
	}
	serverURL := testdb.WithConnectDeadline(t, dsn.String())
	testwait.Until(t, "private reader-grant Postgres to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("private reader-grant Postgres exited before it accepted a connection:\n%s", server.Output)
		default:
		}
		conn, err := pgx.Connect(ctx, serverURL)
		if err != nil {
			return err, false
		}
		return conn.Close(ctx), true
	})
	finishPhase("create database")
	databaseURL := testdb.DatabaseOn(t, serverURL, "", "dispatch_reader_companion")
	finishPhase("open store")
	st, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			st.Pool.Close()
		}()
		if _, returned := testwait.Within(closed, testwait.CleanupShare()); !returned {
			t.Errorf("every private reader-grant pool connection did not close within %s", testwait.CleanupShare())
		}
	})
	withTestDeadline(t, st)
	finishPhase("select prerequisite migrations")
	prerequisites := migrationSubset(t, migrationFiles, func(version int) bool {
		return version < readerGrantVersion && version != messageIDReaderCompanionVersion
	})
	finishPhase("migrate prerequisites")
	err = st.migrate(ctx, prerequisites)
	if err != nil {
		t.Fatalf("migrate the private reader-grant prerequisites: %v", err)
	}
	return st
}
