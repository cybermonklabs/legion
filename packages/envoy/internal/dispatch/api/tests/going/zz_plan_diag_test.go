//go:build testhooks

package going_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var pairedHiddenSourcesSQL = `with wanted(kind, id) as (select * from unnest($4::text[], $5::text[]))
	select 'project', p.key from wanted w join projects p on p.key = w.id where w.kind = 'project' and not ($3 or ` + access.ProjectClause("p.key", "$1") + `)
	union all
	select 'artifact', w.id from wanted w where w.kind = 'artifact' and not exists (
		select from artifacts a where a.id = ` + store.CastableUUID("w.id") + `
			and ($3 or ` + access.DocumentClause("a", "$1") + `) and ` + refs.VisibleKind("artifact", "a.ref_key", "$2") + `
			and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))
	union all
	select 'comment', w.id from wanted w where w.kind = 'comment' and not exists (
		select from comments c where c.id = ` + store.CastableUUID("w.id") + ` and c.deleted_at is null
			and ($3 or ` + access.ItemClause("c", "$1") + `) and ` + refs.VisibleKind("comment", "c.id::text", "$2") + `)
	union all
	select 'ask', w.id from wanted w where w.kind = 'ask' and not exists (
		select from asks k where k.id = ` + store.CastableUUID("w.id") + `
			and ($3 or ` + access.ItemClause("k", "$1") + `) and ` + refs.VisibleKind("ask", "k.id::text", "$2") + `)
	union all
	select 'message', w.id from wanted w where w.kind = 'message' and not exists (
		select from messages m where m.id = ` + store.CastableUUID("w.id") + ` and m.deleted_at is null
			and ($3 or ` + access.MessageClause("m", "$1") + `) and ` + refs.VisibleKind("message", "m.id::text", "$2") + `)
	union all
	select 'issue', w.id from wanted w where w.kind = 'issue' and not exists (
		select from issues i where i.key = w.id and ($3 or ` + access.ProjectClause("i.project_key", "$1") + `))
	union all
	select 'person', w.id from wanted w where w.kind = 'person' and not ($3 or ` + access.PersonClause("w.id", "$1") + `)
	union all
	select 'place_issue', w.id from wanted w where w.kind = 'place_issue' and ((not $3 and ` + access.IssueKeyHiddenClause("w.id", "$1") + `)
		or (not exists (select from issues i where i.key = w.id) and exists (select from projects p
			where p.key = substring(w.id from '^(.*)-[^-]*$') and substring(w.id from '-([0-9]+)$')::numeric < p.next_number)))`

func TestZZPlanDiagHiddenSources(t *testing.T) {
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	private := w.VaultIssue(t)
	alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
	viewer, err := going.Of(w.Server.Server).ViewerOf(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	pool := api.ServerDepsForTest(w.Server).Store.Pool
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	sql := going.HiddenSourcesSQLForTest
	cases := [][2][]string{
		{{"FERRY"}, {issue}},
		{{"FERRY", "VAULT"}, {issue, private}},
		{{"FERRY"}, {issue, private, "FERRY-999"}},
		{{"FERRY", "VAULT", "NOPE"}, {issue}},
	}
	args := func(c [2][]string) []any {
		return []any{access.VisibilityArgument(viewer), refs.VisibilityArg(alice), access.SeesEveryRow(viewer), c[0], []string(nil), []string(nil), []string(nil), []string(nil), c[1], []string(nil), []string(nil)}
	}
	run := func(label string, calls int) {
		var took []time.Duration
		for i := range calls {
			began := time.Now()
			rows, err := conn.Query(ctx, sql, args(cases[i%len(cases)])...)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
			}
			rows.Close()
			took = append(took, time.Since(began))
		}
		var generic, custom int64
		if err := conn.QueryRow(ctx, `select coalesce(sum(generic_plans), 0), coalesce(sum(custom_plans), 0) from pg_prepared_statements where statement = $1`, sql).Scan(&generic, &custom); err != nil {
			t.Fatal(err)
		}
		var total time.Duration
		for _, d := range took[5:] {
			total += d
		}
		t.Logf("plan diag %s: %d calls, mean after the 5th %v; pg_prepared_statements generic_plans %d custom_plans %d", label, calls, total/time.Duration(len(took)-5), generic, custom)
	}
	run("auto", 40)
	paired := func(c [2][]string) []any {
		var kinds, ids []string
		for _, key := range c[0] {
			kinds, ids = append(kinds, "project"), append(ids, key)
		}
		for _, key := range c[1] {
			kinds, ids = append(kinds, "issue"), append(ids, key)
		}
		return []any{access.VisibilityArgument(viewer), refs.VisibilityArg(alice), access.SeesEveryRow(viewer), kinds, ids}
	}
	collect := func(sql string, given []any) []string {
		rows, err := conn.Query(ctx, sql, given...)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var kind, id string
			if err := rows.Scan(&kind, &id); err != nil {
				t.Fatal(err)
			}
			got = append(got, kind+":"+id)
		}
		rows.Close()
		slices.Sort(got)
		return slices.Compact(got)
	}
	compare := func(label string) {
		for _, c := range cases {
			t.Logf("plan diag %s %v: nine arrays %v, one pair of arrays %v", label, c, collect(sql, args(c)), collect(pairedHiddenSourcesSQL, paired(c)))
		}
	}
	compare("before alice left VAULT")
	var took []time.Duration
	for i := range 40 {
		began := time.Now()
		collect(pairedHiddenSourcesSQL, paired(cases[i%len(cases)]))
		took = append(took, time.Since(began))
	}
	var total time.Duration
	for _, d := range took[5:] {
		total += d
	}
	var generic, custom int64
	if err := conn.QueryRow(ctx, `select coalesce(sum(generic_plans), 0), coalesce(sum(custom_plans), 0) from pg_prepared_statements where statement = $1`, pairedHiddenSourcesSQL).Scan(&generic, &custom); err != nil {
		t.Fatal(err)
	}
	t.Logf("plan diag one pair of arrays, auto: 40 calls, mean after the 5th %v; generic_plans %d custom_plans %d", total/35, generic, custom)
	for _, text := range []string{sql, pairedHiddenSourcesSQL} {
		rows, err := conn.Query(ctx, `explain (generic_plan, costs) `+text, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Logf("plan diag generic explain: %v", err)
			continue
		}
		var first string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			if first == "" {
				first = line
			}
		}
		rows.Close()
		t.Logf("plan diag generic explain of %.40q: first %q", text, first)
	}
	w.LeaveVault(t, private)
	viewer, err = going.Of(w.Server.Server).ViewerOf(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	compare("after alice left VAULT")
	for _, c := range cases[:2] {
		rows, err := conn.Query(ctx, `explain (analyze, summary, buffers, costs) `+sql, args(c)...)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		t.Logf("plan diag custom explain %v: first %q; %s", c, lines[0], strings.Join(lines[len(lines)-4:], " | "))
	}
	rows, err := conn.Query(ctx, `explain (generic_plan, costs) `+sql)
	if err != nil {
		t.Logf("plan diag generic explain: %v", err)
	} else {
		var first string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			if first == "" {
				first = line
			}
		}
		rows.Close()
		t.Logf("plan diag generic explain: first %q", first)
	}
	if _, err := conn.Exec(ctx, `set plan_cache_mode = force_generic_plan`); err != nil {
		t.Fatal(err)
	}
	run("force_generic_plan", 40)
	if _, err := conn.Exec(ctx, `set plan_cache_mode = force_custom_plan`); err != nil {
		t.Fatal(err)
	}
	run("force_custom_plan", 40)
	if _, err := conn.Exec(ctx, `reset plan_cache_mode`); err != nil {
		t.Fatal(err)
	}
}
