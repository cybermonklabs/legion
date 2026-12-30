package main

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var copyTriggerSQLNoise = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'`)

var copyTriggerCall = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])([a-z_][a-z0-9_]*)\s*\(`)

type copyTriggerUse struct {
	Owner, Trigger, Table string
	Inserts, Changes      bool
}

func copyTriggerUses(t *testing.T, ctx context.Context, pool *store.Pool) []copyTriggerUse {
	t.Helper()
	sources := map[string][]string{}
	rows, err := pool.Query(ctx, `select proname, prosrc from pg_proc where pronamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read public's functions: %v", err)
	}
	for rows.Next() {
		var name, src string
		if err := rows.Scan(&name, &src); err != nil {
			t.Fatal(err)
		}
		sources[name] = append(sources[name], copyTriggerSQLNoise.ReplaceAllString(src, " "))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	type tableNames struct {
		name                string
		use, insert, change *regexp.Regexp
	}
	var tables []tableNames
	rows, err = pool.Query(ctx, `select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatalf("list public base tables: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		quoted := regexp.QuoteMeta(name)
		tables = append(tables, tableNames{
			name:   name,
			use:    regexp.MustCompile(`(?i)(?:^|[^a-z0-9_.])(?:public\.)?` + quoted + `(?:[^a-z0-9_]|$)`),
			insert: regexp.MustCompile(`(?i)insert\s+into\s+(?:public\.)?` + quoted + `(?:[^a-z0-9_]|$)`),
			change: regexp.MustCompile(`(?i)(?:update|delete\s+from)\s+(?:only\s+)?(?:public\.)?` + quoted + `(?:[^a-z0-9_]|$)`),
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err = pool.Query(ctx, `
		select c.relname, t.tgname, p.proname
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal
		  and t.tgenabled in ('O', 'A') and t.tgtype & (4 | 16) <> 0
		order by 1, 2`)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	type trigger struct{ owner, name, function string }
	var triggers []trigger
	for rows.Next() {
		var tg trigger
		if err := rows.Scan(&tg.owner, &tg.name, &tg.function); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, tg)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var uses []copyTriggerUse
	for _, tg := range triggers {
		reached := map[string]bool{tg.function: true}
		for queue := []string{tg.function}; len(queue) > 0; queue = queue[1:] {
			for _, src := range sources[queue[0]] {
				for _, m := range copyTriggerCall.FindAllStringSubmatch(src, -1) {
					if name := strings.ToLower(m[1]); sources[name] != nil && !reached[name] {
						reached[name] = true
						queue = append(queue, name)
					}
				}
			}
		}
		for _, table := range tables {
			if table.name == tg.owner {
				continue
			}
			use := copyTriggerUse{Owner: tg.owner, Trigger: tg.name, Table: table.name}
			named := false
			for function := range reached {
				for _, src := range sources[function] {
					if table.use.MatchString(src) {
						named = true
						use.Inserts = use.Inserts || table.insert.MatchString(src)
						use.Changes = use.Changes || table.change.MatchString(src)
					}
				}
			}
			if named {
				uses = append(uses, use)
			}
		}
	}
	return uses
}

var (
	copyKeptWhole = map[string]string{
		"priority_members": "priority_members_recompute writes an issue's membership from its chain and its priority tuples, whether issues' or priority_tuples' trigger calls it",
		"issue_resolved":   "issue_resolved_recompute writes what an issue resolves from its chain and its component, whether issues' or issue_components' trigger calls it",
	}
	copyWrittenForPaused = map[string]string{
		"document_search":        "copyBulkWrites writes each document's row from its newest version",
		"issues":                 "copyBulkWrites computes each issue's search vector over its newest spec",
		"search_coverage_issues": "rebuild recomputes each issue's row, whatever its triggers wrote",

		"meaning_vectors":             "the trigger clears a vector whose embedding changed, and the copy changes an embedding's times alone",
		"user_agent_thread_dismissed": "the trigger clears a mark at a later message, and the source's marks already follow all its messages",
	}
)

// TestEveryTriggerOwnerIsWrittenInOrder reads from pg_trigger, and from the source of each
// trigger's function and of each function it calls, the tables a trigger of a table the copy
// writes names. The copy writes tables in the order its foreign keys and copyWrittenAfter give
// (copyReplicatedTables), and the test fails naming each of these the order does not hold:
//   - a trigger that inserts rows of a table the copy writes too has that table written after its
//     own, so a replica keeps the copy's row rather than the trigger's;
//   - a trigger that keeps a table the copy leaves to triggers (KeptBy), and reads a table the copy
//     writes, has that table written before its own, so the row it writes for a replica reads the
//     replica's rows; where each writer computes the kept rows whole (copyKeptWhole), the writer
//     written last follows every table the writers read.
//
// A trigger the multiply pauses writes nothing, so it takes no part. It holds each of
// copySchemas to that.
func TestEveryTriggerOwnerIsWrittenInOrder(t *testing.T) {
	t.Parallel()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			requireTriggerOwnersInOrder(t, schema.open(t))
		})
	}
}

func requireTriggerOwnersInOrder(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	order, _ := copyReplicatedTables(meta)
	written := map[string]bool{}
	for _, table := range order {
		written[table] = true
	}
	after := map[string]map[string]bool{}
	for _, table := range order {
		seen := map[string]bool{}
		for queue := []string{table}; len(queue) > 0; queue = queue[1:] {
			next := append(slices.Collect(maps.Keys(meta[queue[0]].ParentCols)), copyWrittenAfter[queue[0]]...)
			for _, p := range next {
				if written[p] && !seen[p] {
					seen[p] = true
					queue = append(queue, p)
				}
			}
		}
		after[table] = seen
	}
	kept := func(table string) bool {
		rule, ok := copyRules[table]
		return ok && rule.Table == copyRuleReplicate && !rule.replicated()
	}
	paused := copyPausedNames(t, ctx, database.Pool)

	uses := copyTriggerUses(t, ctx, database.Pool)
	keeps := map[string][]copyTriggerUse{}
	reads := map[[2]string][]string{}
	for _, use := range uses {
		if !written[use.Owner] || paused[[2]string{use.Owner, use.Trigger}] {
			continue
		}
		switch {
		case use.Inserts && written[use.Table]:
			if !after[use.Table][use.Owner] {
				t.Errorf("%s: the trigger %s of %s inserts its rows, so the copy writes %s after %s (copyWrittenAfter)", use.Table, use.Trigger, use.Owner, use.Table, use.Owner)
			}
		case use.Inserts && kept(use.Table):
			keeps[use.Table] = append(keeps[use.Table], use)
		case !use.Inserts && written[use.Table]:
			key := [2]string{use.Owner, use.Trigger}
			reads[key] = append(reads[key], use.Table)
		}
	}
	if len(keeps) == 0 {
		t.Fatal("no trigger of a table the copy writes keeps a table the copy leaves to triggers, so the test reads nothing")
	}
	for _, target := range slices.Sorted(maps.Keys(keeps)) {
		if _, ok := copyWrittenForPaused[target]; ok {
			continue
		}
		if _, ok := copyKeptWhole[target]; ok {
			writers, inputs := map[string]bool{}, map[string]bool{}
			for _, use := range keeps[target] {
				writers[use.Owner], inputs[use.Owner] = true, true
				for _, table := range reads[[2]string{use.Owner, use.Trigger}] {
					inputs[table] = true
				}
			}
			last := ""
			for _, table := range order {
				if writers[table] {
					last = table
				}
			}
			for _, input := range slices.Sorted(maps.Keys(inputs)) {
				if input != last && !after[last][input] {
					t.Errorf("%s: each writer's trigger computes its rows whole, and %s, the writer the copy writes last, is not written after %s, which a writer reads or is (copyWrittenAfter)", target, last, input)
				}
			}
			continue
		}
		for _, use := range keeps[target] {
			for _, table := range reads[[2]string{use.Owner, use.Trigger}] {
				if !after[use.Owner][table] {
					t.Errorf("%s: the trigger %s of %s that keeps it reads %s, so the copy writes %s after %s (copyWrittenAfter), or names %s in copyKeptWhole with its reason", target, use.Trigger, use.Owner, table, use.Owner, table, target)
				}
			}
		}
	}
}

func copyPausedNames(t *testing.T, ctx context.Context, pool *store.Pool) map[[2]string]bool {
	t.Helper()
	rows, err := pool.Query(ctx, copyQuietTriggersSQL, copyQuietTables, copyQuietTriggers())
	if err != nil {
		t.Fatalf("read the triggers the multiply pauses: %v", err)
	}
	paused := map[[2]string]bool{}
	var table, name, enabled string
	if _, err := pgx.ForEachRow(rows, []any{&table, &name, &enabled}, func() error {
		paused[[2]string{table, name}] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return paused
}

// TestEachPausedTriggerWritesRowsTheCopyWritesItself reads what each trigger that the multiply
// pauses writes. Each table is one the copy empties or keeps as the source's, one it writes from its
// source's rows, or one with its own statement (copyWrittenForPaused): the copy lacks no row for a
// pause. No trigger that counts rows for search coverage is paused. It holds each of
// copySchemas to that.
func TestEachPausedTriggerWritesRowsTheCopyWritesItself(t *testing.T) {
	t.Parallel()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			requirePausedTriggersCovered(t, schema.open(t))
		})
	}
}

func requirePausedTriggersCovered(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	paused := copyPausedNames(t, ctx, database.Pool)
	read := map[string]bool{}
	for _, use := range copyTriggerUses(t, ctx, database.Pool) {
		if !paused[[2]string{use.Owner, use.Trigger}] || !use.Inserts && !use.Changes {
			continue
		}
		read[use.Table] = true
		rule := copyRules[use.Table]
		_, named := copyWrittenForPaused[use.Table]
		switch {
		case named, rule.Table == copyRuleOmit, rule.Table == copyRuleCache, rule.Table == copyRuleOwed:
		case use.Table == "search_coverage_deltas":
			t.Errorf("the multiply pauses the trigger %s of %s, which counts its rows for search coverage", use.Trigger, use.Owner)
		case !rule.replicated():
			t.Errorf("the multiply pauses the trigger %s of %s, which writes %s, and the copy writes no row of it itself", use.Trigger, use.Owner, use.Table)
		case !use.Inserts:
			t.Errorf("the multiply pauses the trigger %s of %s, which changes rows of %s that the copy takes from its source: name the statement that changes them in copyWrittenForPaused", use.Trigger, use.Owner, use.Table)
		}
	}
	for table := range copyWrittenForPaused {
		if !read[table] {
			t.Errorf("copyWrittenForPaused names %s, which no paused trigger writes", table)
		}
	}
}

// TestTheMultiplyPausesTheTriggersOfTheStepOrder holds the multiply to pausing the two triggers that
// index a run as its node and its link are inserted. Each locks its issue's count, and several
// connections write the shards of one table, so two of them would wait for each other's issues.
func TestTheMultiplyPausesTheTriggersOfTheStepOrder(t *testing.T) {
	t.Parallel()
	paused := copyPausedNames(t, t.Context(), openStepOrderSchema(t).Pool)
	for table, name := range map[string]string{"workflow_nodes": "workflow_step_node_insert", "workflow_tuples": "workflow_step_link_insert"} {
		if !paused[[2]string{table, name}] {
			t.Errorf("the multiply leaves the trigger %s of %s on", name, table)
		}
	}
}

// TestEachReplicaHoldsItsMeaningVectors writes issues with comments, gives each issue and each
// comment's block an embedding, so the embeddings triggers write the clone's meaning vectors,
// deletes one issue's vector, since production holds a vector for only some of its embeddings, and
// copies at multiple 3: meaning_vectors holds three times the clone's rows, as the copy's record
// counts them, no replica of that issue holds a vector, and each vector is its own embedding's,
// the halfvec's rounding apart.
func TestEachReplicaHoldsItsMeaningVectors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "MVC", 3)
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		select 'issue', i.key, 'text', 'h', 'h', 'm', $1::vector, i.project_key, now() from issues i where i.project_key = 'MVC'
		union all
		select 'comment_block', 'comment/' || c.id || '#b1', 'text', 'h', 'h', 'm', $1::vector, 'MVC', now()
		from comments c join issues i on i.key = c.issue_key where i.project_key = 'MVC'
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
		copyTestVector(1)); err != nil {
		t.Fatalf("embed the source: %v", err)
	}
	unvectored := func() (n int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings e where e.kind = 'issue'
			and not exists (select from meaning_vectors m where m.kind = e.kind and m.id = e.id)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := database.Pool.Exec(ctx, `delete from meaning_vectors
		where kind = 'issue' and id = (select min(id) from meaning_vectors where kind = 'issue')`); err != nil {
		t.Fatalf("delete an issue's meaning vector: %v", err)
	}
	clone := countTable(t, ctx, database.Pool, "meaning_vectors")
	if clone == 0 || unvectored() != 1 {
		t.Fatalf("the source holds %d meaning vectors and %d issue embeddings without one, want some and 1, so the test reads nothing", clone, unvectored())
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	copied := countTable(t, ctx, database.Pool, "meaning_vectors")
	if copied != 3*clone {
		t.Errorf("meaning_vectors holds %d rows after the copy, want 3 times the clone's %d", copied, clone)
	}
	if i := slices.IndexFunc(rec.Kinds, func(k copyKindCount) bool { return k.Kind == copyKindMeaningVectors }); i < 0 ||
		rec.Kinds[i].Clone != clone || rec.Kinds[i].Copy != copied {
		t.Errorf("the copy's record counts the kinds %+v, want meaning_vectors at clone %d and copy %d", rec.Kinds, clone, copied)
	}
	if n := unvectored(); n != 3 {
		t.Errorf("%d issue embeddings have no meaning vector after the copy, want the issue's and its 2 replicas'", n)
	}
	var stray int64
	var far float64
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where e.id is null), coalesce(max(m.embedding <=> e.embedding::halfvec), 0)
		from meaning_vectors m left join embeddings e on e.kind = m.kind and e.id = m.id`).Scan(&stray, &far); err != nil {
		t.Fatal(err)
	}
	if stray != 0 || far > 1e-4 {
		t.Errorf("%d meaning vectors name no embedding, and the farthest stands %g from its embedding's, want none and at most 1e-4", stray, far)
	}
}
