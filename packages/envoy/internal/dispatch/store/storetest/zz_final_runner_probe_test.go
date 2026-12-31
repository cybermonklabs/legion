package storetest

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

func TestRunnerTimingOnPendingHistories(t *testing.T) {
	histories := []struct {
		name string
		open func(testing.TB) *store.Store
	}{
		{"first-text", OpenAtSendRequestKeyColumn},
		{"question-map", OpenAtQuestionMapRevisionsPending},
		{"version-form", OpenBeforeVersionForm},
	}
	for _, history := range histories {
		t.Run(history.name, func(t *testing.T) {
			var readings []time.Duration
			var digest string
			for round := range 4 {
				st := history.open(t)
				before := scratchDigest(t, st)
				started := time.Now()
				if err := st.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
				elapsed := time.Since(started)
				after := scratchDigest(t, st)
				if before == after {
					t.Fatalf("catalog and recorded migrations did not change: %s", after)
				}
				if round == 0 {
					digest = after
					continue
				}
				if after != digest {
					t.Fatalf("migrated catalog and records changed across repetitions: %s, want %s", after, digest)
				}
				readings = append(readings, elapsed)
			}
			slices.Sort(readings)
			t.Logf("%s: Migrate %v, median %s, catalog and recorded migrations %s", history.name,
				readings, readings[1], digest)
		})
	}
}

const scratchCatalogDigest = `
with lines(line) as (
	select format('class %s.%s %s %s %s', n.nspname, c.relname, c.relkind, c.relacl::text, c.relrowsecurity)
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_to%' and n.nspname not like 'pg\_temp%'
	union all
	select format('attr %s.%s.%s %s %s %s %s', n.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid), a.attacl::text)
	from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
	where a.attnum > 0 and not a.attisdropped and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_to%' and n.nspname not like 'pg\_temp%'
	union all
	select format('con %s.%s %s', n.nspname, co.conname, pg_get_constraintdef(co.oid))
	from pg_constraint co join pg_namespace n on n.oid = co.connamespace
	where n.nspname not in ('pg_catalog', 'information_schema')
	union all
	select format('idx %s', pg_get_indexdef(i.indexrelid))
	from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace
	where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_to%'
	union all
	select format('fn %s.%s(%s) %s %s %s', n.nspname, p.proname, pg_get_function_identity_arguments(p.oid), p.prokind, md5(coalesce(p.prosrc, '')), p.proacl::text)
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where n.nspname not in ('pg_catalog', 'information_schema')
	union all
	select format('trg %s', pg_get_triggerdef(tg.oid)) from pg_trigger tg where not tg.tgisinternal
	union all
	select format('pol %s.%s.%s %s %s %s %s', schemaname, tablename, policyname, cmd, roles::text, qual, with_check) from pg_policies
	union all
	select format('mig %s %s %s %s', version, name, checksum, applied_checksum) from schema_migrations
)
select count(*)::text || ' ' || md5(string_agg(line, E'\n' order by line)) from lines`

func scratchDigest(t *testing.T, st *store.Store) string {
	t.Helper()
	var digest string
	if err := st.Pool.QueryRow(t.Context(), scratchCatalogDigest).Scan(&digest); err != nil {
		t.Fatalf("catalog digest: %v", err)
	}
	return digest
}
