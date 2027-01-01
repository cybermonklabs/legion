//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type itemCopy struct {
	standing string
	item     string
	insert   string
}

var itemCopies = map[string]itemCopy{
	"embedding_window_states": {standing: "message_block", item: "owner_key",
		insert: `insert into embedding_window_states (kind, owner_key, block_state) values ($1, $2, 'a state')`},
	"embeddings": {standing: "message_block", item: "split_part(id, '#', 1)",
		insert: `insert into embeddings (kind, id, text_snapshot, content_hash) values ($1, $2::text || '#w1', 'a word', 'hash')`},
	"search_text_versions": {standing: "message", item: "id",
		insert: `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ($1, $2::text, coalesce((select i.project_key from messages m join issues i on i.key = m.issue_key where m.id::text = $2::text), ''),
				1, 1, now(), 'a word', 'event', to_tsvector('english', 'a word'))`},
}

// markedElsewhere names the test of the marked rows of a table that itemCopies cannot fill by kind.
var markedElsewhere = map[string]string{
	"delivery_pull_requests": "TestItemClaimsReachEveryRowOfAPullRequestAndOutliveItsHead",
	"going_request_sources":  "TestAnAnswerAboutAHeldIssueIsClosedWithoutItsAgent",
	"issue_facts":            "TestContentOptionalIssueParentsMayBeAbsent",
	"issue_filings":          "TestContentOptionalIssueParentsMayBeAbsent",
	"pull_request_heads":     "TestItemClaimsReachEveryRowOfAPullRequestAndOutliveItsHead",
	"pull_request_items":     "TestItemClaimsReachEveryRowOfAPullRequestAndOutliveItsHead",
	"word_questions":         "TestAWordQuestionWithoutItsSourceIsReadByNobody",
}

func itemOfKind(kind, id string) string {
	if post, _, window := strings.Cut(kind, "_"); window && post != "document" {
		return post + "/" + id
	}
	return id
}

// TestACopyWhoseItemNobodyFindsIsReadByNobody stores copies of items that do not exist in each table of itemCopies, one of
// each kind that the table takes: first without keys, as from before the release, and once the key fill has ended with those
// of the table's own trigger. While everything is public they are read like any other row. Beside a private project no
// reader reads one, not even with the marker of a reader who sees every project, and each reader still reads the copy whose
// message stands. The control gives the copies that marker.
func TestACopyWhoseItemNobodyFindsIsReadByNobody(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const message = "7a000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`, message)
	for name, entry := range RowSecurityClasses {
		_, copies := itemCopies[name]
		_, links := lostSources[name]
		// A member who sees every project reads a row of events with the marker, which has a test of its own.
		if len(entry.ownMarkers()) != 0 && !entry.EveryProjectReader && !copies && !links && markedElsewhere[name] == "" {
			t.Errorf("the registry marks rows of %s, and neither itemCopies, lostSources nor markedElsewhere has it", name)
		}
	}
	tables := slices.Sorted(maps.Keys(itemCopies))
	kinds := kindsOfTables(t, database, tables)
	stored := map[string][]string{}
	storeLost := func(place int, keyed bool) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if !keyed {
				if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
					return err
				}
			}
			for _, table := range tables {
				for _, kind := range kinds[table] {
					item := itemOfKind(kind, fmt.Sprintf("7a000000-0000-4000-8000-0000000000f%d", place))
					if kind == "issue" {
						item = fmt.Sprintf("KEYCASE-40%d", place)
					}
					if _, err := tx.Exec(t.Context(), itemCopies[table].insert, kind, item); err != nil {
						return fmt.Errorf("store a copy of a missing %s in %s: %w", kind, table, err)
					}
					stored[table] = append(stored[table], kind+" "+item)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	storeLost(1, false)
	for _, table := range tables {
		var keyed int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from `+table+` where kind || ' ' || `+itemCopies[table].item+` = any($1)
			and `+RowSecurityClasses[table].TargetColumn()+` is not null`, stored[table]).Scan(&keyed); err != nil || keyed != 0 {
			t.Fatalf("%d copies in %s have keys before the fill (%v), want none", keyed, table, err)
		}
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	storeLost(2, true)
	standing := map[string]string{}
	for _, table := range tables {
		kind := itemCopies[table].standing
		item := itemOfKind(kind, message)
		changeRow(t, database, itemCopies[table].insert, kind, item)
		standing[table] = kind + " " + item
		stored[table] = append(stored[table], standing[table])
		slices.Sort(stored[table])
	}

	read := func(viewer Viewer, marker, table string) (held []string) {
		t.Helper()
		readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
			if marker != "" {
				if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', current_setting('dispatch.viewer_sees') || ',' || $1, true)`, marker); err != nil {
					t.Fatal(err)
				}
			}
			label := `kind || ' ' || ` + itemCopies[table].item
			rows, err := tx.Query(t.Context(), `select `+label+` from `+table+` where `+label+` = any($1)`, stored[table])
			if err != nil {
				t.Fatal(err)
			}
			if held, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				t.Fatalf("read %s: %v", table, err)
			}
		})
		slices.Sort(held)
		return held
	}
	everybody := Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}, Open: true}
	for _, table := range tables {
		if held := read(everybody, "", table); !slices.Equal(held, stored[table]) {
			t.Errorf("while everything is public a full member reads %q in %s, want %q", held, table, stored[table])
		}
	}
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'SEEDB'`)
	for reader, viewer := range map[string]struct {
		Viewer
		marker string
	}{
		"a full member who sees every project": {everybody, ""},
		"a reader with the marker of a link":   {everybody, EveryProjectTarget},
		"a full member outside":                {Viewer{Person: "dave", Sees: []string{"SEEDA"}, Open: true}, ""},
		"a limited member":                     {Viewer{Person: "erin", Sees: []string{"SEEDA"}}, ""},
		"a session of the public project":      {Viewer{Session: "a-session", HeldTo: "SEEDA", Sees: []string{"SEEDA"}}, ""},
	} {
		for _, table := range tables {
			if held := read(viewer.Viewer, viewer.marker, table); !slices.Equal(held, []string{standing[table]}) {
				t.Errorf("beside a private project %s reads %q in %s, want %q alone", reader, held, table, standing[table])
			}
		}
	}
	requireRowSecurityExpectedKeys(t, database, tables)
	for _, table := range tables {
		storeInOrder(t, database, 2, storedStatement{`set local session_replication_role = replica`, nil},
			storedStatement{`update ` + table + ` set target_project_keys = array[$1::text] where $2 = any(target_project_keys)`, []any{EveryProjectTarget, NobodyTarget}})
		if held := read(everybody, EveryProjectTarget, table); !slices.Equal(held, stored[table]) {
			t.Errorf("control: with the marker of a link the reader reads %q in %s, want %q", held, table, stored[table])
		}
	}
}

// TestAWordQuestionWithoutItsSourceIsReadByNobody: a question about a word can outlive the event whose words it holds. It
// stays readable while everything is public.
func TestAWordQuestionWithoutItsSourceIsReadByNobody(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into word_questions (source, text_key, event_id, written_at, day) values ('event', 'event:900000001', 900000001, now(), current_date)`)
	require := func(when string, viewer Viewer, want int) {
		t.Helper()
		readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
			var rows int
			if err := tx.QueryRow(t.Context(), `select count(*) from word_questions`).Scan(&rows); err != nil || rows != want {
				t.Errorf("%s %+v reads %d questions (%v), want %d", when, viewer, rows, err, want)
			}
		})
	}
	everybody := Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}, Open: true}
	require("while everything is public", everybody, 1)
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'SEEDB'`)
	require("beside a private project", everybody, 0)
	require("beside a private project", Viewer{Person: "erin", Sees: []string{"SEEDA"}}, 0)
}

func kindsOfTables(t *testing.T, database *Store, tables []string) map[string][]string {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	schema, err := seedTables(t.Context(), conn.Conn())
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string][]string{}
	for _, table := range tables {
		for _, column := range schema[table].columns {
			if column.name == "kind" {
				kinds[table] = column.listed
			}
		}
		if len(kinds[table]) == 0 {
			t.Fatalf("no check of %s lists the kinds that it takes", table)
		}
	}
	return kinds
}

// TestAForeignKeyHoldsTheItemOfEachEntryThatSaysSo: an entry that gives heldByForeignKey as its reason lets a row whose item
// is not found fall to an owner. So the schema must have that key, checked for every stored row.
func TestAForeignKeyHoldsTheItemOfEachEntryThatSaysSo(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	named := regexp.MustCompile(`^p\.(?:id|key) = t\.(\w+)`)
	checked := 0
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if RowSecurityClasses[name].Unfound != heldByForeignKey {
			continue
		}
		for _, parent := range RowSecurityClasses[name].Parents {
			if !slices.Contains(itemTables, parent.Table) {
				continue
			}
			column := named.FindStringSubmatch(parent.On)
			if column == nil {
				t.Errorf("%s finds its row of %s by %q, which names no column that a foreign key could hold", name, parent.Table, parent.On)
				continue
			}
			var held bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (
				select from pg_constraint c join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
				where c.contype = 'f' and c.convalidated and cardinality(c.conkey) = 1 and a.attname = $3
					and c.conrelid = ('public.' || $1)::regclass and c.confrelid = ('public.' || $2)::regclass)`,
				name, parent.Table, column[1]).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if !held {
				t.Errorf("%s says that a foreign key holds its item, and none holds %s to %s", name, column[1], parent.Table)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Error("no entry gives heldByForeignKey as its reason, so nothing was checked")
	}
}

// TestAWindowThatLostItsItemIsHiddenOnceAnythingIsPrivate: a window copies the words of its item. Where no item has the
// id that it names, nobody can say whose words they are.
func TestAWindowThatLostItsItemIsHiddenOnceAnythingIsPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const message = "7a000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`, message)
	for _, id := range []string{"message/" + message + "#w1", message + "#w1", "message/7a000000-0000-4000-8000-00000000000f#w1"} {
		changeRow(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('message_block', $1, 'a word', 'hash')`, id)
	}
	everybody := Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}, Open: true}
	read := func() (held int) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, everybody); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `select count(*) from embeddings where kind = 'message_block'`).Scan(&held)
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if held := read(); held != 3 {
		t.Errorf("while everything is public a full member reads %d windows, want all 3", held)
	}
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'SEEDB'`)
	if held := read(); held != 1 {
		t.Errorf("beside a private project a full member of every project reads %d windows, want the one whose message stands", held)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"embeddings"})
}
