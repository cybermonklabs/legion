package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
)

func supersedeOwnershipCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	for _, shape := range []struct {
		name, old, object, removal string
	}{
		{"unique constraint owns its backing index", "alter table t add constraint old_unique unique(body);", "constraint public.t.old_unique", "alter table t drop constraint if exists old_unique"},
		{"not-null column owns its constraint", "alter table t add column old text not null default 'safe';", "column public.t.old", "alter table t drop column if exists old"},
		{"identity table owns its sequence", "create table legacy(id bigint generated always as identity primary key, body text);", "relation public.legacy", "drop table if exists legacy"},
	} {
		files := map[string]string{"0001_rows.up.sql": "create table t(id text primary key, body text);", "0002_old.up.sql": shape.old}
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", shape.old) + "select 1;"
		proof := supersedeSharedTableProof()
		if shape.object == "relation public.legacy" {
			proof.noOldRows = "The table has no distinct old row form used by a serving release."
			proof.noOldReader = "No serving release reads this table."
			proof.oldReader = nil
			shared := proof.rows
			proof.rows = func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
				if err := shared(ctx, db, ran); err != nil {
					return err
				}
				if ran("0002_old.up.sql") {
					return supersedeGeneratedWrites(ctx, db, "legacy")
				}
				return supersedeAssert(ctx, db, "select to_regclass('legacy') is null")
			}
		}
		cases = append(cases, supersedeCraftedCase{name: shape.name, files: files,
			entries: map[string]supersedecases.Entry{"0003_new.up.sql": {Objects: []supersedecases.Object{{Name: shape.object, RemoveSQL: shape.removal, Reason: "The head uses only t's shared id and body form; this leftover refuses none of its writes."}}}},
			tests:   map[string]supersedeTest{"0003_new.up.sql": proof}})
	}
	files := map[string]string{
		"0001_rows.up.sql": "create table t(id text primary key, body text);",
		"0002_old.up.sql":  "create table legacy(id text primary key, body text);",
	}
	files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "alter table if exists legacy add column invented text;"
	proof := supersedeSharedTableProof()
	proof.noOldRows = "L's otherwise unused table has no old-form rows."
	proof.noOldReader = "No serving release reads the unused table."
	proof.oldReader = nil
	cases = append(cases, supersedeCraftedCase{name: "a listed table cannot hide an N-made child", files: files,
		entries: map[string]supersedecases.Entry{"0003_new.up.sql": {Objects: []supersedecases.Object{{Name: "relation public.legacy", RemoveSQL: "drop table if exists legacy", Reason: "The head reads neither the table nor its children."}}}},
		tests:   map[string]supersedeTest{"0003_new.up.sql": proof}, want: []string{"0002_old.up.sql", "0003_new.up.sql", "column public.legacy.invented", "created or dropped by L"}})
	files = map[string]string{
		"0001_rows.up.sql":  "create table t(id text primary key, body text);",
		"0002_old_a.up.sql": "alter table t add column a text;",
		"0003_old_b.up.sql": "do $$begin if not exists(select from information_schema.columns where table_name='t' and column_name='a') then alter table t add column b text; end if; end$$;",
	}
	entries := map[string]supersedecases.Entry{}
	proofs := map[string]supersedeTest{}
	for i, column := range []string{"a", "b"} {
		old := fmt.Sprintf("%04d_old_%s.up.sql", i+2, column)
		next := fmt.Sprintf("%04d_new_%s.up.sql", i+4, column)
		files[next] = supersedeDirective(old, files[old]) + "select 1;"
		entries[next] = supersedecases.Entry{Objects: []supersedecases.Object{{Name: "column public.t." + column, RemoveSQL: "alter table t drop column if exists " + column, Reason: "The nullable column is unused by the head."}}}
		proofs[next] = supersedeSharedTableProof()
	}
	cases = append(cases, supersedeCraftedCase{name: "leftover origin includes every reachable applied-L history", files: files, entries: entries, tests: proofs})
	concurrentPair := func(indexObjects []supersedecases.Object) (map[string]string, map[string]supersedecases.Entry, map[string]supersedeTest) {
		f := map[string]string{
			"0001_rows.up.sql":    "create table t(id text primary key, body text);",
			"0002_old_col.up.sql": "alter table t add column old text;",
			"0003_old_idx.up.sql": "-- pgmigrate:non-transactional\ncreate index concurrently if not exists t_old_idx on public.t (old);",
		}
		f["0004_new_col.up.sql"] = supersedeDirective("0002_old_col.up.sql", f["0002_old_col.up.sql"]) + "select 1;"
		f["0005_new_idx.up.sql"] = supersedeDirective("0003_old_idx.up.sql", f["0003_old_idx.up.sql"]) + "select 1;"
		e := map[string]supersedecases.Entry{
			"0004_new_col.up.sql": {Objects: []supersedecases.Object{{Name: "column public.t.old", RemoveSQL: "alter table t drop column if exists old", Reason: "The head uses only id and body."}}},
			"0005_new_idx.up.sql": {
				Objects: indexObjects,
				Needs:   []supersedecases.Need{{Landed: "0003_old_idx.up.sql", Requires: "0002_old_col.up.sql"}},
			},
		}
		p := map[string]supersedeTest{
			"0004_new_col.up.sql": supersedeSharedTableProof(),
			"0005_new_idx.up.sql": supersedeSharedTableProof(),
		}
		return f, e, p
	}
	cf, ce, cp := concurrentPair([]supersedecases.Object{{Name: "index public.t_old_idx", RemoveSQL: "drop index if exists public.t_old_idx", Reason: "The non-unique index on the unused leftover column refuses no write."}})
	cases = append(cases, supersedeCraftedCase{name: "L1 column with L2 listed concurrent index and Need is accepted", files: cf, entries: ce, tests: cp})
	cf, ce, cp = concurrentPair(nil)
	cases = append(cases, supersedeCraftedCase{name: "a column leftover cannot hide a separately superseded concurrent index", files: cf, entries: ce, tests: cp, want: []string{"index public.t_old_idx"}})
	cf, ce, cp = concurrentPair([]supersedecases.Object{{Name: "index public.t_old_idx", RemoveSQL: "drop index if exists public.wrong_idx", Reason: "Wrong removal name must fail."}})
	cases = append(cases, supersedeCraftedCase{name: "a separately superseded concurrent index must have a valid removal", files: cf, entries: ce, tests: cp, want: []string{"index public.t_old_idx"}})
	cancelFiles := map[string]string{
		"0001_rows.up.sql":  "create table t(id text primary key, body text);",
		"0002_old_a.up.sql": "alter table t add column a text;",
		"0003_old_b.up.sql": "do $$begin if not exists(select from information_schema.columns where table_name='t' and column_name='a') then raise exception 'cancelled' using errcode = '57014'; end if; end$$;",
	}
	cancelFiles["0004_new_a.up.sql"] = supersedeDirective("0002_old_a.up.sql", cancelFiles["0002_old_a.up.sql"]) + "select 1;"
	cancelFiles["0005_new_b.up.sql"] = supersedeDirective("0003_old_b.up.sql", cancelFiles["0003_old_b.up.sql"]) + "select 1;"
	cases = append(cases, supersedeCraftedCase{
		name:  "a cancelled statement does not count as an impossible mix",
		files: cancelFiles,
		entries: map[string]supersedecases.Entry{
			"0004_new_a.up.sql": {Objects: []supersedecases.Object{{Name: "column public.t.a", RemoveSQL: "alter table t drop column if exists a", Reason: "Unused."}}},
			"0005_new_b.up.sql": {Needs: []supersedecases.Need{{Landed: "0003_old_b.up.sql", Requires: "0002_old_a.up.sql"}}},
		},
		tests: map[string]supersedeTest{"0004_new_a.up.sql": supersedeSharedTableProof(), "0005_new_b.up.sql": supersedeSharedTableProof()},
		want:  []string{"0003_old_b.up.sql", "57014"},
	})
	backingFiles := map[string]string{
		"0001_rows.up.sql": "create table t(id text primary key, body text);",
		"0002_old.up.sql":  "alter table t add constraint old_unique unique(body);",
	}
	backingFiles["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", backingFiles["0002_old.up.sql"]) + "select 1;"
	cases = append(cases, supersedeCraftedCase{
		name:  "listing a constraint's backing index is refused",
		files: backingFiles,
		entries: map[string]supersedecases.Entry{"0003_new.up.sql": {Objects: []supersedecases.Object{
			{Name: "constraint public.t.old_unique", RemoveSQL: "alter table t drop constraint if exists old_unique", Reason: "Unused unique constraint."},
			{Name: "index public.old_unique", RemoveSQL: "drop index if exists public.old_unique", Reason: "Backing index should not be listed separately."},
		}}},
		tests: map[string]supersedeTest{"0003_new.up.sql": supersedeSharedTableProof()},
		want:  []string{"index public.old_unique", "constraint public.t.old_unique"},
	})
	indexFiles := map[string]string{
		"0001_rows.up.sql": "create table t(id text primary key, body text);",
		"0002_old.up.sql":  "create index old_body on t(body); create index old_id on t(id);",
	}
	indexFiles["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", indexFiles["0002_old.up.sql"]) + "select 1;"
	cases = append(cases, supersedeCraftedCase{
		name:  "two leftover indexes can each be removed concurrently",
		files: indexFiles,
		entries: map[string]supersedecases.Entry{"0003_new.up.sql": {Objects: []supersedecases.Object{
			{Name: "index public.old_body", RemoveSQL: "drop index concurrently if exists old_body", Reason: "The non-unique index refuses no write."},
			{Name: "index public.old_id", RemoveSQL: "drop index concurrently if exists old_id", Reason: "The non-unique index refuses no write."},
		}}},
		tests: map[string]supersedeTest{"0003_new.up.sql": supersedeSharedTableProof()},
	})
	return cases
}
