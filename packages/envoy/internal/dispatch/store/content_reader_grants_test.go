package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestContentSchemaProducersGrantOnlyNamedReaderColumns(t *testing.T) {
	t.Parallel()
	database := openContentReaderGrantStore(t)
	producers := []string{
		"20261225163050_key_fills.up.sql",
		"20261225163100_agent_sessions.up.sql",
		"20261225192310_search_records_row_security.up.sql",
		"20261225193553_session_history_complete.up.sql",
		"20261225193554_content_writer_keys.up.sql",
		"20261225193612_content_row_security.up.sql",
		"20261225211412_session_title_writer_provenance.up.sql",
		"20261226000501_retained_comment_marks.up.sql",
		"20261226000502_retained_document_revisions.up.sql",
		"20261226000503_retained_search_maintenance.up.sql",
		"20261227022148_key_fill_control.up.sql",
	}
	split, err := RowSecurityContentMigrations(droppedContentClasses)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range split {
		if migration.Name != "20261225193612_content_row_security" {
			producers = append(producers, migration.Name+".up.sql")
		}
	}
	slices.Sort(producers)
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprintf("reader present %t", present), func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			var initiallyPresent bool
			if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&initiallyPresent); err != nil || initiallyPresent {
				t.Fatalf("private-cluster reader initially present = %t, error %v; want false", initiallyPresent, err)
			}
			if present {
				contentReaderGrantSQL(t, tx, `create role dispatch_reader nologin nosuperuser nobypassrls;
					grant usage on schema public to dispatch_reader`)
			}
			initial := contentReaderGrantColumns(t, tx)
			for _, producer := range producers {
				sql, err := migrationFiles.ReadFile("migrations/" + producer)
				if err != nil {
					t.Fatal(err)
				}
				contentReaderGrantSQL(t, tx, string(sql))
				var gotPresent bool
				if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&gotPresent); err != nil || gotPresent != present {
					t.Fatalf("%s: reader present = %t, error %v; want %t without role creation", producer, gotPresent, err, present)
				}
			}
			columns := contentReaderGrantColumns(t, tx)
			var added []string
			for column := range columns {
				if _, exists := initial[column]; !exists {
					added = append(added, column)
				}
			}
			slices.Sort(added)
			for _, column := range []string{
				"key_fill_control.paused", "key_fills.table_name", "agent_sessions.id", "agent_sessions.seen_before", "search_records.maker_key",
				"search_opened_hits.filter_projects_truncated", "session_titles.writer_actor",
				"message_deliveries.error_author", "comment_deliveries.error_author",
				"artifact_version_forms.owner", "answer_agreements.copied_reader_people",
				"comment_list_mark_sources.comment_id", "comment_list_mark_scopes.artifact_id",
				"question_document_removals.removed_xid", "search_term_queue_sources.source_before",
				"search_term_queue.copied_project_keys",
			} {
				if !slices.Contains(added, column) {
					t.Errorf("actual producers did not add %s", column)
				}
			}
			if !present {
				return
			}
			probe := "content_reader_" + randomDatabaseSuffix(t)
			contentReaderGrantSQL(t, tx, "create role "+probe+" nologin nosuperuser nobypassrls; grant dispatch_reader to "+probe+"; grant "+probe+" to current_user with set true, inherit false")
			contentReaderGrantSQL(t, tx, "set local role "+probe)
			var superuser, bypass, owns, member bool
			if err := tx.QueryRow(t.Context(), `select r.rolsuper, r.rolbypassrls,
				exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
				  and pg_has_role(current_user, c.relowner, 'USAGE')),
				pg_has_role(current_user, 'dispatch_reader', 'USAGE')
				from pg_roles r where r.rolname = current_user`).Scan(&superuser, &bypass, &owns, &member); err != nil || superuser || bypass || owns || !member {
				t.Fatalf("reader probe superuser=%t bypass=%t owns=%t member=%t (%v); want false, false, false, true", superuser, bypass, owns, member, err)
			}
			contentReaderGrantSQL(t, tx, "reset role")
			for _, column := range added {
				if !columns[column] {
					t.Errorf("producer omitted the named grant for %s", column)
				}
				table, name, _ := strings.Cut(column, ".")
				query := "select " + pgx.Identifier{name}.Sanitize() + " from " + pgx.Identifier{"public", table}.Sanitize() + " limit 0"
				if err := contentReaderGrantRead(t, tx, probe, query); err != nil {
					t.Errorf("actual reader SELECT of %s: %v", column, err)
				}
			}
			contentReaderGrantSQL(t, tx, `insert into key_fills (table_name, next_block) values ('reader-grant-proof', 7)`)
			contentReaderGrantSQL(t, tx, "set local role "+probe)
			var next int64
			if err := tx.QueryRow(t.Context(), `select next_block from public.key_fills where table_name = 'reader-grant-proof'`).Scan(&next); err != nil || next != 7 {
				t.Fatalf("seeded operator read next_block=%d (%v), want 7", next, err)
			}
			contentReaderGrantSQL(t, tx, "reset role")
			for _, query := range []string{
				`select token_hash from public.agent_tokens`,
				`select token_hash from public.agent_read_tokens`,
				`select endpoint from public.push_subscriptions`,
				`select p256dh from public.push_subscriptions`,
				`select auth from public.push_subscriptions`,
			} {
				if err := contentReaderGrantRead(t, tx, probe, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Errorf("withheld SELECT %s: %v; want SQLSTATE 42501", query, err)
				}
			}
			control, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			contentReaderGrantSQL(t, control, `revoke select (next_block) on public.key_fills from dispatch_reader`)
			if contentReaderGrantColumns(t, control)["key_fills.next_block"] {
				t.Error("missing-grant control did not remove next_block from the readable census")
			}
			if err := contentReaderGrantRead(t, control, probe, `select next_block from public.key_fills`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("missing-grant control SELECT: %v; want SQLSTATE 42501", err)
			}
			if err := control.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			contentReaderGrantSQL(t, tx, `alter table public.key_fills add column reader_future_probe text`)
			if err := contentReaderGrantRead(t, tx, probe, `select reader_future_probe from public.key_fills`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("ungranted later column SELECT: %v; want SQLSTATE 42501", err)
			}
			var limited, wide int
			if err := tx.QueryRow(t.Context(), `select
				(select count(*) from pg_shdepend d join pg_roles r on r.oid = d.refobjid
				 where r.rolname = 'dispatch_row_limited' and d.refclassid = 'pg_authid'::regclass and d.deptype in ('a', 'o')),
				(select count(*) from pg_class c cross join lateral aclexplode(c.relacl) a
				 where c.relnamespace = 'public'::regnamespace and a.grantee = 'dispatch_reader'::regrole)`).Scan(&limited, &wide); err != nil || limited != 0 || wide != 0 {
				t.Errorf("limited-role privileges/objects=%d reader relation grants=%d (%v); want 0, 0", limited, wide, err)
			}
		})
	}
}

func contentReaderGrantSQL(t *testing.T, tx pgx.Tx, sql string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql); err != nil {
		t.Fatalf("apply reader-grant fixture SQL: %v", err)
	}
}

func contentReaderGrantRead(t *testing.T, tx pgx.Tx, role, query string) error {
	t.Helper()
	child, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
	contentReaderGrantSQL(t, child, "set local role "+role)
	_, err = child.Exec(t.Context(), query)
	return err
}

func contentReaderGrantColumns(t *testing.T, tx pgx.Tx) map[string]bool {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select c.relname || '.' || a.attname,
		case when r.oid is null then false else has_column_privilege(r.oid, c.oid, a.attnum, 'SELECT') end
		from pg_class c join pg_attribute a on a.attrelid = c.oid
		left join pg_roles r on r.rolname = 'dispatch_reader'
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f')
		and a.attnum > 0 and not a.attisdropped
		and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		order by c.relname, a.attnum`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var name string
		var readable bool
		if err := rows.Scan(&name, &readable); err != nil {
			t.Fatal(err)
		}
		columns[name] = readable
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

func openContentReaderGrantStore(t *testing.T) *Store {
	t.Helper()
	bin := os.Getenv("PGBIN")
	env := append(os.Environ(), "TZ=UTC")
	if bin == "" {
		config, err := exec.LookPath("pg_config")
		if err != nil {
			t.Fatalf("find pg_config for the private producer-grant cluster: %v", err)
		}
		output, err := exec.CommandContext(testwait.Context(t), config, "--bindir").Output()
		if err != nil {
			t.Fatalf("read the native Postgres binary directory: %v", err)
		}
		bin = strings.TrimSpace(string(output))
	} else {
		env = append(env, "LOCPATH="+filepath.Join(bin, "..", "share", "locale"))
		if os.Getenv("TEST_SRCDIR") != "" {
			path := t.TempDir()
			locale := "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = \"-a\" ] || exit 2\nprintf '%s\\n' C C.utf8 en_US.utf8 POSIX\n"
			if err := os.WriteFile(filepath.Join(path, "locale"), []byte(locale), 0o555); err != nil {
				t.Fatal(err)
			}
			env = append(env, "PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
	}
	data := filepath.Join(t.TempDir(), "data")
	sockets := testtmp.Dir(t, ".s.PGSQL.5432")
	ctx := testwait.Context(t)
	initdb := exec.CommandContext(ctx, filepath.Join(bin, "initdb"), "-D", data, "-U", "postgres",
		"--auth=trust", "--encoding=UTF8", "--locale=en_US.utf8", "--no-sync", "-c", "dynamic_shared_memory_type=mmap")
	initdb.Env = env
	if out, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("init the private producer-grant Postgres: %v\n%s", err, out)
	}
	cmd := exec.Command(filepath.Join(bin, "postgres"), "-D", data, "-p", "5432", "-c", "listen_addresses=",
		"-c", "unix_socket_directories="+sockets, "-c", "shared_preload_libraries=pg_textsearch",
		"-c", "pg_textsearch.compress_segments=off", "-c", "dynamic_shared_memory_type=mmap", "-c", "fsync=off")
	cmd.Env = env
	server := cmdtest.Start(t, "private producer-grant Postgres", cmd)
	t.Cleanup(func() {
		select {
		case <-server.Exited:
		default:
			server.Terminate(t)
			server.WaitExit(t, "SIGTERM")
		}
		if !server.Cmd.ProcessState.Success() {
			t.Errorf("private producer-grant Postgres exited with %v:\n%s", server.Cmd.ProcessState, server.Output)
		}
	})
	dsn := url.URL{Scheme: "postgres", User: url.User("postgres"), Path: "/postgres",
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(sockets), "+", "%20")}
	serverURL := testdb.WithConnectDeadline(t, dsn.String())
	testwait.Until(t, "private producer-grant Postgres to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("private producer-grant Postgres exited before accepting a connection:\n%s", server.Output)
		default:
		}
		conn, err := pgx.Connect(ctx, serverURL)
		if err != nil {
			return err, false
		}
		return conn.Close(ctx), true
	})
	databaseURL := testdb.DatabaseOn(t, serverURL, "", "content_reader_grants")
	database, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the private producer-grant pool to close", database.Pool.Close) })
	withTestDeadline(t, database)
	prerequisites := migrationSubset(t, migrationFiles, func(version int) bool {
		return version < 20261225163050 && version != 20261224052013
	})
	if err := database.migrate(ctx, prerequisites); err != nil {
		t.Fatalf("migrate the actual producer prerequisites: %v", err)
	}
	return database
}
