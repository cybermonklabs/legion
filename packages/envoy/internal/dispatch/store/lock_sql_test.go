package store

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func TestMayDependOnRelationRecognizesOnlyKnownSafeLockSQL(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		ownersLock, ownersLockShared, ownersTryLock,
		`select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtextextended('dispatch/github/graphql:' OPERATOR(pg_catalog.||) $1::pg_catalog.int8::pg_catalog.text OPERATOR(pg_catalog.||) ':' OPERATOR(pg_catalog.||) $2::pg_catalog.bool::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_lock_shared($1::pg_catalog.int8)`,
		`select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int8)`,
		`select pg_catalog.pg_advisory_xact_lock_shared($1::pg_catalog.int8)`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext($1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext($1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int4, pg_catalog.hashtext($2::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock_shared($1::pg_catalog.int4, pg_catalog.hashtext($2::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int4, 0)`,
		`select pg_catalog.pg_advisory_xact_lock(6900, 0)`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-slack-channel'), 0)`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-group-owner'), pg_catalog.hashtext($1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies'), pg_catalog.hashtext($1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0)`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-github-snippet-cache'), 0)`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-search-items'), 0)`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('agent-artifacts:' OPERATOR(pg_catalog.||) $1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('spec-terms:' OPERATOR(pg_catalog.||) $1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('issue-rank:' OPERATOR(pg_catalog.||) $1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('project-artifacts:' OPERATOR(pg_catalog.||) $1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('lens-kind:' OPERATOR(pg_catalog.||) $1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('ci-merged-head:' OPERATOR(pg_catalog.||) pg_catalog.lower($1::pg_catalog.text) OPERATOR(pg_catalog.||) ':' OPERATOR(pg_catalog.||) $2::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('ci_lane_controls'))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('delivery-session-groups'))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('search-coverage-counts'))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('priority-rank'))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('access_group:' OPERATOR(pg_catalog.||) $1::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('session-moves:' OPERATOR(pg_catalog.||) $1::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended($1::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deploy:' OPERATOR(pg_catalog.||) $1::pg_catalog.text OPERATOR(pg_catalog.||) ':' OPERATOR(pg_catalog.||) $2::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('merge-window-readiness-check:' OPERATOR(pg_catalog.||) $1::pg_catalog.text OPERATOR(pg_catalog.||) ':' OPERATOR(pg_catalog.||) $2::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('merge-window-readiness-policy:' OPERATOR(pg_catalog.||) $1::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtextextended('merge-window-readiness-policy:' OPERATOR(pg_catalog.||) $1::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('going_agent:' OPERATOR(pg_catalog.||) $1::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('going_runs:' OPERATOR(pg_catalog.||) $1::pg_catalog.text, 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('dispatch:push-waits', 0))`,
		`select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('machine_login_approvals:' OPERATOR(pg_catalog.||) pg_catalog.lower(pg_catalog.btrim($1::pg_catalog.text)), 0))`,
		`SeLeCt "pg_catalog"."pg_advisory_lock"(PG_CATALOG.HASHTEXT(/* key */ $1::pg_catalog.text)); -- end`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('it''s a key'))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext(($1::pg_catalog.text) OPERATOR(pg_catalog.||) $2::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::pg_catalog.text)::pg_catalog.int8)`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtextextended($1::pg_catalog.text, $2::pg_catalog.int8))`,
		strings.ReplaceAll(ownersLock, "select", "SeLeCt /* reviewed */"),
		strings.ReplaceAll(ownersLockShared, "select", "SELECT /* reviewed */"),
		`select pg_catalog.pg_advisory_lock(` + strings.Repeat("(", 14) + `1` + strings.Repeat(")", 14) + `)`,
	} {
		if mayDependOnRelation(sql) {
			t.Errorf("reviewed SQL requires a split: %s", sql)
		}
	}
	for _, sql := range []string{
		ownerLock, PullRequestHeadsLock, PullRequestHeadRowsLock, SessionOwnersLock,
		`select pg_catalog.pg_advisory_lock($1)`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1))`,
		`select locked_key from public.owner_lock('exclusive', $1, $2::pg_catalog.text[], 0, 0) as owner_lock`,
		`select pg_catalog.pg_advisory_lock(v.lock_key) from (values (1)) as v(k)`,
		`select pg_catalog.pg_advisory_lock(lock_key)`,
		`select pg_catalog.pg_advisory_lock(v.lock_key)`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.lock_key)`,
		`select pg_catalog.pg_advisory_lock(unknown_lock_key())`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.unknown_lock_key())`,
		`select pg_catalog.pg_advisory_lock((row(1)::t).k)`,
		`select pg_catalog.pg_advisory_lock(($1::t).k)`,
		`select pg_catalog.pg_advisory_lock($1::custom_key_type)`,
		`select pg_catalog.pg_advisory_lock($1::public.int8)`,
		`select pg_catalog.pg_advisory_lock($1::int8)`,
		`select pg_catalog.pg_advisory_lock($1::pg_catalog.int8[])`,
		`select pg_catalog.pg_advisory_lock($1::pg_catalog.int2)`,
		`select pg_catalog.pg_advisory_lock($1::pg_catalog.text)`,
		`select pg_catalog.pg_advisory_lock($1::pg_catalog.bool)`,
		`select pg_catalog.pg_advisory_lock($1::pg_catalog.int8, 0)`,
		`select pg_catalog.pg_advisory_lock(0, $1::pg_catalog.int8)`,
		`select pg_catalog.pg_advisory_lock()`,
		`select pg_catalog.pg_advisory_lock(1, 2, 3)`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext(1))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::pg_catalog.int8))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtextextended($1::pg_catalog.text, $2))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtextextended($1::pg_catalog.text, $2::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext(pg_catalog.lower(1)))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext(pg_catalog.btrim($1::pg_catalog.bool)))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' || $1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' OPERATOR(public.||) $1::pg_catalog.text))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' OPERATOR(pg_catalog.||) $1))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' OPERATOR(pg_catalog.||) $1::pg_catalog.int8))`,
		`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::pg_catalog.bool OPERATOR(pg_catalog.||) 'key'))`,
		`select public.pg_advisory_lock(1)`,
		`select pg_advisory_lock(1)`,
		`select pg_catalog."PG_ADVISORY_LOCK"(1)`,
		`select pg_catalog.pg_advisory_lock(hashtext('key'))`,
		`select pg_catalog.count(pg_catalog.pg_advisory_xact_lock(1))`,
		`perform pg_catalog.pg_advisory_xact_lock(1)`,
		`select 1`, `select 'key'`, `select pg_catalog.lower('key')`,
		`select pg_catalog.pg_advisory_lock(1) as other`,
		`select pg_catalog.pg_advisory_lock(1) as owner_lock`,
		`select pg_catalog.pg_advisory_lock(1), pg_catalog.pg_advisory_lock(2)`,
		`select distinct pg_catalog.pg_advisory_lock(1)`,
		`select pg_catalog.pg_advisory_lock(1) order by 1`,
		`select pg_catalog.pg_advisory_lock(1) offset 0`,
		`select pg_catalog.pg_advisory_lock(1) where true`,
		`select pg_catalog.pg_advisory_lock(1) from (values (1)) v(k)`,
		`select pg_catalog.pg_advisory_lock(1); select 1`,
		`select pg_catalog.pg_advisory_lock(1 + 2)`,
		`select pg_catalog.pg_advisory_lock(1.0)`,
		`select pg_catalog.pg_advisory_lock(9223372036854775808)`,
		`select pg_catalog.pg_advisory_lock(` + strings.Repeat("(", 17) + `1` + strings.Repeat(")", 17) + `)`,
		`select ` + strings.Repeat(`1, `, 256) + `1`,
		`select 1 from t where id = $1 for update`, `table t for update`, `lock table t`,
		`update t set n = 1`, `insert into t values (1)`, `delete from t`,
		`with c as (select 1) select * from c`, `select (select 1)`,
		`select pg_catalog.pg_advisory_lock('unfinished)`, `select $$unfinished`, `select /* unfinished`,
		`select pg_catalog.pg_advisory_lock($::pg_catalog.int8)`,
		`select pg_catalog.pg_advisory_lock($1junk)`, `select pg_catalog.pg_advisory_lock((1)`,
		`"select" pg_catalog.pg_advisory_lock(1)`, ``, `-- select 1`,
	} {
		if !mayDependOnRelation(sql) {
			t.Errorf("unknown SQL bypasses the prepare split: %s", sql)
		}
	}
}

func TestReviewedLockTemplatesRequireEveryToken(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{ownersLock, ownersLockShared, ownersTryLock} {
		for _, suffix := range []string{" where true", " offset 0", "; select 1", " as another"} {
			if !mayDependOnRelation(sql + suffix) {
				t.Errorf("template accepted additional clause %q: %s", suffix, sql)
			}
		}
	}
	for _, row := range []struct{ sql, old, replacement string }{
		{ownersLock, "'exclusive'", "'EXCLUSIVE'"},
		{ownersLock, "0::pg_catalog.float8", "0"},
		{ownersLock, "$1::pg_catalog.int4", "$1"},
		{ownersLock, "locked_key", "other_key"},
		{ownersLock, "public.owner_lock", "\"public\".\"owner_lock\""},
		{ownersLock, "as owner_lock", "as OWNER_LOCK"},
		{ownersLock, "'exclusive'::pg_catalog.text", "'exclusive'::pg_catalog.varchar"},
		{ownersLock, "0::pg_catalog.float8", "0::pg_catalog.int4"},
		{ownersLock, "$2::pg_catalog.text[]", "$3::pg_catalog.text[]"},
		{ownersLock, "pg_catalog.float8", "PG_CATALOG.FLOAT8"},
		{ownersTryLock, "'try'::pg_catalog.text", "'try'::pg_catalog.varchar"},
	} {
		sql := strings.Replace(row.sql, row.old, row.replacement, 1)
		if sql == row.sql {
			t.Fatalf("missing mutation target %q in %s", row.old, row.sql)
		}
		if !mayDependOnRelation(sql) {
			t.Errorf("changed template bypasses the prepare split: %s", sql)
		}
	}
}

func TestLockSQLRecognitionKeepsItsTokenAndDepthBounds(t *testing.T) {
	t.Parallel()
	sql := `select pg_catalog.pg_advisory_lock(pg_catalog.hashtext(('key'` +
		strings.Repeat(` OPERATOR(pg_catalog.||) 'key'`, 34) + `)::pg_catalog.text))`
	tokens, reader := 0, pgmigrate.Tokens(sql)
	for reader.Next().Kind != pgmigrate.TokenEnd {
		tokens++
	}
	if reader.FailAt() >= 0 || tokens != 256 {
		t.Fatalf("the token-boundary input has %d tokens, want 256", tokens)
	}
	if mayDependOnRelation(sql) {
		t.Fatal("the reviewed scalar expression at 256 tokens requires a split")
	}
	if !mayDependOnRelation(sql + ";") {
		t.Fatal("the valid scalar expression above 256 tokens bypasses the split")
	}
	for _, row := range []struct {
		nested  int
		depends bool
	}{{14, false}, {15, true}} {
		sql := `select pg_catalog.pg_advisory_lock(` + strings.Repeat("(", row.nested) +
			`1` + strings.Repeat(")", row.nested) + `)`
		if got := mayDependOnRelation(sql); got != row.depends {
			t.Errorf("the depth-%d scalar expression requires a split=%t, want %t", row.nested+1, got, row.depends)
		}
	}
}

func TestAPullRequestHasOneLockWhateverTheSpellingOfItsRepository(t *testing.T) {
	t.Parallel()
	const capitals, small, number = "Acme/Widgets", "acme/widgets", 501
	if PullRequestHeadLockOf(capitals, number) != PullRequestHeadLockOf(small, number) {
		t.Errorf("%s and %s have two locks in the queue: %+v and %+v", capitals, small, PullRequestHeadLockOf(capitals, number), PullRequestHeadLockOf(small, number))
	}
	database := openTestStore(t)
	for _, repo := range []string{capitals, small} {
		var inOne bool
		if err := database.Pool.QueryRow(t.Context(), `
			select (select `+PullRequestHeadLockKey+` from (values ($2::bigint)) as pr(number)) = (select `+
			strings.ReplaceAll(PullRequestHeadAdvisoryKey, "$1", "$3::text")+`)`, repo, number, PullRequestHeadLockArg(repo, number)).Scan(&inOne); err != nil {
			t.Fatalf("read the keys of %s#%d: %v", repo, number, err)
		}
		if !inOne {
			t.Errorf("a list of heads and a single head of %s#%d take two different locks", repo, number)
		}
	}
}
