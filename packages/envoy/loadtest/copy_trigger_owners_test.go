package main

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copyTriggerSQLNoise is what the census strips from a function's source before it reads the
// tables the function names: comments and quoted literals, which name a table in prose or as a
// value (tg_table_name = 'issues') without the function reading it.
var copyTriggerSQLNoise = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'`)

// copyTriggerCall is a call of a function by name.
var copyTriggerCall = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])([a-z_][a-z0-9_]*)\s*\(`)

// copyTriggerUse is one table that one trigger's function, or a function it calls, names; Inserts
// where it inserts rows of it.
type copyTriggerUse struct {
	Owner, Trigger, Table string
	Inserts               bool
}

// copyTriggerUses reads, from pg_trigger and the sources of public's functions, every table that
// each insert or update trigger of a table names, through each function its function calls.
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
		name        string
		use, insert *regexp.Regexp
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
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// tgtype's bits 4 and 16 are insert and update, the triggers the copy's writes fire.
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

// copyKeptWhole are the tables the copy leaves to triggers (KeptBy) whose rows each writer's
// trigger computes whole from what it reads, so a row is right where the writer the copy writes
// last follows every table any writer reads, and every other writer; copyKeptCounters are those
// whose rows are counters each write moves, and copyKeptQueues those whose rows queue the written
// rows' own keys for a worker to read after the commit, which a trigger's read of another table
// adds none of: both take any order. Every other table a trigger keeps takes its rows from what
// its writer reads at the write, so each table it reads is written before it.
var (
	copyKeptWhole = map[string]string{
		"search_coverage_issues": "search_coverage_issue_refresh recomputes an issue's row from its documents, versions, sources and embeddings, whichever table's trigger calls it",
		"priority_members":       "priority_members_recompute writes an issue's membership from its chain and its priority tuples, whether issues' or priority_tuples' trigger calls it",
		"issue_resolved":         "issue_resolved_recompute writes what an issue resolves from its chain and its component, whether issues' or issue_components' trigger calls it",
	}
	copyKeptCounters = map[string]string{
		"question_document_revisions": "a revision is a counter each write of a document's keys moves, compared only with itself (api/question_map_etag.go)",
		"question_owner_revisions":    "a revision is a counter each write of an owner's keys moves, compared only with itself (api/question_map_etag.go)",
		"question_version_revisions":  "a stamp each write of a version moves, compared only with itself (refs/question_blocks_cache.go)",
	}
	copyKeptQueues = map[string]string{
		"backlink_pending": "each marking trigger queues the keys of its statement's own rows; backlink_mark_links reads ask_blocks only for the marks it writes, and queues a link to a part whose id names no ask whatever ask_blocks holds (migration 20261221015400)",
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
//     written last follows every table the writers read, and a counter (copyKeptCounters) or a
//     queue of the written rows' keys (copyKeptQueues) takes any order.
func TestEveryTriggerOwnerIsWrittenInOrder(t *testing.T) {
	database := storetest.Open(t)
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
	// after holds, for each table the copy writes, each table it is written after by structure:
	// each its foreign keys name and copyWrittenAfter lists, and each of theirs.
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
		return ok && rule.Table == copyRuleReplicate && rule.KeptBy != ""
	}

	uses := copyTriggerUses(t, ctx, database.Pool)
	// keeps holds, for each table a trigger keeps, the triggers of a table the copy writes that
	// insert its rows; reads, for each such trigger, the tables the copy writes that it reads.
	keeps := map[string][]copyTriggerUse{}
	reads := map[[2]string][]string{}
	for _, use := range uses {
		if !written[use.Owner] {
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
		if _, ok := copyKeptCounters[target]; ok {
			continue
		}
		if _, ok := copyKeptQueues[target]; ok {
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
					t.Errorf("%s: the trigger %s of %s that keeps it reads %s, so the copy writes %s after %s (copyWrittenAfter), or names %s in copyKeptWhole, copyKeptCounters or copyKeptQueues with its reason", target, use.Trigger, use.Owner, table, use.Owner, table, target)
				}
			}
		}
	}
}

// TestEachReplicaHoldsItsMeaningVectors writes issues with comments, gives each issue and each
// comment's block an embedding, so the embeddings triggers write the clone's meaning vectors, and
// copies at multiple 3: meaning_vectors holds three times the clone's rows, a replica's written by
// the trigger from the replica's own owner.
func TestEachReplicaHoldsItsMeaningVectors(t *testing.T) {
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
	clone := countTable(t, ctx, database.Pool, "meaning_vectors")
	if clone == 0 {
		t.Fatal("the embeddings triggers wrote no meaning vector for the source, so the test reads nothing")
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if copied := countTable(t, ctx, database.Pool, "meaning_vectors"); copied != 3*clone {
		t.Errorf("meaning_vectors holds %d rows after the copy, want 3 times the clone's %d", copied, clone)
	}
}
