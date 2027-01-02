package refs

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//go:embed testdata/enqueue_each_window.sql
var enqueueEachWindow string

var (
	eachWindowName  = regexp.MustCompile(`(?m)^create function public\.\w+\(`)
	eachWindowProbe = regexp.MustCompile(`exists \(select from pg_catalog\.pg_trigger where tgrelid = 'public\.issues'::pg_catalog\.regclass\s+and tgname = 'issues_embeddings_enqueue'\)`)
)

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

func writeEachWindow(t *testing.T, tx pgx.Tx, function, owner string, windows []itemblocks.Window) error {
	t.Helper()
	rows, ids := windowsToWrite(owner, windows)
	statement, args, err := windowsStatement(DocumentWindowKind, owner, rows, ids, testBlockState)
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

var testBlockState = blockState{query: `select ''::text as block_state`}

var windowSchemas = []struct {
	name    string
	dropped bool
}{{"with the kept triggers", false}, {"after the drop script", true}}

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

func createWindowOwners(t *testing.T, tx pgx.Tx, project string, slugs ...string) []string {
	t.Helper()
	createReferenceProject(t, tx, project)
	owners := make([]string, len(slugs))
	for i, slug := range slugs {
		owners[i], _ = createReferenceArtifact(t, tx, "", project, slug)
	}
	return owners
}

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

func windowHash(text string) string {
	return `encode(sha256(convert_to(` + text + `, 'UTF8')), 'hex')`
}

const storedVector = `(select array_fill(1::real, array[a.atttypmod])::vector
	from pg_attribute a where a.attrelid = 'public.embeddings'::regclass and a.attname = 'embedding')`

var seededSince = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

type seededWindow struct {
	suffix  string
	queued  string
	dead    bool
	stored  string
	written string
}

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

func twentyWindows(text string) []itemblocks.Window {
	windows := make([]itemblocks.Window, 20)
	for i := range windows {
		suffix := fmt.Sprintf("w%02d", i)
		windows[i] = itemblocks.Window{IDSuffix: suffix, Text: text + " " + suffix, Covers: []string{suffix}}
	}
	return windows
}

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

func TestTheBlockStatesAreOfTheCurrentTextOfEachWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const embedded, pending = model.BlockEmbedded, model.BlockEmbeddingPending
	windows := []struct {
		suffix                 string
		covers                 []string
		stored, vector, queued string
		queuedCovers           []string
	}{
		{suffix: "stored", covers: []string{"stored"}, stored: "Stored", vector: "Stored"},
		{suffix: "unsettled", covers: []string{"unsettled"}, stored: "Unsettled", vector: "Unsettled", queued: "Unsettled"},
		{suffix: "waiting", covers: []string{"waiting"}, stored: "Waits", vector: "Before it", queued: "Waits"},
		{suffix: "shared-a", covers: []string{"shared"}, stored: "Shared", vector: "Shared"},
		{suffix: "shared-b", covers: []string{"shared"}, stored: "Shared, edited", vector: "Shared too", queued: "Shared, edited"},
		{suffix: "differs", covers: []string{"differs"}, stored: "Stored text", vector: "Stored text",
			queued: "Queued text", queuedCovers: []string{"differs", "added"}},
		{suffix: "first", queued: "A first text", queuedCovers: []string{"first"}},
		{suffix: "blank", covers: []string{"blank"}, stored: "  "},
		{suffix: "filled", covers: []string{"filled"}, stored: " ", queued: "Text in place of a blank"},
	}
	for _, schema := range windowSchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			database := openWindowDatabase(t, schema.dropped)
			var owner string
			inTransaction(t, database, "write the windows of each state", func(tx pgx.Tx) error {
				owner = createWindowOwners(t, tx, "STAT", "block-states")[0]
				for _, w := range windows {
					id := owner + "#" + w.suffix
					if w.stored != "" {
						execFixture(t, tx, "store the window "+w.suffix, `
							insert into embeddings (kind, id, text_snapshot, content_hash, covers, embedded_hash, model, embedding)
							select $1, $2, $3::text, `+windowHash("$3::text")+`, $4, case when v.has then `+windowHash("$5::text")+` end,
							       case when v.has then 'test-model' end, case when v.has then `+storedVector+` end
							  from (select $5::text <> '' as has) v`,
							DocumentWindowKind, id, w.stored, w.covers, w.vector)
					}
					if w.queued != "" {
						covers := w.covers
						if w.queuedCovers != nil {
							covers = w.queuedCovers
						}
						execFixture(t, tx, "queue the window "+w.suffix, `
							insert into embedding_queue (kind, id, text_snapshot, content_hash, covers)
							values ($1, $2, $3::text, `+windowHash("$3::text")+`, $4)`, DocumentWindowKind, id, w.queued, covers)
					}
				}
				return nil
			})
			want := map[string]string{"stored": embedded, "unsettled": embedded, "waiting": pending, "shared": pending, "blank": embedded}
			if schema.dropped {
				want["differs"], want["added"], want["first"], want["filled"] = pending, pending, pending, pending
			} else {
				want["differs"], want["filled"] = embedded, embedded
			}
			got, err := BlockEmbeddingStates(ctx, database.Pool, DocumentWindowKind, owner)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, want) {
				t.Errorf("the states of the blocks are %v, want %v", got, want)
			}
		})
	}
}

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

func TestPreparedRefsWindowWriteRestoresCurrentTextAndIncomingCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const currentText, staleText = "The stored current text", "The text between"
	wantHash := fmt.Sprintf("%x", sha256.Sum256([]byte(currentText)))
	for _, legacy := range []bool{true, false} {
		t.Run(fmt.Sprintf("legacy_probe=%t", legacy), func(t *testing.T) {
			t.Parallel()
			database := storetest.OpenThrough(t, 20261230225300)
			windows := []itemblocks.Window{
				{IDSuffix: "returned", Text: currentText, Covers: []string{"returned", "old"}},
				{IDSuffix: "stored-blocks", Text: currentText, Covers: []string{"stored-blocks", "old"}},
				{IDSuffix: "waiting-blocks", Text: currentText, Covers: []string{"waiting-blocks", "old"}},
				{IDSuffix: "unchanged", Text: currentText, Covers: []string{"unchanged", "old"}},
			}
			var owner string
			inTransaction(t, database, "create the prepared window owner", func(tx pgx.Tx) error {
				owner = createWindowOwners(t, tx, "PREP", "prepared-windows")[0]
				return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState)
			})
			inTransaction(t, database, "store three current vectors", func(tx pgx.Tx) error {
				execFixture(t, tx, "store the vectors", `update embeddings e set embedding = `+storedVector+`,
					embedded_hash = content_hash, model = 'test-model', pending_since = $3
					where kind = $1 and split_part(id, '#', 1) = $2 and id <> $2 || '#waiting-blocks'`,
					DocumentWindowKind, owner, seededSince)
				_, err := tx.Exec(ctx, `delete from embedding_queue
					where kind = $1 and split_part(id, '#', 1) = $2 and id <> $2 || '#waiting-blocks'`,
					DocumentWindowKind, owner)
				return err
			})
			write := func(what string) {
				t.Helper()
				inTransaction(t, database, what, func(tx pgx.Tx) error {
					return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState)
				})
			}
			windows[0].Text = staleText
			write("write the intervening text through refs")
			if got := textRows(t, database, `select text_snapshot from embeddings
				where kind = $1 and id = $2 || '#returned' and embedded_hash = `+windowHash("$3::text")+`
				and embedding is not null`, DocumentWindowKind, owner, currentText); !slices.Equal(got, []string{staleText}) {
				t.Fatalf("the fixture's stored vector does not hold the current text under stale metadata: %v", got)
			}
			if !legacy {
				if _, err := database.Pool.Exec(ctx, `drop trigger issues_embeddings_enqueue on public.issues`); err != nil {
					t.Fatalf("remove the legacy trigger for the false-probe fixture: %v", err)
				}
			}
			if got := textRows(t, database, `select public.search_upkeep_kept_triggers_stand()::text`); !slices.Equal(got, []string{fmt.Sprint(legacy)}) {
				t.Fatalf("the preparation compatibility probe is %v, want %t", got, legacy)
			}
			versions := func() []string {
				t.Helper()
				return textRows(t, database, `select 'embeddings ' || id || ' ' || ctid::text || ' ' || xmin::text
					from embeddings where kind = $1 and split_part(id, '#', 1) = $2
					union all
					select 'embedding_queue ' || id || ' ' || ctid::text || ' ' || xmin::text
					from embedding_queue where kind = $1 and split_part(id, '#', 1) = $2
					order by 1`, DocumentWindowKind, owner)
			}
			unchanged := textRows(t, database, `select ctid::text || ' ' || xmin::text from embeddings
				where kind = $1 and id = $2 || '#unchanged'`, DocumentWindowKind, owner)
			if len(unchanged) != 1 {
				t.Fatalf("the unchanged window has %d vector rows, want one", len(unchanged))
			}
			windows[0].Text = currentText
			for i := range windows[:3] {
				windows[i].Covers = []string{windows[i].IDSuffix, "incoming"}
			}
			write("restore the current text and replace the covered blocks through refs")

			for _, window := range windows {
				if window.IDSuffix == "waiting-blocks" {
					continue
				}
				var text, hash, embeddedHash, model, project string
				var covers []string
				var vector bool
				if err := database.Pool.QueryRow(ctx, `select text_snapshot, content_hash, embedded_hash, covers,
					model, project_key, embedding is not null from embeddings where kind = $1 and id = $2`,
					DocumentWindowKind, owner+"#"+window.IDSuffix).
					Scan(&text, &hash, &embeddedHash, &covers, &model, &project, &vector); err != nil {
					t.Fatalf("read the restored window %s: %v", window.IDSuffix, err)
				}
				if text != currentText || hash != wantHash || embeddedHash != wantHash ||
					!slices.Equal(covers, window.Covers) || model != "test-model" || project != "PREP" || !vector {
					t.Errorf("%s: text %q hash %q embedded hash %q covers %v model %q project %q vector %t; want current text/hash, covers %v and the stored vector",
						window.IDSuffix, text, hash, embeddedHash, covers, model, project, vector, window.Covers)
				}
			}
			if got := textRows(t, database, `select split_part(id, '#', 2) from embedding_queue
				where kind = $1 and split_part(id, '#', 1) = $2 order by id`, DocumentWindowKind, owner); !slices.Equal(got, []string{"waiting-blocks"}) {
				t.Errorf("the refs transaction left queue rows %v, want only the unembedded window", got)
			}
			var queuedText, queuedHash, queuedProject string
			var queuedCovers []string
			if err := database.Pool.QueryRow(ctx, `select text_snapshot, content_hash, covers, project_key
				from embedding_queue where kind = $1 and id = $2 || '#waiting-blocks'`, DocumentWindowKind, owner).
				Scan(&queuedText, &queuedHash, &queuedCovers, &queuedProject); err != nil {
				t.Fatalf("read the waiting window's incoming metadata: %v", err)
			}
			if queuedText != currentText || queuedHash != wantHash || !slices.Equal(queuedCovers, windows[2].Covers) || queuedProject != "PREP" {
				t.Errorf("the waiting window has text %q hash %q covers %v project %q, want current text/hash, covers %v and project PREP",
					queuedText, queuedHash, queuedCovers, queuedProject, windows[2].Covers)
			}
			if got := textRows(t, database, `select ctid::text || ' ' || xmin::text from embeddings
				where kind = $1 and id = $2 || '#unchanged'`, DocumentWindowKind, owner); !slices.Equal(got, unchanged) {
				t.Errorf("the unchanged window's ctid/xmin moved from %v to %v", unchanged, got)
			}
			before := versions()
			write("repeat the identical prepared refs window transaction")
			if after := versions(); !slices.Equal(before, after) {
				t.Errorf("an identical refs write changed window ctid/xmin:\nbefore %v\nafter %v", before, after)
			}
		})
	}
}

// TestAnOwnersQueuedWindowsAreReachedByKey: a connection keeps the plan that it made while the queue was near empty, and a
// plan that scans the queue then scans it at every size.
func TestAnOwnersQueuedWindowsAreReachedByKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openWindowDatabase(t, true)
	var owner string
	inTransaction(t, database, "create the owner", func(tx pgx.Tx) error {
		owner = createWindowOwners(t, tx, "KEYS", "reached-by-key")[0]
		return nil
	})
	for _, sql := range []string{`alter table embedding_queue set (autovacuum_enabled = false)`, `vacuum analyze embedding_queue`} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	single := storetest.SingleConnection(t, database)
	windows := twentyWindows("A window reached by its key")
	type scans struct{ Table, OwnerIndex, PrimaryKey int }
	scansOf := func(what string, use func(tx pgx.Tx) error) (used scans) {
		t.Helper()
		inTransaction(t, single, what, func(tx pgx.Tx) error {
			count := func() (n scans, err error) {
				err = tx.QueryRow(ctx, `select pg_stat_get_xact_numscans('public.embedding_queue'::regclass)::int,
					pg_stat_get_xact_numscans('public.embedding_queue_owner'::regclass)::int,
					pg_stat_get_xact_numscans('public.embedding_queue_pkey'::regclass)::int`).Scan(&n.Table, &n.OwnerIndex, &n.PrimaryKey)
				return n, err
			}
			before, err := count()
			if err != nil {
				return err
			}
			if err := use(tx); err != nil {
				return err
			}
			after, err := count()
			used = scans{after.Table - before.Table, after.OwnerIndex - before.OwnerIndex, after.PrimaryKey - before.PrimaryKey}
			return err
		})
		return used
	}
	const runsPastAKeptPlan = 7
	for range runsPastAKeptPlan {
		if n := scansOf("read the block states", func(tx pgx.Tx) error {
			_, err := BlockEmbeddingStates(ctx, tx, DocumentWindowKind, owner)
			return err
		}); n != (scans{OwnerIndex: n.OwnerIndex}) || n.OwnerIndex == 0 {
			t.Fatalf("the read of an owner's block states made the scans %+v, want the owner's index alone", n)
		}
		if n := scansOf("write the windows", func(tx pgx.Tx) error {
			return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState)
		}); n.Table != 0 || n.OwnerIndex == 0 {
			t.Fatalf("the write of an owner's windows made the scans %+v, want the owner's index and none of the table", n)
		}
	}
	if n := scansOf("the control", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select count(*) from embedding_queue`)
		return err
	}); n.Table != 1 {
		t.Fatalf("the control's scan of the queue counted as %+v, want one of the table", n)
	}
}

func TestTheWindowWriteWritesAWindowNamedTwiceOnce(t *testing.T) {
	t.Parallel()
	windows := []itemblocks.Window{
		{IDSuffix: "long/p1", Covers: []string{"long"}, Text: "The first piece."},
		{IDSuffix: "other", Covers: []string{"other"}, Text: "Another block."},
		{IDSuffix: "long/p1", Covers: []string{"long/p1"}, Text: "The block named as the piece."},
	}
	for _, schema := range windowSchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			database := openWindowDatabase(t, schema.dropped)
			var owner string
			inTransaction(t, database, "write a window named twice", func(tx pgx.Tx) error {
				owner = createWindowOwners(t, tx, "TWIC", "named-twice")[0]
				return writeWindows(context.Background(), tx, DocumentWindowKind, owner, windows, testBlockState)
			})
			got := textRows(t, database, `
				select split_part(id, '#', 2) || ': ' || text_snapshot from embedding_queue
				where kind = $1 and split_part(id, '#', 1) = $2 order by id collate "C"`, DocumentWindowKind, owner)
			if want := []string{"long/p1: The block named as the piece.", "other: Another block."}; !slices.Equal(got, want) {
				t.Errorf("the queue holds %q, want each window once, with its last text: %q", got, want)
			}
		})
	}
}
