package storetest

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var zzOurs = []string{"20261202165325", "20261202231036", "20261208055908", "20261222211500", "20261228145000"}

var zzTheirs = []string{
	"20261225163000", "20261225163001", "20261225163002", "20261225163003", "20261225163004", "20261225163005",
	"20261225163012", "20261225163013", "20261225163014", "20261225163015", "20261225194950", "20261225194952",
	"20261225194953", "20261227193000",
}

func zzWithout(left []string) (fs.FS, int, error) {
	embedded, set, out := store.Migrations(), fstest.MapFS{}, 0
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, 0, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		version, _, _ := strings.Cut(entry.Name(), "_")
		if slices.Contains(left, version) {
			out++
			continue
		}
		data, err := fs.ReadFile(embedded, "migrations/"+entry.Name())
		if err != nil {
			return nil, 0, err
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	return set, out, nil
}

const zzSchema = `
with rel as (
	select c.* from pg_class c where c.relnamespace = 'public'::regnamespace
		and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
), fn as (
	select p.* from pg_proc p where p.pronamespace = 'public'::regnamespace
		and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
)
select line from (
	select format('relation %s kind %s owner %s rls %s forced %s options %s', relname, relkind, relowner::regrole, relrowsecurity, relforcerowsecurity, reloptions) from rel
	union all select format('grant on %s to %s: %s grantable %s', relname, case when a.grantee = 0 then 'public' else a.grantee::regrole::text end, a.privilege_type, a.is_grantable)
		from rel, aclexplode(coalesce(relacl, acldefault(case when relkind = 'S' then 's'::"char" else 'r'::"char" end, relowner))) a where relkind not in ('i', 'I')
	union all select format('column %s.%s %s notnull %s default %s', relname, attname, format_type(atttypid, atttypmod), attnotnull, pg_get_expr(d.adbin, d.adrelid))
		from rel join pg_attribute t on t.attrelid = rel.oid and t.attnum > 0 and not t.attisdropped left join pg_attrdef d on d.adrelid = rel.oid and d.adnum = t.attnum where relkind not in ('i', 'I')
	union all select format('column grant on %s.%s to %s: %s', relname, attname, case when a.grantee = 0 then 'public' else a.grantee::regrole::text end, a.privilege_type)
		from rel join pg_attribute t on t.attrelid = rel.oid and not t.attisdropped, aclexplode(t.attacl) a
	union all select format('index %s', pg_get_indexdef(oid)) from rel where relkind in ('i', 'I')
	union all select format('view %s %s', relname, pg_get_viewdef(oid)) from rel where relkind in ('v', 'm')
	union all select format('constraint %s on %s %s validated %s', k.conname, relname, pg_get_constraintdef(k.oid), k.convalidated) from rel join pg_constraint k on k.conrelid = rel.oid
	union all select format('trigger %s enabled %s', pg_get_triggerdef(g.oid), g.tgenabled) from rel join pg_trigger g on g.tgrelid = rel.oid and not g.tgisinternal
	union all select format('policy %s on %s: %s %s to %s using %s check %s', policyname, tablename, permissive, cmd, roles, qual, with_check) from pg_policies where schemaname = 'public'
	union all select format('function %s owner %s: %s', oid::regprocedure, proowner::regrole, pg_get_functiondef(oid)) from fn where prokind in ('f', 'p')
	union all select format('function grant on %s to %s: %s', fn.oid::regprocedure, case when a.grantee = 0 then 'public' else a.grantee::regrole::text end, a.privilege_type)
		from fn, aclexplode(coalesce(proacl, acldefault('f', proowner))) a
	union all select format('default grant of %s on %s to %s: %s', defaclrole::regrole, defaclobjtype, case when a.grantee = 0 then 'public' else a.grantee::regrole::text end, a.privilege_type)
		from pg_default_acl, aclexplode(defaclacl) a
	union all select format('migration %s recorded', version) from schema_migrations
) as lines(line) order by line collate "C"`

func zzRead(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Pool.Query(t.Context(), zzSchema)
	if err != nil {
		t.Fatalf("read the schema: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the schema: %v", err)
	}
	return lines
}

func zzDiff(a, b []string) (onlyA, onlyB []string) {
	inA, inB := map[string]int{}, map[string]int{}
	for _, line := range a {
		inA[line]++
	}
	for _, line := range b {
		inB[line]++
	}
	for _, line := range slices.Compact(slices.Clone(a)) {
		if inA[line] > inB[line] {
			onlyA = append(onlyA, line)
		}
	}
	for _, line := range slices.Compact(slices.Clone(b)) {
		if inB[line] > inA[line] {
			onlyB = append(onlyB, line)
		}
	}
	return onlyA, onlyB
}

func TestZZTesterPairMigrationsEndAlikeInEitherOrder(t *testing.T) {
	t.Parallel()
	cold := OpenFrom(t, "zz tester pair: every migration in version order", func(databaseURL string) error {
		return migrateWith(databaseURL, store.Migrations())
	})
	want := zzRead(t, cold)
	t.Logf("OBS cold: %d schema lines", len(want))
	for _, row := range []struct {
		name string
		left []string
	}{
		{"#15509 lands first, then the fence", zzOurs},
		{"the fence lands first, then #15509", zzTheirs},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set, out, err := zzWithout(row.left)
			if err != nil {
				t.Fatal(err)
			}
			if out != len(row.left) {
				t.Fatalf("the set leaves out %d migrations, want %d", out, len(row.left))
			}
			st := OpenFrom(t, "zz tester pair: "+row.name, func(databaseURL string) error { return migrateWith(databaseURL, set) })
			missing, extra := zzDiff(want, zzRead(t, st))
			if len(missing) <= len(row.left) {
				t.Fatalf("control: before the second pull request's migrations only %d lines differ, so the comparison shows nothing", len(missing))
			}
			t.Logf("OBS before the second lands: %d lines missing, %d others", len(missing), len(extra))
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatalf("the second pull request's migrations do not apply: %v", err)
			}
			missing, extra = zzDiff(want, zzRead(t, st))
			t.Logf("OBS once both landed: %d lines missing, %d others", len(missing), len(extra))
			for _, line := range missing {
				t.Errorf("missing beside a cold database: %.600s", line)
			}
			for _, line := range extra {
				t.Errorf("not on a cold database: %.600s", line)
			}
			if _, err := st.Pool.Exec(t.Context(), `revoke insert on legion_fences from dispatch_app`); err != nil {
				t.Fatal(err)
			}
			missing, _ = zzDiff(want, zzRead(t, st))
			t.Logf("OBS control, one grant taken back: %d lines missing: %.200q", len(missing), missing)
			if !slices.ContainsFunc(missing, func(line string) bool {
				return strings.HasPrefix(line, "grant on legion_fences to dispatch_app: INSERT")
			}) {
				t.Errorf("control: the comparison does not see a grant taken back")
			}
		})
	}
}
