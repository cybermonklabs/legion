package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

var itemClaimTablesOfTheCatalog = []string{"delivery_pull_requests", "pull_request_heads", "pull_request_items"}

type oldCatalog struct {
	database *Store
	tables   []string
	unkey    map[string]string
}

func openOldCatalog(t *testing.T) oldCatalog {
	t.Helper()
	catalog := oldCatalog{database: openTestStore(t), unkey: map[string]string{}}
	seedContentProjects(t, catalog.database)
	stamped := stampedTables()
	seedContentCatalog(t, catalog.database, stamped)
	changeRow(t, catalog.database, `update request_key_steps set entry = '{"key":"KEYCASE-1"}'`)
	changeRow(t, catalog.database, `update delivery_intents set post_kind = 'comment', post_id = (select id from comments order by id limit 1)`)
	changeRow(t, catalog.database, `update word_questions set person = 'carol'`)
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
	return catalog
}

func itemClaimsRead(read bool) string {
	var updates strings.Builder
	for _, table := range itemClaimTablesOfTheCatalog {
		fmt.Fprintf(&updates, `update public.%s set item_claim_issue_keys = '{}', item_own_claimed = false, item_claims_unread = %t, item_words_unread = %[2]t; `, table, !read)
	}
	return updates.String()
}

func (c oldCatalog) sources(name string) []string {
	var sources []string
	for _, table := range c.tables {
		if table != name && table != "projects" && slices.ContainsFunc(RowSecurityClasses[name].edges(), func(edge RowSecurityParent) bool { return edge.Table == table }) {
			sources = append(sources, table)
		}
	}
	return sources
}

func (c oldCatalog) names(t *testing.T, name string, edge RowSecurityParent) (found bool) {
	t.Helper()
	if err := c.database.Pool.QueryRow(t.Context(), `select exists (select from public.`+name+` t, public.`+edge.Table+` p where `+edge.On+`)`).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

type catalogRows struct {
	keys             string
	complete, closed bool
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

func inReplicaRole(ctx context.Context, tx pgx.Tx, statements ...string) error {
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	_, err := tx.Exec(ctx, `set local session_replication_role = origin`)
	return err
}

func takeAway(name string) []string {
	return []string{`create table kept.` + name + ` as select * from public.` + name, `delete from public.` + name}
}

func saveKept(ctx context.Context, tx pgx.Tx, name string) error {
	var columns string
	if err := tx.QueryRow(ctx, `select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = ''`, name).Scan(&columns); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into public.`+name+` (`+columns+`) overriding system value select `+columns+` from kept.`+name); err != nil {
		return fmt.Errorf("save the rows of %s: %w", name, err)
	}
	_, err := tx.Exec(ctx, `drop table kept.`+name)
	return err
}

func fillAlone(ctx context.Context, tx pgx.Tx, name string) error {
	statement, err := RowSecurityClasses.fillStatement(name)
	if err != nil {
		return err
	}
	var changed int64
	return tx.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)").Scan(&changed)
}

func rolledBack(t *testing.T, on txBeginner, step func(tx pgx.Tx) error) error {
	t.Helper()
	tx, err := on.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	return step(tx)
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

// TestTheKeyFillEndsBesideAnAnswerWhoseAgentIsNotNamed: the answer of the command bar about an issue that an agent holds
// waits for good where no source names that agent. The fill ends all the same, leaves the answer without second projects
// and counts it in each table that waits. In the control nobody holds the issue, and the same rows are complete and not
// counted, although going_requests is filled before the sources for which its row waits. A second walk is tried on its own
// first, because a fill that finds a row to fill in each walk never ends.
func TestTheKeyFillEndsBesideAnAnswerWhoseAgentIsNotNamed(t *testing.T) {
	t.Parallel()
	const request = "9e000000-0000-4000-8000-000000000001"
	tables := map[string]string{"going_events": "request_id", "going_request_sources": "request_id", "going_requests": "id"}
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "an agent holds the issue", false: "control: nobody holds the issue"}[held], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			plant(t, database, "projects", map[string]any{"key": "HOME"})
			issue := map[string]any{"key": "HOME-1", "project_key": "HOME", "number": 1}
			if held {
				issue["claimed_by"], issue["claimed_at"] = map[string]any{"kind": "session", "id": "holder"}, "2001-01-01T00:00:00Z"
			}
			plant(t, database, "issues", issue)
			plant(t, database, "going_requests", map[string]any{"id": request, "author": map[string]any{"kind": "user", "id": "carol"}, "project": "HOME", "words": "who holds it?"})
			plant(t, database, "going_request_sources", map[string]any{"request_id": request, "kind": "issue", "item_id": "HOME-1"})
			plant(t, database, "going_events", map[string]any{"request_id": request, "sequence": 1, "name": "text", "data": map[string]any{"text": "the holder"}})

			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"going_requests", "going_request_sources"} {
				if err := fillAlone(t.Context(), tx, table); err != nil {
					t.Fatalf("walk %s: %v", table, err)
				}
			}
			again, err := RowSecurityClasses.fillStatement("going_request_sources")
			if err != nil {
				t.Fatal(err)
			}
			var differ int64
			if err := tx.QueryRow(t.Context(), again, "(0,0)", "(4294967295,0)").Scan(&differ); err != nil || differ != 0 {
				t.Fatalf("a second walk of going_request_sources finds %d rows to fill (%v), want none", differ, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}

			if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatalf("fill the keys beside an answer that waits: %v", err)
			}
			if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Errorf("KeyFillsDone answers %t (%v), want true", done, err)
			}
			var want []string
			for _, table := range slices.Sorted(maps.Keys(tables)) {
				var home string
				var targets []string
				if err := database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys from `+table+` where `+tables[table]+` = $1`, request).Scan(&home, &targets); err != nil {
					t.Fatal(err)
				}
				if home != "HOME" || held != (targets == nil) || !held && !slices.Equal(targets, []string{"HOME"}) {
					t.Errorf("%s belongs to %q and to %v too, want HOME, and as second project nothing yet: %t", table, home, targets, held)
				}
				if held {
					want = append(want, "1 rows of "+table)
				}
			}
			counted, err := database.UnsourcedRows(t.Context())
			if slices.Sort(counted); err != nil || !slices.Equal(counted, want) {
				t.Errorf("the fill counts %q without their source (%v), want %q", counted, err, want)
			}
		})
	}
}

// TestATableWhoseSourceIsFilledLaterIsCountedAfterIt holds the list of the tables whose rows without a source are counted at
// the end of another table's step. That count reads its table whole in one statement, so look at the size of a new one.
func TestATableWhoseSourceIsFilledLaterIsCountedAfterIt(t *testing.T) {
	t.Parallel()
	fills := rowSecurityKeyFills()
	place, later := map[string]int{}, map[string]string{}
	for index, fill := range fills {
		place[fill.table] = index
	}
	for index, fill := range fills {
		for _, table := range fill.counts {
			later[table] = fill.table
			if own := fills[place[table]]; own.unsourced != "" || place[table] >= index {
				t.Errorf("%s is counted by the step of %s and by its own", table, fill.table)
			}
		}
	}
	if want := map[string]string{
		"artifacts": "artifact_versions", "going_requests": "going_request_sources",
		"outbox_role_copy_expiries": "events", "project_access_changes": "events", "word_questions": "events",
	}; !maps.Equal(later, want) {
		t.Errorf("the tables that a later step counts are %v, want %v", later, want)
	}
	if place["going_events"] < place["going_request_sources"] {
		t.Error("going_events is filled before going_request_sources, for which its rows wait")
	}
}

func unlessForeignKeyHolds(err error) error {
	if refusal := ReadSQLState(err); refusal.Is(pgerrcode.ForeignKeyViolation) && refusal.PgError().ConstraintName != "" {
		return nil
	}
	return err
}

// TestARowWithoutItsSourceIsClosedUntilTheSourceComes loses each table's sources in turn. Required sources close the row;
// a row with an independent home keeps that home. A source's insert reaches only its Late and Changes dependencies, and of
// a table with rows of several kinds those whose own kind is Late. A link or a tuple without its source is closed to each
// reader who does not see every project, and keeps that mark until its next write
// (TestAMarkedRowTakesItsSourcesKeysOnceTheSourceIsThere). A logged change of a run is written by a trigger of that run, so
// it has no mark of its own: without the run it still asks for the source rule.
func TestARowWithoutItsSourceIsClosedUntilTheSourceComes(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	changeRow(t, catalog.database, `create schema kept`)
	changeRow(t, catalog.database, `alter table delivery_runs disable trigger delivery_runs_changed`)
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
		if _, marked := lostSources[name]; marked {
			afterInsert = false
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
			} else if name == "delivery_changes" {
				var asks bool
				if err := tx.QueryRow(t.Context(), `select coalesce(bool_and(source_rule_required), false) from public.delivery_changes`).Scan(&asks); err != nil {
					t.Fatal(err)
				}
				if !rows.complete || !asks {
					t.Errorf("%s of %s without its sources %v gives complete=%t %s, want each row complete under the source rule",
						way, name, sources, rows.complete, rows.keys)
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

// UnsourcedRows names each table in which the ended key fill counted rows whose source is not there, with their number.
func (s *Store) UnsourcedRows(ctx context.Context) (counted []string, err error) {
	if err := s.Pool.QueryRow(ctx, `select array(select unsourced || ' rows of ' || table_name from public.key_fills
		where unsourced > 0 and done_at is not null order by table_name)`).Scan(&counted); err != nil {
		return nil, fmt.Errorf("read which rows the key fill left without their source: %w", err)
	}
	return counted, nil
}
