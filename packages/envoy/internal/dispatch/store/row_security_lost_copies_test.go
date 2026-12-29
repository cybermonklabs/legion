package store

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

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

func itemOfKind(kind, id string) string {
	if post, _, window := strings.Cut(kind, "_"); window && post != "document" {
		return post + "/" + id
	}
	return id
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
