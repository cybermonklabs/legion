package refs

import (
	"context"
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// enqueueEachWindow is the window write of 20b6bc97, unchanged at 93e7d50d: the function for one
// window that migration 20261202065246 created there, byte for byte, which that build's
// windowsStatement called once for each kept window of an owner. embedding_windows_enqueue
// replaced it with one call for an owner's windows, and it is the oracle that call is held to.
// A test creates it in its own database under a name of its own (createEachWindowFunction). The
// file must never be edited to follow a schema change: a copy edited to fit answers for nothing
// that was ever served.
//
//go:embed testdata/enqueue_each_window.sql
var enqueueEachWindow string

var (
	// eachWindowName is the name the oracle's create statement gives it.
	eachWindowName = regexp.MustCompile(`(?m)^create function public\.\w+\(`)
	// eachWindowProbe is each of the oracle's two probes of pg_trigger: one before its lock of
	// issues, and one after it while the kept trigger stands.
	eachWindowProbe = regexp.MustCompile(`exists \(select from pg_catalog\.pg_trigger where tgrelid = 'public\.issues'::pg_catalog\.regclass\s+and tgname = 'issues_embeddings_enqueue'\)`)
)

// createEachWindowFunction creates the oracle in database as public.<name>. probed routes both
// of its probes of pg_trigger through search_upkeep_kept_triggers_stand(), the function the set
// write probes through, and changes nothing else of it.
func createEachWindowFunction(t *testing.T, database *store.Store, name string, probed bool) {
	t.Helper()
	if n := len(eachWindowName.FindAllStringIndex(enqueueEachWindow, -1)); n != 1 {
		t.Fatalf("testdata/enqueue_each_window.sql creates %d functions, want one", n)
	}
	function := eachWindowName.ReplaceAllLiteralString(enqueueEachWindow, "create function public."+name+"(")
	if probed {
		if n := len(eachWindowProbe.FindAllStringIndex(function, -1)); n != 2 {
			t.Fatalf("testdata/enqueue_each_window.sql probes pg_trigger %d times, want its two probes", n)
		}
		function = eachWindowProbe.ReplaceAllLiteralString(function, "public.search_upkeep_kept_triggers_stand()")
	}
	if _, err := database.Pool.Exec(context.Background(), function); err != nil {
		t.Fatalf("create the write of each window as %s: %v", name, err)
	}
}

// writeEachWindow writes owner's windows as 20b6bc97's queueWindows did: the lock of the input
// tables, the slot's own statement, the windows statement, whose select called function once for
// each window where the head's calls embedding_windows_enqueue once, and the delete of the
// dropped queued windows. The rest of the windows statement is the head's, which 20b6bc97 sent
// as it stands.
func writeEachWindow(t *testing.T, tx pgx.Tx, function, owner string, windows []itemblocks.Window) error {
	t.Helper()
	statement, args, ids, err := windowsStatement(DocumentWindowKind, owner, windows, testBlockState)
	if err != nil {
		return err
	}
	const setCall = `select embedding_windows_enqueue($1, $2, $3::jsonb)`
	if n := strings.Count(statement, setCall); n != 1 {
		t.Fatalf("the windows statement holds %d calls %q, want the one the oracle replaces:\n%s", n, setCall, statement)
	}
	statement = strings.Replace(statement, setCall, `select public.`+function+`($1, $2 || '#' || w.suffix, w.text, w.covers)
		from jsonb_to_recordset($3::jsonb) as w (suffix text, text text, covers text[])`, 1)
	return store.RunWrite(context.Background(), tx, func(b *store.WriteBatch) error {
		b.Queue("lock the window input tables", `lock table issues, embeddings in access share mode`)
		b.Queue("lock the window slot", `select public.search_upkeep_touch_slots(array[public.search_upkeep_slot($1, $2)])`, DocumentWindowKind, owner)
		b.Queue("write each window of "+owner, statement, args...)
		b.Queue("delete the dropped queued windows of "+owner, `
			delete from embedding_queue where kind = $1 and split_part(id, '#', 1) = $2 and id <> all($3::text[])
		`, DocumentWindowKind, owner, ids)
		return nil
	})
}

// testBlockState is the block state these tests' window writes stamp: no block index stands
// behind their owners, and nothing they compare reads the stamp.
var testBlockState = blockState{query: `select ''::text as block_state`}

// windowSchemas are the two schemas a window write runs on: the head's with the kept triggers, as
// production runs it until the contract step, and the one kepttriggers/drop.sql leaves.
var windowSchemas = []struct {
	name    string
	dropped bool
}{{"with the kept triggers", false}, {"after the drop script", true}}

// openWindowDatabase is a migrated database of its own for t, on the schema dropped names.
func openWindowDatabase(t *testing.T, dropped bool) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if dropped {
		if _, err := database.Pool.Exec(context.Background(), kepttriggers.DropSQL); err != nil {
			t.Fatalf("apply kepttriggers/drop.sql: %v", err)
		}
	}
	return database
}

// createWindowOwners creates project and one document of it for each of slugs, and answers the
// documents' ids, the owner keys of their windows, in the order of slugs.
func createWindowOwners(t *testing.T, tx pgx.Tx, project string, slugs ...string) []string {
	t.Helper()
	createReferenceProject(t, tx, project)
	owners := make([]string, len(slugs))
	for i, slug := range slugs {
		owners[i], _ = createReferenceArtifact(t, tx, "", project, slug)
	}
	return owners
}

// inTransaction runs write in a transaction of database and commits it.
func inTransaction(t *testing.T, database *store.Store, what string, write func(tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

// textRows is each row query answers, its one text column.
func textRows(t *testing.T, database *store.Store, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("read %s: %v", query, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s: %v", query, err)
	}
	return texts
}

// windowHash is the hash of the text the SQL expression text is, as both window writes take it.
func windowHash(text string) string {
	return `encode(sha256(convert_to(` + text + `, 'UTF8')), 'hex')`
}

// storedVector is a vector of the dimension of embeddings.embedding, read from the column's type.
const storedVector = `(select array_fill(1::real, array[a.atttypmod])::vector
	from pg_attribute a where a.attrelid = 'public.embeddings'::regclass and a.attname = 'embedding')`

// seededSince is the time each fixture row was queued or stored at, so a read tells a row a write
// queued again (now) from one it left.
var seededSince = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// seededWindow is one window of the owner TestTheSetWindowWriteMatchesTheWriteOfEachWindow
// writes, in the state the write finds it in.
type seededWindow struct {
	suffix  string
	queued  string // the text of its queue row; "" for no row
	dead    bool   // whether that row is dead
	stored  string // the text its stored vector is of; "" for no vector
	written string // the text the write gives it; "" for a window the write drops
}

// setWindowFixture is one window in each state a write of its owner can find.
var setWindowFixture = []seededWindow{
	{suffix: "new-a", written: "A new window"},
	{suffix: "new-b", written: "Another new window"},
	{suffix: "queued-same", queued: "Queued and written again", written: "Queued and written again"},
	{suffix: "queued-other", queued: "Queued before the write", written: "Written over the queued text"},
	{suffix: "dead-same", queued: "Dead and written again", dead: true, written: "Dead and written again"},
	{suffix: "stored", stored: "Stored and written again", written: "Stored and written again"},
	{suffix: "stored-stale", stored: "Stored, then written back", queued: "A text written between", written: "Stored, then written back"},
	{suffix: "dropped", stored: "A dropped window", queued: "A dropped window's queued text"},
}

// seedWindow writes w as the owner's window: its queue row, and its row of embeddings as each
// schema holds one. With the kept triggers that row is the old shape, the waiting text where a
// queue row stands, with the vector's hash beside it, and dead where the queue row is; after the
// drop only a stored vector has one.
func seedWindow(t *testing.T, tx pgx.Tx, owner string, dropped bool, w seededWindow) {
	t.Helper()
	id := owner + "#" + w.suffix
	if w.queued != "" {
		execFixture(t, tx, "queue the window "+w.suffix, `
			insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key,
			                             attempt_count, confirmed_failures, next_attempt_at, dead, dead_model, pending_since)
			values ($1, $2, $3::text, `+windowHash("$3::text")+`, array[$4::text], 'SETW',
			        2, 1, $5, $6, case when $6 then 'test-model' end, $5)`,
			DocumentWindowKind, id, w.queued, w.suffix, seededSince, w.dead)
	}
	text := w.stored
	if !dropped && w.queued != "" {
		text = w.queued
	}
	if text == "" {
		return
	}
	columns := `kind, id, text_snapshot, content_hash, covers, project_key, embedded_hash, model, embedding, pending_since`
	values := `$1, $2, $3::text, ` + windowHash("$3::text") + `, array[$4::text], 'SETW',
		case when $5::text <> '' then ` + windowHash("$5::text") + ` end, case when $5::text <> '' then 'test-model' end,
		case when $5::text <> '' then ` + storedVector + ` end, $6`
	args := []any{DocumentWindowKind, id, text, w.suffix, w.stored, seededSince}
	if !dropped {
		columns += `, attempt_count, confirmed_failures, next_attempt_at, dead, dead_model`
		values += `, 2, 1, $6, $7, case when $7 then 'test-model' end`
		args = append(args, w.dead)
	}
	execFixture(t, tx, "store the window "+w.suffix, `insert into embeddings (`+columns+`) values (`+values+`)`, args...)
}

// windowClasses counts the window items of each class as the source holds them, as the
// activation's fill counts them (upkeep's initialCounts): the queue's text and dead where a row
// waits, the stored row's text where none does, and matched where the vector is of that text.
const windowClasses = `
	select kind, case when matched then coalesce(model, '') else '' end as model, matched, dead, count(*) as items
	from (
		select kind,
		       coalesce(e.embedding is not null and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false) as matched,
		       e.model, coalesce(q.dead, false) as dead,
		       coalesce(q.text_snapshot, e.text_snapshot) ~ '[^[:space:]]' as has_text
		from (select kind, id, text_snapshot, content_hash, embedded_hash, embedding, model
		      from embeddings where kind in ` + WindowKinds + `) e
		full join (select kind, id, text_snapshot, content_hash, dead
		           from embedding_queue where kind in ` + WindowKinds + `) q using (kind, id)
	) w
	where has_text group by 1, 2, 3, 4`

// setWindowTemplate makes the database both writes of TestTheSetWindowWriteMatchesTheWriteOfEachWindow
// copy: migrated, on the schema dropped names, with the owner's windows of setWindowFixture, no
// mark, and the head's counts of the windows it holds, as an activation leaves them.
func setWindowTemplate(t *testing.T, dropped bool) func(databaseURL string) error {
	return func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		if err := database.Migrate(ctx); err != nil {
			return err
		}
		if dropped {
			if _, err := database.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
				return fmt.Errorf("apply kepttriggers/drop.sql: %w", err)
			}
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		owner := createWindowOwners(t, tx, "SETW", "set-windows")[0]
		for _, w := range setWindowFixture {
			seedWindow(t, tx, owner, dropped, w)
		}
		execFixture(t, tx, "clear the fixture's marks", `delete from search_upkeep_marks`)
		execFixture(t, tx, "count the fixture's windows", `delete from search_upkeep_counts;
			insert into search_upkeep_counts (kind, model, matched, dead, items) `+windowClasses)
		return tx.Commit(ctx)
	}
}

// The head's window write, one call of embedding_windows_enqueue for the owner's windows, leaves
// what 20b6bc97's write of each window left, on two copies of one database: the queue rows, the
// rows of embeddings (the old shape, while the kept triggers stand), each class's sum of the
// window marks, and the head's counts that sum reaches, which are the source's. The owner holds
// a window in each state a write finds: two new, queued with the same text and with another,
// dead in the queue with the same text, held by the stored vector with no queue row and with a
// stale one, and one the write drops. The mark rows themselves are not compared: the triggers sum
// each statement's change for each class, and the set write moves the windows in fewer
// statements, so its two new windows are one mark of 2 where the write of each is two of 1. A set
// write that misses one of them, or writes one twice, moves that class's sum.
func TestTheSetWindowWriteMatchesTheWriteOfEachWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var windows []itemblocks.Window
	for _, w := range setWindowFixture {
		if w.written != "" {
			windows = append(windows, itemblocks.Window{IDSuffix: w.suffix, Text: w.written, Covers: []string{w.suffix}})
		}
	}
	for _, schema := range windowSchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			key := "refs: the owner of every window state, " + schema.name
			template := setWindowTemplate(t, schema.dropped)
			set, each := storetest.OpenFrom(t, key, template), storetest.OpenFrom(t, key, template)
			owner := textRows(t, set, `select id::text from artifacts where slug = 'set-windows'`)[0]
			inTransaction(t, set, "the set write", func(tx pgx.Tx) error {
				return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState)
			})
			createEachWindowFunction(t, each, "enqueue_each_window", false)
			inTransaction(t, each, "the write of each window", func(tx pgx.Tx) error {
				return writeEachWindow(t, tx, "enqueue_each_window", owner, windows)
			})

			want := []string{"dead-same", "new-a", "new-b", "queued-other", "queued-same"}
			if got := textRows(t, each, `select split_part(id, '#', 2) from embedding_queue where kind = $1 order by id collate "C"`,
				DocumentWindowKind); !slices.Equal(got, want) {
				t.Fatalf("the write of each window left queue rows %v, want %v: the fixture does not reach the states it names", got, want)
			}
			stored := `id, text_snapshot, content_hash, covers, project_key, embedded_hash, model,
				embedding is not null as has_vector, pending_since > $2 as pending_moved`
			if !schema.dropped {
				stored += `, attempt_count, confirmed_failures, dead, dead_model, next_attempt_at > $2 as due_moved`
			}
			counts := `
				select kind || ' ' || model || ' matched=' || matched || ' dead=' || dead || ': ' || sum(items)
				from (
					select kind, model, matched, dead, items from search_upkeep_counts
					union all
					select kind, key::jsonb ->> 0, (key::jsonb ->> 1)::boolean, (key::jsonb ->> 2)::boolean, items
					from search_upkeep_marks where source = 'window'
				) c group by kind, model, matched, dead having sum(items) <> 0 order by 1`
			for _, read := range []struct {
				what, query string
				args        []any
			}{
				{"the queue rows", `select to_jsonb(q)::text from (
					select id, text_snapshot, content_hash, covers, project_key, attempt_count, confirmed_failures,
					       dead, dead_model, pending_since > $2 as pending_moved, next_attempt_at > $2 as due_moved
					from embedding_queue where kind = $1) q order by q.id`, []any{DocumentWindowKind, seededSince}},
				{"the rows of embeddings", `select to_jsonb(e)::text from (select ` + stored + `
					from embeddings where kind = $1) e order by e.id`, []any{DocumentWindowKind, seededSince}},
				{"each class's sum of the window marks", `
					select kind || ' ' || key || ': ' || sum(items) from search_upkeep_marks
					where source = 'window' group by kind, key having sum(items) <> 0 order by 1`, nil},
				{"the head's counts", counts, nil},
			} {
				got, want := textRows(t, set, read.query, read.args...), textRows(t, each, read.query, read.args...)
				if !slices.Equal(got, want) {
					t.Errorf("%s after the set write:\n\t%s\nafter the write of each window:\n\t%s",
						read.what, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
				}
			}
			source := `select kind || ' ' || model || ' matched=' || matched || ' dead=' || dead || ': ' || items
				from (` + windowClasses + `) c order by 1`
			for _, write := range []struct {
				what     string
				database *store.Store
			}{{"the set write", set}, {"the write of each window", each}} {
				if got, want := textRows(t, write.database, counts), textRows(t, write.database, source); !slices.Equal(got, want) {
					t.Errorf("after %s the head's counts are\n\t%s\nand the source's\n\t%s",
						write.what, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
				}
			}
		})
	}
}

// twentyWindows is an owner's 20 windows, each covering one block and holding a text of its own.
func twentyWindows(text string) []itemblocks.Window {
	windows := make([]itemblocks.Window, 20)
	for i := range windows {
		suffix := fmt.Sprintf("w%02d", i)
		windows[i] = itemblocks.Window{IDSuffix: suffix, Text: text + " " + suffix, Covers: []string{suffix}}
	}
	return windows
}

// A rewrite of an owner's 20 windows in which one text changed writes a new version of that
// window's rows alone: the ctid and xmin of the other 19 windows' rows of embedding_queue and of
// embeddings stay as they were, and a rewrite with no text changed moves none. Each window holds a
// stored vector of an older text, so it has a row of embeddings on either schema; the write keeps
// the old shape of that row while the kept triggers stand and writes none after the drop. A set
// write that upserted every window, with no condition on its hash, fails here.
func TestTheWindowWriteWritesOnlyTheChangedWindows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, schema := range windowSchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			database := openWindowDatabase(t, schema.dropped)
			windows := twentyWindows("The window")
			suffixes := make([]string, len(windows))
			for i, window := range windows {
				suffixes[i] = window.IDSuffix
			}
			var owner string
			inTransaction(t, database, "store an older vector of each window", func(tx pgx.Tx) error {
				owner = createWindowOwners(t, tx, "ONLY", "twenty-windows")[0]
				_, err := tx.Exec(ctx, `
					insert into embeddings (kind, id, text_snapshot, content_hash, covers, embedded_hash, model, embedding)
					select $1::text, $2::text || '#' || s, 'An older text of ' || s, `+windowHash("'An older text of ' || s")+`,
					       array[s], `+windowHash("'An older text of ' || s")+`, 'test-model', `+storedVector+`
					from unnest($3::text[]) s`, DocumentWindowKind, owner, suffixes)
				return err
			})
			write := func(what string, windows []itemblocks.Window) map[string]string {
				t.Helper()
				inTransaction(t, database, what, func(tx pgx.Tx) error {
					return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState)
				})
				versions := map[string]string{}
				for _, row := range textRows(t, database, `
					select 'embedding_queue ' || id || ' ' || ctid::text || ' ' || xmin::text
					from embedding_queue where kind = $1 and split_part(id, '#', 1) = $2
					union all
					select 'embeddings ' || id || ' ' || ctid::text || ' ' || xmin::text
					from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, DocumentWindowKind, owner) {
					table, rest, _ := strings.Cut(row, " ")
					id, version, _ := strings.Cut(rest, " ")
					versions[table+" "+strings.TrimPrefix(id, owner+"#")] = version
				}
				return versions
			}
			moved := func(before, after map[string]string) []string {
				var keys []string
				for key, version := range before {
					if after[key] != version {
						keys = append(keys, key)
					}
				}
				for key := range after {
					if _, ok := before[key]; !ok {
						keys = append(keys, key)
					}
				}
				slices.Sort(keys)
				return keys
			}

			first := write("the first write", windows)
			if len(first) != 2*len(windows) {
				t.Fatalf("the first write left %d rows of the owner's windows, want a queue row and a row of embeddings for each of %d: %v",
					len(first), len(windows), first)
			}
			changed := slices.Clone(windows)
			changed[7].Text = "The window w07, edited"
			second := write("the rewrite with one text changed", changed)
			want := []string{"embedding_queue w07"}
			if !schema.dropped {
				want = []string{"embedding_queue w07", "embeddings w07"}
			}
			if got := moved(first, second); !slices.Equal(got, want) {
				t.Errorf("the rewrite with one text changed moved the rows %v, want %v", got, want)
			}
			if got := moved(second, write("the rewrite with no text changed", changed)); len(got) != 0 {
				t.Errorf("the rewrite with no text changed moved the rows %v, want none", got)
			}
		})
	}
}

// A window write asks once whether the kept triggers stand for an owner's windows, whatever their
// number: with search_upkeep_kept_triggers_stand() replaced by one that records each call and
// answers as the original does, a write of one owner's 20 windows records one call, and the writes
// of two owners in one transaction record two. The control is 20b6bc97's write of each window with
// both of its probes routed through the same function: it records 40 for the one owner's 20
// windows while the kept triggers stand and 20 after the drop, where its first probe answers no.
// So a probe for each window, or a second probe in the call, fails here.
func TestTheWindowWriteProbesTheKeptTriggersOncePerOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, schema := range windowSchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			database := openWindowDatabase(t, schema.dropped)
			var owners []string
			inTransaction(t, database, "create the owners and record each probe", func(tx pgx.Tx) error {
				owners = createWindowOwners(t, tx, "PROB", "one-owner", "two-owners-a", "two-owners-b", "each-window")
				_, err := tx.Exec(ctx, `
					create table window_probes (id bigint generated always as identity);
					alter function public.search_upkeep_kept_triggers_stand() rename to search_upkeep_kept_triggers_stood;
					create function public.search_upkeep_kept_triggers_stand() returns boolean language plpgsql as $$
					begin
					  insert into public.window_probes default values;
					  return public.search_upkeep_kept_triggers_stood();
					end $$`)
				return err
			})
			createEachWindowFunction(t, database, "enqueue_each_window_probed", true)
			windows := twentyWindows("A probed window")
			probes := func(what string, write func(tx pgx.Tx) error) int {
				t.Helper()
				count := func() int {
					var n int
					if err := database.Pool.QueryRow(ctx, `select count(*) from window_probes`).Scan(&n); err != nil {
						t.Fatalf("count the probes: %v", err)
					}
					return n
				}
				before := count()
				inTransaction(t, database, what, write)
				return count() - before
			}

			if n := probes("the write of one owner's 20 windows", func(tx pgx.Tx) error {
				return writeWindows(ctx, tx, DocumentWindowKind, owners[0], windows, testBlockState)
			}); n != 1 {
				t.Errorf("the write of one owner's 20 windows probed the kept triggers %d times, want once", n)
			}
			if n := probes("the writes of two owners' windows", func(tx pgx.Tx) error {
				for _, owner := range owners[1:3] {
					if err := writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState); err != nil {
						return err
					}
				}
				return nil
			}); n != 2 {
				t.Errorf("the writes of two owners' windows in one transaction probed the kept triggers %d times, want twice", n)
			}
			want := 2 * len(windows)
			if schema.dropped {
				want = len(windows)
			}
			if n := probes("the write of each window", func(tx pgx.Tx) error {
				return writeEachWindow(t, tx, "enqueue_each_window_probed", owners[3], windows)
			}); n != want {
				t.Errorf("the control, the write of each window, probed the kept triggers %d times, want %d", n, want)
			}
		})
	}
}
