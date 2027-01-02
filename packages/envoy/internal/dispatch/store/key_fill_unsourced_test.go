//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var itemClaimTablesOfTheCatalog = []string{"pull_request_heads", "pull_request_items"}

func openOldCatalog(t *testing.T) oldCatalog {
	t.Helper()
	catalog := oldCatalog{database: openTestStore(t), unkey: map[string]string{}}
	seedContentProjects(t, catalog.database)
	stamped := stampedTables()
	seedContentCatalog(t, catalog.database, stamped)
	changeRow(t, catalog.database, `update request_key_steps set entry = '{"key":"KEYCASE-1"}'`)
	changeRow(t, catalog.database, `update delivery_intents set post_kind = 'comment', post_id = (select id from comments order by id limit 1)`)
	changeRow(t, catalog.database, `update word_questions set person = 'carol'`)
	changeRow(t, catalog.database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'comment', id::text, 'comment', 'project', 'live', created_at, author, 0 from comments`)
	changeRow(t, catalog.database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select distinct on (from_kind, from_id) from_kind, from_id, from_kind, 'project', 'live', at, who, 0
		from (select from_kind, from_id, at, who from priority_tuples union all select from_kind, from_id, at, who from workflow_tuples) copied
		where from_kind <> 'issue' on conflict (kind, id) do nothing`)
	storedByAnEarlierRelease(t, catalog.database, itemClaimsRead(true))
	if err := catalog.database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	for _, fill := range rowSecurityKeyFills() {
		if !slices.Contains(stamped, fill.table) || slices.Contains(catalog.tables, fill.table) || RowSecurityClasses[fill.table].Class == RowSecurityServer {
			continue
		}
		catalog.tables = append(catalog.tables, fill.table)
		_, stripped := rowSecurityStoredProtection(t, catalog.database, fill.table)
		if len(stripped) != 0 {
			catalog.unkey[fill.table] = `update public.` + fill.table + ` set ` + strings.Join(stripped, ` = null, `) + ` = null`
		}
		if guard := keyFillFixtureOf(keyFill{table: fill.table, progress: fill.table, over: fill.table}, 1).guard; guard != "" {
			changeRow(t, catalog.database, `alter table public.`+fill.table+` disable trigger `+guard)
		}
	}
	// A question and its node refuse a write of the one while the other is missing.
	changeRow(t, catalog.database, `alter table going_requests disable trigger item_guard_insert, disable trigger item_guard_update`)
	changeRow(t, catalog.database, `alter table going_runs disable trigger item_guard_insert, disable trigger item_guard_update`)
	changeRow(t, catalog.database, `alter table graph_nodes disable trigger interaction_guard_update, disable trigger interaction_guard_delete`)
	changeRow(t, catalog.database, `alter table graph_tuples disable trigger interaction_guard_insert, disable trigger interaction_guard_update, disable trigger interaction_guard_delete`)
	return catalog
}

func itemClaimsRead(read bool) string {
	var updates strings.Builder
	for _, table := range itemClaimTablesOfTheCatalog {
		fmt.Fprintf(&updates, `update public.%s set item_claim_issue_keys = '{}', item_own_claimed = false, item_claims_unread = %t, item_words_unread = %[2]t; `, table, !read)
	}
	return updates.String()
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
	if err := q.QueryRow(t.Context(), `select coalesce(jsonb_agg(keys order by (to_jsonb(t) - $1::text[])::text, keys)::text, ''),
		coalesce(bool_and((`+metadata.Complete+`) is true), false), coalesce(bool_or(keys::text like '%"`+NobodyTarget+`"%'), false)
		from public.`+name+` t, lateral jsonb_build_array(`+strings.Join(columns, ", ")+`) keys`, RowSecurityClasses.protectionColumns(name)).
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
// then fills or saves the rows of one table before their sources have a key. The pull request of the catalog has its claims
// read. While they are unread its rows ask for every project, and the fill counts them.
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
	catalog := openOldCatalog(t)
	if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, append(catalog.takeEveryKey(), `delete from public.key_fills`)...)
	}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityExpectedKeys(t, catalog.database, catalog.tables)
	for _, name := range catalog.tables {
		if rows := catalog.read(t, catalog.database.Pool, name); rows.closed || !rows.complete {
			t.Errorf("after the whole fill the rows of %s are closed=%t and complete=%t, want them open and complete: %s", name, rows.closed, rows.complete, rows.keys)
		}
	}
	if counted, err := catalog.database.UnsourcedRows(t.Context()); err != nil || len(counted) != 0 {
		t.Errorf("the fill counts %q without their source (%v), want none", counted, err)
	}

	unread := itemClaimsRead(false) + `delete from public.key_fills; `
	var want []string
	for _, table := range itemClaimTablesOfTheCatalog {
		unread += catalog.unkey[table] + `; `
		want = append(want, "1 rows of "+table)
	}
	storedByAnEarlierRelease(t, catalog.database, unread)
	if err := catalog.database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	if counted, err := catalog.database.UnsourcedRows(t.Context()); err != nil || !slices.Equal(counted, want) {
		t.Errorf("with a pull request whose claims are unread the fill counts %q without their source (%v), want %q", counted, err, want)
	}
}

// TestARowWithoutItsSourceIsClosedUntilTheSourceComes loses each table's sources in turn. Required sources close the row;
// a row with an independent home keeps that home. A source's insert reaches only its Late and Changes dependencies, and of
// a table with rows of several kinds those whose own kind is Late. A link or a tuple without its source is closed to each
// reader who does not see every project, and keeps that mark until its next write
// (TestAMarkedRowTakesItsSourcesKeysOnceTheSourceIsThere).
func TestARowWithoutItsSourceIsClosedUntilTheSourceComes(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	changeRow(t, catalog.database, messageBridgeOffForTest)
	changeRow(t, catalog.database, `create schema kept`)
	isClosed := func(rows catalogRows) bool {
		return rows.closed || strings.Contains(rows.keys, `"`+EveryProjectTarget+`"`)
	}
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
		_, marked := lostSources[name]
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
			} else if !rows.complete || !isClosed(rows) && rows.keys != before.keys {
				t.Errorf("%s of %s without its sources %v gives complete=%t closed=%t %s, want it complete and closed, or as it was: %s",
					way, name, sources, rows.complete, isClosed(rows), rows.keys, before.keys)
			}
			missing = rows
			if isClosed(rows) {
				closed[way]++
			}
		}
		requireAsBefore := func(way string, q Queryer) {
			t.Helper()
			rows := catalog.read(t, q, name)
			if marked {
				if !rows.complete || !isClosed(rows) {
					t.Errorf("%s of %s once its sources %v are saved gives complete=%t %s, want a row that stays closed until another write", way, name, sources, rows.complete, rows.keys)
				}
				kept = append(kept, name)
				return
			}
			want := before
			if !afterInsert {
				want = missing
				if isClosed(rows) {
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

// TestTheKeyFillCountsTheRowsWithoutTheirSourceAndNoneThatTookTheirMark: a delivery takes the mark of its post, whose
// question is not there, and one missing question is one row to look at.
func TestTheKeyFillCountsTheRowsWithoutTheirSourceAndNoneThatTookTheirMark(t *testing.T) {
	t.Parallel()
	database, classes := openLateLinkStore(t)
	changeRow(t, database, `insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('invented_list', 'standing', 'invented_list', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
	keyRows(t, database, classes, "graph_nodes", "priority_nodes")
	const reviewed = "6e000000-0000-4000-8000-00000000000e"
	want := map[string]int64{"comments": 1, "comment_deliveries": 0}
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
		if _, err := tx.Exec(t.Context(), `insert into comments (id, direct_session_id, author, body)
			values ($1, 'ses-reader', '{"kind":"system","id":"dispatch-reviewer"}', 'Write question `+lostItem+` again, so that a reader understands it.')`, reviewed); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ($1, 'session:ses-reader', 1, 'btw', 'ses-reader', 'sent')`, reviewed)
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
	if err := database.Pool.QueryRow(t.Context(), `select $2 = any(target_project_keys) from comment_deliveries where comment_id = $1`, reviewed, NobodyTarget).Scan(&took); err != nil || !took {
		t.Errorf("the delivery took the mark of its post: %t (%v), want true, or the count of 0 says nothing", took, err)
	}
}
