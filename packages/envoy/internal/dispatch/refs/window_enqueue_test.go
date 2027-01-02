package refs

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//go:embed testdata/enqueue_each_window.sql
var enqueueEachWindow string

func writeEachWindow(t *testing.T, tx pgx.Tx, owner string, windows []itemblocks.Window) error {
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
	statement = strings.Replace(statement, setCall, `select public.enqueue_each_window($1, $2 || '#' || w.suffix, w.text, w.covers)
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

func seedWindow(t *testing.T, tx pgx.Tx, owner string, w seededWindow) {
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
	if w.stored == "" {
		return
	}
	execFixture(t, tx, "store the window "+w.suffix, `
		insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key, embedded_hash, model, embedding, pending_since)
		values ($1, $2, $3::text, `+windowHash("$3::text")+`, array[$4::text], 'SETW', `+windowHash("$3::text")+`, 'test-model', `+storedVector+`, $5)`,
		DocumentWindowKind, id, w.stored, w.suffix, seededSince)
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

func setWindowTemplate(t *testing.T) func(databaseURL string) error {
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
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		owner := createWindowOwners(t, tx, "SETW", "set-windows")[0]
		for _, w := range setWindowFixture {
			seedWindow(t, tx, owner, w)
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
	const key = "refs: the owner of every window state"
	template := setWindowTemplate(t)
	set, each := storetest.OpenFrom(t, key, template), storetest.OpenFrom(t, key, template)
	owner := textRows(t, set, `select id::text from artifacts where slug = 'set-windows'`)[0]
	inTransaction(t, set, "the set write", func(tx pgx.Tx) error {
		return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState)
	})
	if _, err := each.Pool.Exec(ctx, enqueueEachWindow); err != nil {
		t.Fatalf("create the write of each window: %v", err)
	}
	inTransaction(t, each, "the write of each window", func(tx pgx.Tx) error {
		return writeEachWindow(t, tx, owner, windows)
	})

	want := []string{"dead-same", "new-a", "new-b", "queued-other", "queued-same"}
	if got := textRows(t, each, `select split_part(id, '#', 2) from embedding_queue where kind = $1 order by id collate "C"`,
		DocumentWindowKind); !slices.Equal(got, want) {
		t.Fatalf("the write of each window left queue rows %v, want %v: the fixture does not reach the states it names", got, want)
	}
	const stored = `id, text_snapshot, content_hash, covers, project_key, embedded_hash, model,
		embedding is not null as has_vector, pending_since > $2 as pending_moved`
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
	database := storetest.Open(t)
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
	if got, want := moved(first, second), []string{"embedding_queue w07"}; !slices.Equal(got, want) {
		t.Errorf("the rewrite with one text changed moved the rows %v, want %v", got, want)
	}
	if got := moved(second, write("the rewrite with no text changed", changed)); len(got) != 0 {
		t.Errorf("the rewrite with no text changed moved the rows %v, want none", got)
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
	}
	database := storetest.Open(t)
	var owner string
	inTransaction(t, database, "write the windows of each state", func(tx pgx.Tx) error {
		owner = createWindowOwners(t, tx, "STAT", "block-states")[0]
		for _, w := range windows {
			id := owner + "#" + w.suffix
			if w.stored != "" {
				execFixture(t, tx, "store the window "+w.suffix, `
					insert into embeddings (kind, id, text_snapshot, content_hash, covers, embedded_hash, model, embedding)
					values ($1, $2, $3::text, `+windowHash("$3::text")+`, $4, `+windowHash("$5::text")+`, 'test-model', `+storedVector+`)`,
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
	want := map[string]string{"stored": embedded, "unsettled": embedded, "waiting": pending, "shared": pending,
		"differs": pending, "added": pending, "first": pending}
	got, err := BlockEmbeddingStates(ctx, database.Pool, DocumentWindowKind, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("the states of the blocks are %v, want %v", got, want)
	}
}

func TestARestoredWindowTakesTheIncomingCoversAndKeepsItsVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const currentText = "The stored current text"
	currentHash := fmt.Sprintf("%x", sha256.Sum256([]byte(currentText)))
	storedSince := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	database := storetest.Open(t)
	windows := []itemblocks.Window{
		{IDSuffix: "returned", Text: currentText, Covers: []string{"returned", "old"}},
		{IDSuffix: "stored-blocks", Text: currentText, Covers: []string{"stored-blocks", "old"}},
		{IDSuffix: "unchanged", Text: currentText, Covers: []string{"unchanged", "old"}},
		{IDSuffix: "other-text", Text: currentText, Covers: []string{"other-text", "old"}},
		{IDSuffix: "waiting-blocks", Text: currentText, Covers: []string{"waiting-blocks", "old"}},
	}
	var owner string
	inTransaction(t, database, "store four of the owner's windows", func(tx pgx.Tx) error {
		owner = createWindowOwners(t, tx, "PREP", "restored-windows")[0]
		for _, w := range windows[:4] {
			execFixture(t, tx, "store the window "+w.IDSuffix, `
				insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key, embedded_hash, model, embedding)
				values ($1, $2, $3::text, `+windowHash("$3::text")+`, $4, 'PREP', `+windowHash("$3::text")+`, 'test-model', `+storedVector+`)`,
				DocumentWindowKind, owner+"#"+w.IDSuffix, w.Text, w.Covers)
		}
		execFixture(t, tx, "name another text beside a vector of the current one", `
			update embeddings set text_snapshot = $3::text, content_hash = `+windowHash("$3::text")+` where kind = $1 and id = $2`,
			DocumentWindowKind, owner+"#other-text", "The text between")
		execFixture(t, tx, "age the four windows", `
			update embeddings set pending_since = $3 where kind = $1 and split_part(id, '#', 1) = $2`, DocumentWindowKind, owner, storedSince)
		return nil
	})
	write := func(what string) {
		t.Helper()
		inTransaction(t, database, what, func(tx pgx.Tx) error {
			return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, testBlockState)
		})
	}
	queue := func() []string {
		t.Helper()
		return textRows(t, database, `select split_part(id, '#', 2) || ' ' || content_hash || ' ' || covers::text || ' ' || project_key
			from embedding_queue where kind = $1 and split_part(id, '#', 1) = $2 order by id collate "C"`, DocumentWindowKind, owner)
	}
	versions := func(suffixes ...string) []string {
		t.Helper()
		return textRows(t, database, `select split_part(id, '#', 2) || ' ' || ctid::text || ' ' || xmin::text from (
				select id, ctid, xmin from embeddings where kind = $1 union all select id, ctid, xmin from embedding_queue where kind = $1) r
			where split_part(id, '#', 1) = $2 and split_part(id, '#', 2) = any($3) order by 1`, DocumentWindowKind, owner, suffixes)
	}
	unchanged := versions("unchanged")

	windows[0].Text = "The text between"
	write("write another text over the first window")
	if got := queue(); len(got) != 2 || !strings.HasPrefix(got[0], "returned ") || strings.Contains(got[0], currentHash) {
		t.Fatalf("the queue holds %q, want the first window's other text and the window with no vector", got)
	}
	windows[0].Text = currentText
	for _, i := range []int{0, 1, 3, 4} {
		windows[i].Covers = []string{windows[i].IDSuffix, "incoming"}
	}
	write("restore the text and replace the covered blocks")

	for _, w := range windows[:4] {
		var text, hash, embedded, embeddedBy string
		var covers []string
		var since time.Time
		if err := database.Pool.QueryRow(ctx, `select text_snapshot, content_hash, embedded_hash, model, covers, pending_since from embeddings
			where kind = $1 and id = $2 and embedding is not null`, DocumentWindowKind, owner+"#"+w.IDSuffix).Scan(&text, &hash, &embedded, &embeddedBy, &covers, &since); err != nil {
			t.Fatalf("read the vector of the window %s: %v", w.IDSuffix, err)
		}
		if text != currentText || hash != currentHash || embedded != currentHash || embeddedBy != "test-model" || !slices.Equal(covers, w.Covers) {
			t.Errorf("%s: the text %q with hash %q, the vector's text %q, model %q and covers %v; want the current text, its vector and covers %v",
				w.IDSuffix, text, hash, embedded, embeddedBy, covers, w.Covers)
		}
		if kept := since.Equal(storedSince); kept != (w.IDSuffix != "other-text") {
			t.Errorf("%s: its text dates from %s; want a new time for the window whose row named another text, and %s for each other one", w.IDSuffix, since, storedSince)
		}
	}
	if got, want := queue(), []string{"waiting-blocks " + currentHash + " {waiting-blocks,incoming} PREP"}; !slices.Equal(got, want) {
		t.Errorf("the queue holds %q, want the window with no vector alone, with its incoming covers: %q", got, want)
	}
	if got := versions("unchanged"); len(unchanged) != 1 || !slices.Equal(got, unchanged) {
		t.Errorf("the unchanged window's row moved from %v to %v", unchanged, got)
	}
	every := []string{"other-text", "returned", "stored-blocks", "unchanged", "waiting-blocks"}
	before := versions(every...)
	write("repeat the write")
	if after := versions(every...); !slices.Equal(before, after) {
		t.Errorf("a repeated write moved the windows' rows:\nbefore %v\nafter %v", before, after)
	}
}

// TestAnOwnersQueuedWindowsAreReachedByKey: a connection keeps the plan that it made while the queue was near empty, and a
// plan that scans the queue then scans it at every size.
func TestAnOwnersQueuedWindowsAreReachedByKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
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
	database := storetest.Open(t)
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
}
