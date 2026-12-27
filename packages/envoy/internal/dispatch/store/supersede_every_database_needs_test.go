package store

import (
	"maps"

	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
)

func supersedeNeedCases() []supersedeCraftedCase {
	files := map[string]string{
		"0001_rows.up.sql":  "create table t(id integer);",
		"0002_old_a.up.sql": "create table a(id integer);",
		"0003_old_b.up.sql": "create table b as select id+1 as id from a;",
	}
	files["0004_new_b.up.sql"] = supersedeDirective("0003_old_b.up.sql", files["0003_old_b.up.sql"]) + `create table b_new(id integer); do $$begin if to_regclass('b') is not null then insert into b_new select * from b; end if; end$$;`
	files["0005_new_a.up.sql"] = supersedeDirective("0002_old_a.up.sql", files["0002_old_a.up.sql"]) + `create table a_new(id integer); do $$begin if to_regclass('a') is not null then insert into a_new select * from a; end if; end$$;`
	entries := map[string]supersedecases.Entry{
		"0004_new_b.up.sql": {Objects: []supersedecases.Object{{Name: "relation public.b", RemoveSQL: "drop table if exists b", Reason: "The head uses b_new."}}},
		"0005_new_a.up.sql": {Objects: []supersedecases.Object{{Name: "relation public.a", RemoveSQL: "drop table if exists a", Reason: "The head uses a_new."}}, Needs: []supersedecases.Need{{Landed: "0003_old_b.up.sql", Requires: "0002_old_a.up.sql"}}},
	}
	base := supersedeLinkedProofs()
	proofs := map[string]supersedeTest{"0004_new_b.up.sql": base["0005_new_b.up.sql"], "0005_new_a.up.sql": base["0004_new_a.up.sql"]}
	return []supersedeCraftedCase{{name: "the later N declares a dependency when Ns run in reverse order", files: maps.Clone(files), entries: entries, tests: proofs}}
}
