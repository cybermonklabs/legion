package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	messageIDReaderPrivateValue = "f66920ca-fd3c-4a19-bf7b-2dbdc54fdb21"
	messageIDReaderInstance     = "347fb0b6-3673-4322-bf64-96326bcd183c"
)

var messageIDReaderCompanion = []struct {
	version int
	file    string
}{
	{20261223233629, "20261223233629_duty_holds_build_holder.up.sql"},
	{20261223233630, "20261223233630_message_id_values.up.sql"},
}

func inMessageIDReaderCompanion(version int) bool {
	return version == messageIDReaderCompanion[0].version || version == messageIDReaderCompanion[1].version
}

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
	t.Logf("canonical migration %s sha256:%x; companion fixture %s and %s sha256:%x", readerGrantFile,
		sha256.Sum256(canonical), messageIDReaderCompanion[0].file, messageIDReaderCompanion[1].file, sha256.Sum256([]byte(companionSQL)))
	withoutTail := canonicalSQL
	for _, c := range messageIDReaderSafeColumns {
		grant := fmt.Sprintf("grant select (%s) on %s to dispatch_reader;", c.column, c.table)
		if strings.Count(withoutTail, grant) != 1 {
			t.Fatalf("construct the omitted-tail control: want exactly one literal %s", grant)
		}
		withoutTail = strings.Replace(withoutTail, grant, "null;", 1)
	}
	st := openMigratedTestStore(t, migrationBefore(t, messageIDReaderCompanion[0].version))
	if err := st.migrate(t.Context(), migrationSubset(t, migrationFiles, func(version int) bool {
		return version < readerGrantVersion && !inMessageIDReaderCompanion(version)
	})); err != nil {
		t.Fatal(err)
	}
	role := "reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]

	t.Run("control omits only canonical companion tail", func(t *testing.T) {
		tx := absentReaderTx(t, st, role)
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
			tx := absentReaderTx(t, st, role)
			var present bool
			if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&present); err != nil || present {
				t.Fatalf("reader role initially present = %t, error %v; want absent", present, err)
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

type readerRoleTx struct {
	pgx.Tx
	role string
}

func (tx readerRoleTx) named(sql string) string {
	return strings.ReplaceAll(sql, "dispatch_reader", tx.role)
}

func (tx readerRoleTx) Begin(ctx context.Context) (pgx.Tx, error) {
	child, err := tx.Tx.Begin(ctx)
	return readerRoleTx{Tx: child, role: tx.role}, err
}

func (tx readerRoleTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return tx.Tx.Exec(ctx, tx.named(sql), args...)
}

func (tx readerRoleTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.Tx.Query(ctx, tx.named(sql), args...)
}

func (tx readerRoleTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return tx.Tx.QueryRow(ctx, tx.named(sql), args...)
}

func absentReaderTx(t *testing.T, st *Store, role string) pgx.Tx {
	t.Helper()
	return readerRoleTx{Tx: readerTx(t, st), role: role}
}

func messageIDReaderCompanionSQL(t *testing.T) string {
	t.Helper()
	var sql strings.Builder
	for _, migration := range messageIDReaderCompanion {
		data, err := os.ReadFile(filepath.Join("testdata", migration.file))
		if err != nil {
			t.Fatal(err)
		}
		sql.Write(data)
	}
	return sql.String()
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
