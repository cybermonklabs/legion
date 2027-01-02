//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

func openOldCatalog(t *testing.T) oldCatalog {
	t.Helper()
	return openOldCatalogBeforeFill(t, nil)
}

func openOldCatalogBeforeFill(t *testing.T, beforeFill func(*Store, []string)) oldCatalog {
	t.Helper()
	started := time.Now()
	phase := func(name string) { t.Logf("FILL_FIXTURE_PHASE %s %s", name, time.Since(started)) }
	defer phase("complete")
	catalog := oldCatalog{database: openTestStore(t), unkey: map[string]string{}}
	phase("database")
	seedContentProjects(t, catalog.database)
	phase("projects")
	stamped := stampedTables()
	seedContentCatalog(t, catalog.database, stamped)
	phase("catalog")
	changeRow(t, catalog.database, `update request_key_steps set entry = '{"key":"KEYCASE-1"}'`)
	changeRow(t, catalog.database, `update delivery_intents set post_kind = 'comment', post_id = (select id from comments order by id limit 1)`)
	changeRow(t, catalog.database, `update word_questions set person = 'carol'`)
	phase("special-rows")
	if beforeFill != nil {
		beforeFill(catalog.database, stamped)
		phase("diagnostic-snapshot")
	}
	measureWaits := recordFillWaits(t, catalog.database)
	if err := catalog.database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	phase("initial-fill")
	measureWaits()
	return describeOldCatalog(t, catalog.database, stamped, func(statement string) { changeRow(t, catalog.database, statement) })
}

func describeOldCatalog(t *testing.T, database *Store, stamped []string, disable func(string)) oldCatalog {
	t.Helper()
	catalog := oldCatalog{database: database, unkey: map[string]string{}}
	for _, fill := range rowSecurityKeyFills() {
		if !slices.Contains(stamped, fill.table) || slices.Contains(catalog.tables, fill.table) {
			continue
		}
		catalog.tables = append(catalog.tables, fill.table)
		_, stripped := rowSecurityStoredProtection(t, catalog.database, fill.table)
		if len(stripped) != 0 {
			catalog.unkey[fill.table] = `update public.` + fill.table + ` set ` + strings.Join(stripped, ` = null, `) + ` = null`
		}
		if guard := keyFillFixtureOf(keyFill{table: fill.table, progress: fill.table, over: fill.table}, 1).guard; guard != "" {
			disable(`alter table public.` + fill.table + ` disable trigger ` + guard)
		}
	}
	return catalog
}

func oldCatalogState(t *testing.T, q Queryer) map[string]string {
	t.Helper()
	ctx := t.Context()
	rows, err := q.Query(ctx, `select n.nspname::text, c.relname::text, c.relkind::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'm', 'S')
		order by n.nspname, c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	type relation struct{ Schema, Name, Kind string }
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
	if err != nil || len(relations) == 0 {
		t.Fatalf("read the old catalog relation inventory: %d relations, %v", len(relations), err)
	}
	state := make(map[string]string, len(relations)+1)
	sequences := 0
	for _, item := range relations {
		name := pgx.Identifier{item.Schema, item.Name}.Sanitize()
		from := name
		if item.Kind == "r" || item.Kind == "p" {
			from = "only " + name
		}
		statement := `select coalesce(jsonb_agg(value order by value), '[]'::jsonb)::text
			from (select to_jsonb(t) as value from ` + from + ` t) snapshot`
		if item.Kind == "S" {
			statement = `select jsonb_build_object('last_value', last_value, 'log_cnt', log_cnt, 'is_called', is_called)::text from ` + name
			sequences++
		}
		var value string
		if err := q.QueryRow(ctx, statement).Scan(&value); err != nil {
			t.Fatalf("snapshot %s: %v", name, err)
		}
		state[name] = value
	}
	if sequences == 0 {
		t.Fatal("the old catalog snapshot found no sequences")
	}
	t.Logf("OLD_CATALOG_SEQUENCE_STATE count=%d", sequences)
	var triggers string
	if err := q.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_array(
			c.relname, g.tgname, g.tgenabled, pg_get_triggerdef(g.oid)) order by c.relname, g.tgname), '[]'::jsonb)::text
		from pg_trigger g join pg_class c on c.oid = g.tgrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public'`).Scan(&triggers); err != nil {
		t.Fatalf("snapshot public trigger definitions and state: %v", err)
	}
	state["trigger state"] = triggers
	return state
}

func changedOldCatalogState(before, after map[string]string) []string {
	var changed []string
	for name, want := range before {
		if got, ok := after[name]; !ok || got != want {
			changed = append(changed, name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

func (c oldCatalog) names(t *testing.T, name string, edge RowSecurityParent) (found bool) {
	t.Helper()
	if err := c.database.Pool.QueryRow(t.Context(), `select exists (select from public.`+name+` t, public.`+edge.Table+` p where `+edge.On+`)`).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func (c oldCatalog) read(t *testing.T, q Queryer, name string) (rows catalogRows) {
	t.Helper()
	metadata := rowSecurityMetadataOf(t, name)
	var columns []string
	for _, column := range metadata.Columns {
		columns = append(columns, "t."+column.Name)
	}
	if err := q.QueryRow(t.Context(), `select coalesce(jsonb_agg(keys order by t.ctid)::text, ''),
		coalesce(bool_and((`+metadata.Complete+`) is true), false), coalesce(bool_or(keys::text like '%"`+NobodyTarget+`"%'), false)
		from public.`+name+` t, lateral jsonb_build_array(`+strings.Join(columns, ", ")+`) keys`).
		Scan(&rows.keys, &rows.complete, &rows.closed); err != nil {
		t.Fatalf("read the keys of %s: %v", name, err)
	}
	return rows
}

func (c oldCatalog) takeEveryKey() (statements []string) {
	for _, name := range c.tables {
		if statement := c.unkey[name]; statement != "" {
			statements = append(statements, statement)
		}
	}
	return statements
}

// TestNoRowIsClosedWhileItsSourceIsThere takes every key from the catalog, as every row was stored before the release, and
// then fills or saves the rows of one table before their sources have a key.
func TestNoRowIsClosedWhileItsSourceIsThere(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	changeRow(t, catalog.database, `create schema kept`)
	if err := rolledBack(t, catalog.database.Pool, func(old pgx.Tx) error {
		if err := inReplicaRole(t.Context(), old, catalog.takeEveryKey()...); err != nil {
			return err
		}
		for _, name := range catalog.tables {
			for way, step := range map[string]func(tx pgx.Tx) error{
				"the fill": func(tx pgx.Tx) error { return fillAlone(t.Context(), tx, name) },
				"a save": func(tx pgx.Tx) error {
					if err := inReplicaRole(t.Context(), tx, takeAway(name)...); err != nil {
						return err
					}
					return saveKept(t.Context(), tx, name)
				},
			} {
				if err := rolledBack(t, old, func(tx pgx.Tx) error {
					if err := step(tx); err != nil {
						return err
					}
					if rows := catalog.read(t, tx, name); rows.closed {
						t.Errorf("%s of %s closes a row whose source is there without a key: %s", way, name, rows.keys)
					}
					return nil
				}); err != nil {
					t.Errorf("%s of %s before its sources have a key: %v", way, name, err)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTheWholeFillFindsTheSourceOfEveryOldRow takes every key from the catalog as TestNoRowIsClosedWhileItsSourceIsThere
// does, and then fills all tables.
func TestTheWholeFillFindsTheSourceOfEveryOldRow(t *testing.T) {
	t.Parallel()
	var withoutInitialFill map[string]string
	catalog := openOldCatalogBeforeFill(t, func(database *Store, stamped []string) {
		if err := rolledBack(t, database.Pool, func(tx pgx.Tx) error {
			trial := describeOldCatalog(t, database, stamped, func(statement string) {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("disable the trial fixture guard: %v", err)
				}
			})
			if err := inReplicaRole(t.Context(), tx, append(trial.takeEveryKey(), `delete from public.key_fills`)...); err != nil {
				return err
			}
			withoutInitialFill = oldCatalogState(t, tx)
			changed, err := tx.Exec(t.Context(), `update public.word_questions set person = 'dave' where person = 'carol'`)
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("plant one changed word question: %d rows, %v", changed.RowsAffected(), err)
			}
			if changed := changedOldCatalogState(withoutInitialFill, oldCatalogState(t, tx)); !slices.Contains(changed, `"public"."word_questions"`) {
				t.Fatalf("the state comparison missed its planted word question, changed entries: %v", changed)
			}
			t.Log("OLD_CATALOG_CONTROL detected word_questions")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	resetStarted := time.Now()
	if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, append(catalog.takeEveryKey(), `delete from public.key_fills`)...)
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("OLD_CATALOG_REFILL_PHASE reset %s", time.Since(resetStarted))
	if err := rolledBack(t, catalog.database.Pool, func(tx pgx.Tx) error {
		withInitialFill := oldCatalogState(t, tx)
		changed := changedOldCatalogState(withoutInitialFill, withInitialFill)
		t.Logf("OLD_CATALOG_COMPARISON entries=%d changed=%v", len(withInitialFill), changed)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refillStarted := time.Now()
	measureRefillWaits := recordFillWaits(t, catalog.database)
	if err := catalog.database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	measureRefillWaits()
	t.Logf("OLD_CATALOG_REFILL_PHASE fill %s", time.Since(refillStarted))
	checksStarted := time.Now()
	defer func() { t.Logf("OLD_CATALOG_REFILL_PHASE checks %s", time.Since(checksStarted)) }()
	requireRowSecurityExpectedKeys(t, catalog.database, catalog.tables)
	for _, name := range catalog.tables {
		if rows := catalog.read(t, catalog.database.Pool, name); rows.closed || !rows.complete {
			t.Errorf("after the whole fill the rows of %s are closed=%t and complete=%t, want them open and complete: %s", name, rows.closed, rows.complete, rows.keys)
		}
	}
	if counted, err := catalog.database.UnsourcedRows(t.Context()); err != nil || len(counted) != 0 {
		t.Errorf("the fill counts %q without their source (%v), want none", counted, err)
	}
}

// TestARowWithoutItsSourceIsClosedUntilTheSourceComes loses each table's sources in turn. Required sources close the row;
// a row with an independent home keeps that home. A source's insert reaches only its Late and Changes dependencies, and of
// a table with rows of several kinds those whose own kind is Late.
func TestARowWithoutItsSourceIsClosedUntilTheSourceComes(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	changeRow(t, catalog.database, messageBridgeOffForTest)
	changeRow(t, catalog.database, `create schema kept`)
	closed := map[string]int{}
	var kept []string
	for _, name := range catalog.tables {
		sources := catalog.sources(name)
		if len(sources) == 0 {
			continue
		}
		before := catalog.read(t, catalog.database.Pool, name)
		afterInsert := false
		for _, source := range sources {
			afterInsert = afterInsert || source == "agent_sessions" ||
				slices.ContainsFunc(RowSecurityClasses[name].edges(), func(edge RowSecurityParent) bool {
					return edge.Table == source && edge.Late && catalog.names(t, name, edge)
				}) || slices.ContainsFunc(RowSecurityClasses[source].Changes, func(edge RowSecurityParent) bool {
				return edge.Table == name && RowSecurityClasses[source].passesAtInsert(edge)
			})
		}
		own := map[string]catalogRows{
			"going_requests":         {keys: `[["SEEDA", null, null, [], false, []]]`, complete: true},
			"request_keys":           {keys: `[[null, "deployment", [], [], false, []]]`, complete: true},
			"session_owners":         {keys: `[[null, "session:catalog-session", []]]`, complete: true},
			"word_questions":         {keys: `[[null, "person:carol", ["person:carol"], [], false, []]]`, complete: true},
			"project_access_changes": {keys: `[[null]]`},
		}
		var missing catalogRows
		var lost, unkeyed []string
		for _, source := range sources {
			lost = append(lost, takeAway(source)...)
		}
		if statement := catalog.unkey[name]; statement != "" {
			unkeyed = append(unkeyed, statement)
		}
		saveSources := func(tx pgx.Tx) error {
			for _, source := range sources {
				if err := saveKept(t.Context(), tx, source); err != nil {
					return err
				}
			}
			return nil
		}
		requireClosed := func(way string, tx pgx.Tx) {
			t.Helper()
			rows := catalog.read(t, tx, name)
			if want, independent := own[name]; independent {
				if rows != want {
					t.Errorf("%s of %s without its sources %v gives %+v, want %+v", way, name, sources, rows, want)
				}
			} else if !rows.complete || !rows.closed && rows.keys != before.keys {
				t.Errorf("%s of %s without its sources %v gives complete=%t closed=%t %s, want it complete and closed, or as it was: %s",
					way, name, sources, rows.complete, rows.closed, rows.keys, before.keys)
			}
			missing = rows
			if rows.closed {
				closed[way]++
			}
		}
		requireAsBefore := func(way string, q Queryer) {
			t.Helper()
			rows := catalog.read(t, q, name)
			want := before
			if !afterInsert {
				want = missing
				if rows.closed {
					kept = append(kept, name)
				}
			}
			if rows != want {
				t.Errorf("%s of %s once its sources %v are saved gives %+v, want %+v", way, name, sources, rows, want)
			}
		}

		if err := rolledBack(t, catalog.database.Pool, func(tx pgx.Tx) error {
			if err := inReplicaRole(t.Context(), tx, slices.Concat(unkeyed, lost)...); err != nil {
				return err
			}
			if err := fillAlone(t.Context(), tx, name); err != nil {
				return unlessForeignKeyHolds(err)
			}
			requireClosed("the fill", tx)
			if err := saveSources(tx); err != nil {
				return err
			}
			requireAsBefore("the fill", tx)
			return nil
		}); err != nil {
			t.Errorf("fill %s without its sources: %v", name, err)
		}

		held := false
		if err := rolledBack(t, catalog.database.Pool, func(tx pgx.Tx) error {
			if err := inReplicaRole(t.Context(), tx, slices.Concat(unkeyed, lost, takeAway(name))...); err != nil {
				return err
			}
			if err := saveKept(t.Context(), tx, name); err != nil {
				held = unlessForeignKeyHolds(err) == nil
				return unlessForeignKeyHolds(err)
			}
			requireClosed("a save", tx)
			if err := saveSources(tx); err != nil {
				return err
			}
			requireAsBefore("a save in one transaction with its sources", tx)
			return nil
		}); err != nil {
			t.Errorf("save %s without its sources: %v", name, err)
		}
		if held {
			continue
		}

		for _, step := range []func(tx pgx.Tx) error{
			func(tx pgx.Tx) error {
				return inReplicaRole(t.Context(), tx, slices.Concat(unkeyed, lost, takeAway(name))...)
			},
			func(tx pgx.Tx) error { return saveKept(t.Context(), tx, name) },
			func(tx pgx.Tx) error {
				requireClosed("a save that committed", tx)
				return saveSources(tx)
			},
		} {
			if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, step); err != nil {
				t.Fatalf("save %s and its sources in transactions of their own: %v", name, err)
			}
		}
		requireAsBefore("a save before its sources", catalog.database.Pool)
	}
	slices.Sort(kept)
	t.Logf("closed without their sources: %v of %d tables; still closed until another write: %v", closed, len(catalog.tables), slices.Compact(kept))
	if len(kept) == 0 {
		t.Error("no required source leaves its row closed until another write")
	}
	if closed["the fill"] == 0 || closed["a save"] == 0 {
		t.Errorf("no table has a row that is closed by the fill and one that is closed by a save: %v", closed)
	}
}

// TestTheKeyFillEndsBesideAVectorOfAKindThatNobodyWrites: a database can hold vectors of the kinds "document" and
// "comment", which earlier builds wrote for a whole text. No rule places them, although their items are there, so they
// are closed and finished, and the fill beside them ends.
func TestTheKeyFillEndsBesideAVectorOfAKindThatNobodyWrites(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const document, comment = "9f000000-0000-4000-8000-0000000000d1", "9f000000-0000-4000-8000-0000000000c1"
	plant(t, database, "artifacts", map[string]any{"id": document, "issue_key": "KEYCASE-1", "project_key": "SEEDA", "slug": "spec", "name": "spec.md", "kind": "doc", "ref_key": "KEYCASE-1/spec"})
	plant(t, database, "comments", map[string]any{"id": comment, "issue_key": "KEYCASE-1", "body": "a comment"})
	for kind, id := range map[string]string{"document": document, "comment": comment} {
		plant(t, database, "embeddings", map[string]any{"kind": kind, "id": id, "text_snapshot": "words", "content_hash": "hash"})
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select string_agg(kind || ' ' || coalesce(subject_project, '-') || ' ' || target_project_keys::text, ', ' order by kind) from embeddings where kind in ('document', 'comment')`,
		"comment - {!}, document - {!}")
	contentWant(t, database, `select bool_and((`+rowSecurityMetadataOf(t, "embeddings").Complete+`) is true)::text from embeddings t`, "true")
	requireRowSecurityExpectedKeys(t, database, []string{"embeddings"})
	contentWant(t, database, `select unsourced::text from key_fills where table_name = 'embeddings' and done_at is not null`, "2")
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Errorf("KeyFillsDone answers %t (%v) beside vectors of old kinds, want true", done, err)
	}
}

// TestTheKeyFillCountsTheRowsWithoutTheirSourceAndNoneThatTookTheirMark: a delivery takes the mark of its message, whose
// question is not there, and one missing question is one row to look at.
func TestTheKeyFillCountsTheRowsWithoutTheirSourceAndNoneThatTookTheirMark(t *testing.T) {
	t.Parallel()
	database, classes := openLateLinkStore(t)
	changeRow(t, database, `insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('list', 'standing', 'list', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
	keyRows(t, database, classes, "graph_nodes", "priority_nodes")
	const reviewed = "6e000000-0000-4000-8000-00000000000e"
	want := map[string]int64{"messages": 1, "message_deliveries": 0}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		for table, lost := range lostSources {
			for _, source := range lost.sources {
				if _, err := tx.Exec(t.Context(), lost.insert, source.fromKind, source.fromID, source.toKind, source.toID); err != nil {
					return fmt.Errorf("store a row of %s from %s: %w", table, source.fromID, err)
				}
				if source.marker != "" {
					want[table]++
				}
			}
		}
		if _, err := tx.Exec(t.Context(), `insert into messages (id, issue_key, author, body)
			values ($1, 'OPEN-1', '{"kind":"system","id":"dispatch-reviewer"}', 'Write question `+lostItem+` again, so that a reader understands it.')`, reviewed); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'ses-reader', 'sent')`, reviewed)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var fills []keyFill
	for _, fill := range classes.keyFills() {
		if _, counted := want[fill.table]; counted {
			fills = append(fills, fill)
		}
	}
	if err := database.fillKeys(t.Context(), discardLog, classes, fills); err != nil {
		t.Fatal(err)
	}
	var named []string
	for _, table := range slices.Sorted(maps.Keys(want)) {
		var counted int64
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(unsourced, 0) from key_fills where table_name = $1 and done_at is not null`, table).Scan(&counted); err != nil {
			t.Fatalf("read the count of %s: %v", table, err)
		}
		if counted != want[table] {
			t.Errorf("the fill counts %d rows of %s without their source, want %d", counted, table, want[table])
		}
		if want[table] != 0 {
			named = append(named, fmt.Sprintf("%d rows of %s", want[table], table))
		}
	}
	if counted, err := database.UnsourcedRows(t.Context()); err != nil || !slices.Equal(counted, named) {
		t.Errorf("the fill names %q (%v), want %q", counted, err, named)
	}
	var took bool
	if err := database.Pool.QueryRow(t.Context(), `select $2 = any(target_project_keys) from message_deliveries where message_id = $1`, reviewed, NobodyTarget).Scan(&took); err != nil || !took {
		t.Errorf("the delivery took the mark of its message: %t (%v), want true, or the count of 0 says nothing", took, err)
	}
}

type fillWaitProbe struct {
	clock.Clock
	mu           sync.Mutex
	polls, other int
	poll, wait   time.Duration
}

func (probe *fillWaitProbe) Sleep(ctx context.Context, duration time.Duration) error {
	began := time.Now()
	err := probe.Clock.Sleep(ctx, duration)
	elapsed := time.Since(began)
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if duration == keyFillXidPoll {
		probe.polls++
		probe.poll += elapsed
	} else {
		probe.other++
		probe.wait += elapsed
	}
	return err
}

func recordFillWaits(t *testing.T, database *Store) func() {
	t.Helper()
	previous := database.locking.Clock
	probe := &fillWaitProbe{Clock: database.clk()}
	database.locking.Clock = probe
	began := time.Now()
	return func() {
		database.locking.Clock = previous
		probe.mu.Lock()
		defer probe.mu.Unlock()
		t.Logf("FILL_WAITS wall=%s xid_polls=%d xid_wait=%s other_waits=%d other_time=%s",
			time.Since(began), probe.polls, probe.poll, probe.other, probe.wait)
	}
}
