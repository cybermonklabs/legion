package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func copyTestVector(seed int) string {
	xs := make([]float64, 1536)
	norm := 0.0
	for i := range xs {
		xs[i] = math.Sin(float64(seed*7919 + i + 1))
		norm += xs[i] * xs[i]
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = fmt.Sprintf("%g", x/math.Sqrt(norm))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func copyHNSWDistinctVectors(t *testing.T, ctx context.Context, database *store.Store) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select i.relname, pg_get_indexdef(i.oid), coalesce(pg_get_expr(x.indpred, x.indrelid), 'true')
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	type index struct{ name, def, pred string }
	var indexes []index
	for rows.Next() {
		var ix index
		if err := rows.Scan(&ix.name, &ix.def, &ix.pred); err != nil {
			t.Fatal(err)
		}
		indexes = append(indexes, ix)
	}
	rows.Close()
	if len(indexes) == 0 {
		t.Fatal("embeddings holds no HNSW index, so the test counts the vectors of none")
	}
	out := map[string]int64{}
	for _, ix := range indexes {
		if !strings.Contains(ix.def, "USING hnsw (embedding vector_cosine_ops)") {
			t.Fatalf("index %s is %s; this count reads an index of the vector itself under its cosine class", ix.name, ix.def)
		}
		var n int64
		if err := database.Pool.QueryRow(ctx, `select count(distinct l2_normalize(embedding)) from embeddings where `+ix.pred).Scan(&n); err != nil {
			t.Fatalf("count the distinct vectors of %s: %v", ix.name, err)
		}
		out[ix.name] = n
	}
	return out
}

// TestEachHNSWIndexOfTheCopyHoldsTheMultipleOfTheSourcesDistinctVectors writes vectors of every
// kind an HNSW index of embeddings admits, two issues sharing one, and copies at m = 3: each
// index, under its predicate and its class's normalisation, holds three times the source's
// distinct vectors.
func TestEachHNSWIndexOfTheCopyHoldsTheMultipleOfTheSourcesDistinctVectors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "VEC", 3)
	rows := []struct {
		kind, id string
		vector   int
	}{
		{"issue", "VEC-1", 1}, {"issue", "VEC-2", 2}, {"issue", "VEC-3", 2},
		{"ask_part", "VEC-1/ask#1", 3}, {"message_block", "VEC-1/message#1", 4}, {"document_block", "VEC-2/doc#1", 5},
	}
	for _, r := range rows {
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
			values ($1, $2, 'text', 'h', 'h', 'm', $3::vector, 'VEC', now())
			on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
			r.kind, r.id, copyTestVector(r.vector)); err != nil {
			t.Fatalf("insert the %s embedding %s: %v", r.kind, r.id, err)
		}
	}
	source := copyHNSWDistinctVectors(t, ctx, database)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	copied := copyHNSWDistinctVectors(t, ctx, database)
	for name, n := range source {
		if n == 0 {
			t.Errorf("the source holds no vector of %s, so the test proves nothing of it", name)
		}
		if copied[name] != 3*n {
			t.Errorf("index %s: the copy holds %d distinct vectors, want 3 times the source's %d", name, copied[name], n)
		}
	}
}

// Each replica of an embeddings row holds a vector of its own: the source vector plus a small
// noise its replica number seeds, normalised again. So the copy's meaning indexes hold the multiple
// of the clone's distinct vectors, and each replica's neighbours stay those of its source: every
// replica's vector has length 1, differs from its source's and from every other replica's, and
// lies within a cosine distance of 0.01 of its source's.
func TestEachReplicaOfAnEmbeddingHoldsItsOwnVectorNearItsSource(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "VEC", 1)
	parts := make([]string, 1536)
	for i := range parts {
		parts[i] = fmt.Sprintf("%g", math.Sin(float64(i+1))/math.Sqrt(768))
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		values ('issue', 'VEC-1', 'text', 'h', 'h', 'm', $1::vector, 'VEC', now())
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
		"["+strings.Join(parts, ",")+"]"); err != nil {
		t.Fatalf("insert the source embedding: %v", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select r.id, r.embedding <=> s.embedding, vector_norm(r.embedding), r.embedding = s.embedding
		from embeddings r, embeddings s
		where s.kind = 'issue' and s.id = 'VEC-1' and r.kind = 'issue' and r.id like 'VEC-%' and r.id <> 'VEC-1'
		order by r.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	replicas := 0
	for rows.Next() {
		var id string
		var distance, norm float64
		var same bool
		if err := rows.Scan(&id, &distance, &norm, &same); err != nil {
			t.Fatal(err)
		}
		replicas++
		if same || distance <= 0 || distance > 0.01 || math.Abs(norm-1) > 1e-4 {
			t.Errorf("replica %s: same as its source %t, cosine distance %g (want above 0 and at most 0.01), length %g (want 1)", id, same, distance, norm)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var distinct int
	if err := database.Pool.QueryRow(ctx, `select count(distinct embedding::text) from embeddings where kind = 'issue' and id like 'VEC-%'`).Scan(&distinct); err != nil {
		t.Fatal(err)
	}
	if replicas != 2 || distinct != 3 {
		t.Errorf("the copy holds %d replicas of the embedding and %d distinct vectors, want 2 replicas and 3 vectors", replicas, distinct)
	}
}

// writeReplicaTextSource writes six issues of project VEC, each with one window beside it. Issue 1
// names nothing, and issue 4 a document's bare id, which a replica keeps; the others name an issue, in
// the title or in the spec, or an issue's page. Issue 5 holds the vector of an older text, as one edited with the
// triggers off does, and issue 6 waits for its first.
func writeReplicaTextSource(t *testing.T, ctx context.Context, database *store.Store, model string) {
	t.Helper()
	t.Run("write source", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"VEC","name":"Copy source"}`)
		issue := func(title, spec string) {
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"VEC","title":"`+title+`","spec":"`+spec+`"}`)
		}
		issue("Harbour crane calibration", "It names nothing.")
		issue("Follow VEC-1", "It names nothing.")
		issue("Glacier survey logistics", "See dispatch://VEC-1 and https://dispatch.example.test/issues/VEC-1 first.")
		var document string
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'VEC-1' and is_primary`).Scan(&document); err != nil {
			t.Fatal(err)
		}
		issue("Violin bridge repair", "The document is "+document+".")
		issue("Repeat VEC-2", "It names nothing.")
		issue("Wait for VEC-3", "It names nothing.")
	})
	for n := 1; n <= 6; n++ {
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
			values ('document_block', 'VEC-' || $1::integer || '/doc#1', 'A window that names VEC-1.', 'w', 'VEC')`, n); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update embeddings set embedded_hash = content_hash, model = $3, embedding = $2::vector, embedded_at = now() - interval '1 hour'
			where id in ('VEC-' || $1::integer, 'VEC-' || $1::integer || '/doc#1') and id <> 'VEC-6'`, n, copyTestVector(n), model); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update embeddings set content_hash = 'older', embedded_hash = 'older' where id = 'VEC-5'`); err != nil {
		t.Fatal(err)
	}
}

// TestAMendedCopyOwesTheVectorsItsSourceOwesAlone copies a source at m = 3 and lets the server's
// coverage pass and queue run on it. Each issue whose vector the source owes is embedded once in
// each replica, whether or not replica-issue-hashes.sql ran. The replicas of the source's other
// issues whose texts name their own keys are embedded too where it did not run, and none is where it
// did: on the finished copy, or on one that stopped once its triggers were on again, before its
// index builds, and then went on. The mend refuses a copy whose replicas
// it cannot pair with their sources or whose triggers are off, and writes no row of it. Its call's limits hold over those that
// the server's role has in the database.
func TestAMendedCopyOwesTheVectorsItsSourceOwesAlone(t *testing.T) {
	t.Parallel()
	statements, err := os.ReadFile("replica-issue-hashes.sql")
	if err != nil {
		t.Fatal(err)
	}
	mend := func(ctx context.Context, database *store.Store) (string, error) {
		called := database.Pool.Config().ConnConfig.Copy()
		called.RuntimeParams["options"] = "-c statement_timeout=0 -c lock_timeout=10s"
		conn, err := pgx.ConnectConfig(ctx, called)
		if err != nil {
			return "", err
		}
		defer func() { _ = conn.Close(ctx) }()
		var limits string
		if err := conn.QueryRow(ctx, `select current_setting('statement_timeout') || ' ' || current_setting('lock_timeout')`).Scan(&limits); err != nil || limits != "0 10s" {
			return "", fmt.Errorf("the mend's session has the limits %q (%w), want those of its call over the role's own", limits, err)
		}
		results, err := conn.PgConn().Exec(ctx, string(statements)).ReadAll()
		if err != nil {
			return "", err
		}
		var said []string
		for _, result := range results {
			for _, row := range result.Rows {
				for i, value := range row {
					said = append(said, result.FieldDescriptions[i].Name+" "+string(value))
				}
			}
		}
		return strings.Join(said, ", "), nil
	}
	refuses := func(t *testing.T, ctx context.Context, database *store.Store, want, damage, undo string) {
		t.Helper()
		exec := func(sql string) {
			if _, err := database.Pool.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		rows := func() string {
			var sum string
			if err := database.Pool.QueryRow(ctx, `select md5(string_agg(e::text, '|' order by e.kind, e.id)) from embeddings e`).Scan(&sum); err != nil {
				t.Fatal(err)
			}
			return sum
		}
		exec(damage)
		before := rows()
		if said, err := mend(ctx, database); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("after %q the mend answered %q (%v), want it refused with %q", damage, said, err, want)
		}
		if rows() != before {
			t.Errorf("the mend refused after %q changed rows of embeddings", damage)
		}
		exec(undo)
	}
	graphs := func(t *testing.T, ctx context.Context, database *store.Store) int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_index x join pg_class i on i.oid = x.indexrelid
			join pg_am a on a.oid = i.relam where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var owed, again []string
	for r := range 3 {
		owed = append(owed, "issue VEC-"+strconv.Itoa(5+6*r), "issue VEC-"+strconv.Itoa(6+6*r))
		if r > 0 {
			again = append(again, "issue VEC-"+strconv.Itoa(2+6*r), "issue VEC-"+strconv.Itoa(3+6*r))
		}
	}
	slices.Sort(owed)
	for _, c := range []struct {
		name           string
		mended, midway bool
		want           []string
	}{
		{"not mended", false, false, slices.Sorted(slices.Values(slices.Concat(owed, again)))},
		{"mended once it is finished", true, false, owed},
		{"mended before its index builds", true, true, owed},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, "alter role current_user in database "+
				pgx.Identifier{database.Pool.Config().ConnConfig.Database}.Sanitize()+" set statement_timeout = '30s'"); err != nil {
				t.Fatal(err)
			}
			embedder := embed.NewDev()
			writeReplicaTextSource(t, ctx, database, embedder.Identity())
			opts := copyOptions{CopyID: "replica-hashes", Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			if c.midway {
				short := opts
				short.EndBy, short.IndexAllowance = time.Now().Add(time.Hour), 2*time.Hour
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), short); err == nil || !strings.Contains(err.Error(), "after -end-by") {
					t.Fatalf("a copy whose index builds are allowed past its -end-by ended with %v, want a stop after its first replica", err)
				}
				refuses(t, ctx, database, "has not turned its triggers on again", `select 1`, `select 1`)
				for _, sql := range []string{
					`create function loadtest_stop_after_resume() returns trigger language plpgsql as $$ begin
						if exists (select from public.loadtest_copy_progress where step = '` + copyStepResume + `') then raise exception 'stop after the triggers'; end if;
						return new; end $$`,
					`create trigger loadtest_stop_after_resume before insert on public.loadtest_copy_progress for each row execute function loadtest_stop_after_resume()`,
				} {
					if _, err := database.Pool.Exec(ctx, sql); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "stop after the triggers") {
					t.Fatalf("the resumed copy ended with %v, want a stop at its first step after the triggers'", err)
				}
				if _, err := database.Pool.Exec(ctx, `drop function loadtest_stop_after_resume() cascade`); err != nil {
					t.Fatal(err)
				}
				var resumed, mapped bool
				var off int
				if err := database.Pool.QueryRow(ctx, `select exists (select from public.loadtest_copy_progress where step = $1),
					to_regclass('loadtest_copy.issue_map') is not null,
					(select count(*) from pg_trigger where tgrelid = 'public.embeddings'::regclass and tgenabled = 'D')`, copyStepResume).Scan(&resumed, &mapped, &off); err != nil {
					t.Fatal(err)
				}
				if n := graphs(t, ctx, database); n != 0 || !resumed || !mapped || off != 0 {
					t.Fatalf("before the index builds embeddings has %d HNSW indexes and %d triggers off, the triggers' step is done: %t, the key map is there: %t; want none, none, true and true", n, off, resumed, mapped)
				}
			} else if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `create table vectors_before as select kind, id, embedding, model, embedded_at from embeddings`); err != nil {
				t.Fatal(err)
			}
			changed := func() []string {
				t.Helper()
				rows, err := database.Pool.Query(ctx, `select e.kind || ' ' || e.id from embeddings e full join vectors_before b using (kind, id)
					where (e.embedding::text, e.model, e.embedded_at) is distinct from (b.embedding::text, b.model, b.embedded_at)`)
				if err != nil {
					t.Fatal(err)
				}
				made, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				slices.Sort(made)
				return made
			}
			if c.mended {
				if c.midway {
					refuses(t, ctx, database, "at VEC-99 first", `insert into loadtest_copy.issue_map (old_key, r, new_key) values ('VEC-1', 9, 'VEC-99')`,
						`delete from loadtest_copy.issue_map where new_key = 'VEC-99'`)
				} else {
					refuses(t, ctx, database, "the issue counter of VEC", `update projects set next_number = next_number + 1 where key = 'VEC'`,
						`update projects set next_number = next_number - 1 where key = 'VEC'`)
					refuses(t, ctx, database, "at VEC-19, VEC-20, VEC-21 first", `update projects set next_number = next_number + 3 where key = 'VEC'`,
						`update projects set next_number = next_number - 3 where key = 'VEC'`)
				}
				refuses(t, ctx, database, "VEC-9 first", `update embeddings set content_hash = 'later' where kind = 'issue' and id = 'VEC-9'`,
					`update embeddings set content_hash = embedded_hash where kind = 'issue' and id = 'VEC-9'`)
				for run, want := range []string{"mended 4, sources_current 4, sources_owing 2", "mended 0, sources_current 4, sources_owing 2"} {
					if said, err := mend(ctx, database); err != nil || said != want {
						t.Errorf("run %d of the mend answered %q (%v), want %q", run+1, said, err, want)
					}
				}
				if made := changed(); len(made) != 0 {
					t.Errorf("the mend changed the vectors of %v, want none", made)
				}
				var other int
				if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings e join issues i on e.kind = 'issue' and i.key = e.id
					where (i.number - 1) % 6 < 4 and e.text_snapshot <> issue_embedding_text(i.title, issue_embedding_spec(i.key))`).Scan(&other); err != nil {
					t.Fatal(err)
				}
				if other != 0 {
					t.Errorf("%d rows hold a hash beside a text_snapshot that is not the text it is of", other)
				}
			}
			if c.midway {
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
					t.Fatalf("the resumed copy: %v", err)
				}
			}
			if n := graphs(t, ctx, database); n == 0 {
				t.Fatal("the finished copy has no HNSW index on embeddings, so its mend met none")
			}

			deps := embedqueue.Deps{Store: database, Embedder: embedder}
			if err := embedqueue.Cover(ctx, deps); err != nil {
				t.Fatal(err)
			}
			for {
				if _, err := database.Pool.Exec(ctx, `update embeddings set next_attempt_at = now() where next_attempt_at > now()`); err != nil {
					t.Fatal(err)
				}
				done, failed, _, _, err := embedqueue.ProcessBatch(ctx, deps)
				if err != nil || failed != 0 {
					t.Fatalf("the queue embedded %d rows and failed %d: %v", done, failed, err)
				}
				if done == 0 {
					break
				}
			}
			if made := changed(); !slices.Equal(made, c.want) {
				t.Errorf("the server embedded %d rows, %v; want the %d rows %v", len(made), made, len(c.want), c.want)
			}
		})
	}
}

func writeMeaningGraphsSource(t *testing.T, ctx context.Context, database *store.Store, keys ...string) {
	t.Helper()
	for i, key := range keys {
		writeSmallCopySource(t, database, key, 2)
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
			select 'issue', i.key, 'text', 'h', 'h', 'm', $1::vector, i.project_key, now() from issues i where i.project_key = $2
			union all
			select 'comment_block', 'comment/' || c.id || '#b1', 'text', 'h', 'h', 'm', $1::vector, i.project_key, now()
			from comments c join issues i on i.key = c.issue_key where i.project_key = $2
			on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
			copyTestVector(i+1), key); err != nil {
			t.Fatalf("embed %s: %v", key, err)
		}
	}
	if err := buildCopyMeaningGraphs(ctx, database); err != nil {
		t.Fatalf("make the source's partitions and graphs: %v", err)
	}
	indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, keys)
	if err != nil {
		t.Fatal(err)
	}
	graphs := map[string]int{}
	for _, index := range indexes {
		graphs[index.Project]++
	}
	for _, key := range keys {
		if graphs[key] == 0 {
			t.Fatalf("the server built no graph of %s's partition, so the test reads none", key)
		}
	}
}

// TestTheCopysMeaningVectorPassesStartFromTheCopy copies a source whose server prewarmed its graphs,
// drained its repeat queue and finished its stale-copy sweep. The copy holds
// no record of the source's prewarm, which a restored instance's buffers do not hold, so its server
// reads every graph cold until its own prewarm records it, and then walks it; its repeat pass owes no
// owner, though the copy's own inserts of each replica's windows queued theirs; and its stale-copy
// sweep reads the progress the source left and deletes nothing.
func TestTheCopysMeaningVectorPassesStartFromTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeMeaningGraphsSource(t, ctx, database, "MVP")
	resident := func() (graphs, warm int) {
		t.Helper()
		indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{"MVP"})
		if err != nil {
			t.Fatal(err)
		}
		for _, index := range indexes {
			graphs++
			if index.Resident {
				warm++
			}
		}
		return graphs, warm
	}
	prewarm := func() {
		t.Helper()
		epoch, err := database.MeaningVectorResidencyEpoch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{"MVP"})
		if err != nil {
			t.Fatal(err)
		}
		for _, index := range indexes {
			if recorded, err := store.RecordMeaningVectorResidency(ctx, database.Pool, index, epoch); err != nil || !recorded {
				t.Fatalf("record %s read into shared buffers: recorded %t, %v", index.Index, recorded, err)
			}
		}
	}
	for {
		marked, err := store.MarkMeaningVectorRepeats(ctx, database.Pool)
		if err != nil {
			t.Fatalf("the source's repeat pass: %v", err)
		}
		if marked == 0 {
			break
		}
	}
	for done := false; !done; {
		var err error
		if _, done, err = store.SweepStaleMeaningVectorCopies(ctx, database.Pool); err != nil {
			t.Fatalf("the source's stale-copy sweep: %v", err)
		}
	}
	prewarm()
	if graphs, warm := resident(); warm != graphs {
		t.Fatalf("the source's prewarm recorded %d of its %d graphs, so the test reads none", warm, graphs)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if epochs, rows := countTable(t, ctx, database.Pool, "meaning_vectors_residency_epochs"), countTable(t, ctx, database.Pool, "meaning_vectors_residency"); epochs+rows != 0 {
		t.Errorf("the copy holds %d residency epochs and %d residency rows, want none of the source's prewarm", epochs, rows)
	}
	if graphs, warm := resident(); warm != 0 {
		t.Errorf("the copy's server reads %d of its %d graphs as prewarmed before its own prewarm, want none", warm, graphs)
	}
	prewarm()
	if graphs, warm := resident(); warm != graphs {
		t.Errorf("the copy's server reads %d of its %d graphs as prewarmed after its own prewarm, want each", warm, graphs)
	}
	if marked, err := store.MarkMeaningVectorRepeats(ctx, database.Pool); err != nil || marked != 0 {
		t.Errorf("the copy's repeat pass marks %d owners (%v), want none owed", marked, err)
	}
	if deleted, done, err := store.SweepStaleMeaningVectorCopies(ctx, database.Pool); err != nil || deleted != 0 || !done {
		t.Errorf("the copy's stale-copy sweep deletes %d copies, done %t (%v), want none deleted and the source's finished sweep", deleted, done, err)
	}
}

func copyRepeatMarks(t *testing.T, ctx context.Context, pool *store.Pool) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `select m.tableoid::regclass::text || ' ' || m.kind, count(*) filter (where m.text_repeat)
		from meaning_vectors m where m.kind in ('document_block', 'comment_block') group by 1`)
	if err != nil {
		t.Fatalf("count the windows marked text_repeat: %v", err)
	}
	marks := map[string]int64{}
	var name string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		marks[name] = n
		return nil
	}); err != nil {
		t.Fatalf("count the windows marked text_repeat: %v", err)
	}
	return marks
}

type copyGraphHeld struct {
	key, predicate string
	windows        []string
}

func copyGraphsHeld(t *testing.T, ctx context.Context, pool *store.Pool) map[string]copyGraphHeld {
	t.Helper()
	rows, err := pool.Query(ctx, `select x.indexrelid::regclass::text, x.indrelid::regclass::text,
			pg_get_indexdef(x.indexrelid, 1, true), coalesce(pg_get_expr(x.indpred, x.indrelid, true), 'true')
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		join pg_inherits h on h.inhrelid = x.indrelid
		where h.inhparent = 'public.meaning_vectors'::regclass and a.amname = 'hnsw'`)
	if err != nil {
		t.Fatalf("list the meaning graphs: %v", err)
	}
	type graph struct{ name, table, key, predicate string }
	graphs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graph, error) {
		var g graph
		err := row.Scan(&g.name, &g.table, &g.key, &g.predicate)
		return g, err
	})
	if err != nil {
		t.Fatalf("list the meaning graphs: %v", err)
	}
	held := map[string]copyGraphHeld{}
	for _, g := range graphs {
		rows, err := pool.Query(ctx, `select id from `+g.table+` where (`+g.key+`) is not null and (`+g.predicate+`) order by id`)
		if err != nil {
			t.Fatalf("read the windows %s holds: %v", g.name, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the windows %s holds: %v", g.name, err)
		}
		held[g.name] = copyGraphHeld{key: g.key, predicate: g.predicate, windows: ids}
	}
	return held
}

// TestTheCopyMarksEachReplicasRepeatedWindows writes two projects, each with an issue whose spec
// document has three windows, the second repeating the first word for word and the third other
// text, and whose comment has two windows, the second repeating the first. The source's first graph
// build marks text_repeat on the second window of each owner, so its document and comment graphs
// leave those out. Copied at m = 3, each partition holds three times the source's windows marked
// text_repeat of each kind, and each of its graphs holds, by its own key and predicate, three times
// the windows the source's graph holds: no replica of a repeated window.
func TestTheCopyMarksEachReplicasRepeatedWindows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := []string{"RPTA", "RPTB"}
	for _, key := range keys {
		writeSmallCopySource(t, database, key, 1)
	}
	if _, err := database.Pool.Exec(ctx, `delete from embeddings where kind in ('document_block', 'comment_block')`); err != nil {
		t.Fatalf("take away the windows the source's writes owed: %v", err)
	}
	for i, key := range keys {
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
			select w.kind, o.owner || w.block, 'text', w.hash, w.hash, 'm', $2::vector, $1, now()
			from (select 'document_block' as kind, a.id::text as owner from artifacts a join issues i on i.key = a.issue_key where i.project_key = $1
			      union all
			      select 'comment_block', 'comment/' || c.id from comments c join issues i on i.key = c.issue_key where i.project_key = $1) o
			join (values ('document_block', '#b1', 'said'), ('document_block', '#b2', 'said'), ('document_block', '#b3', 'other'),
			             ('comment_block', '#b1', 'said'), ('comment_block', '#b2', 'said')) w(kind, block, hash) on w.kind = o.kind`,
			key, copyTestVector(i+1)); err != nil {
			t.Fatalf("embed %s's windows: %v", key, err)
		}
	}
	if err := buildCopyMeaningGraphs(ctx, database); err != nil {
		t.Fatalf("make the source's partitions and graphs: %v", err)
	}
	sourceMarks, sourceGraphs := copyRepeatMarks(t, ctx, database.Pool), copyGraphsHeld(t, ctx, database.Pool)
	for _, key := range keys {
		var partition string
		if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name($1)`, key).Scan(&partition); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]int64{partition + " document_block": 1, partition + " comment_block": 1} {
			if sourceMarks[name] != want {
				t.Fatalf("the source's %s holds %d windows marked text_repeat, want %d, its owner's second window, so the test reads none", name, sourceMarks[name], want)
			}
		}
		for name, want := range map[string]int{store.MeaningGraphName(partition, "document"): 2, store.MeaningGraphName(partition, "comment"): 1} {
			if got := sourceGraphs[name].windows; len(got) != want {
				t.Fatalf("the source's %s holds the windows %v, want %d, those its first build did not mark, so the test reads none", name, got, want)
			}
		}
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	copyMarks, copyGraphs := copyRepeatMarks(t, ctx, database.Pool), copyGraphsHeld(t, ctx, database.Pool)
	for _, name := range slices.Sorted(maps.Keys(sourceMarks)) {
		if got, want := copyMarks[name], copyTestMultiple*sourceMarks[name]; got != want {
			t.Errorf("the copy's %s holds %d windows marked text_repeat, want %d, %d times the source's %d", name, got, want, copyTestMultiple, sourceMarks[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(sourceGraphs)) {
		got, source := copyGraphs[name], sourceGraphs[name].windows
		if want := copyTestMultiple * len(source); len(got.windows) != want {
			var repeats []string
			for _, id := range got.windows {
				if strings.HasSuffix(id, "#b2") {
					repeats = append(repeats, id)
				}
			}
			t.Errorf("the copy's %s holds %d windows by its own key and predicate (%s is not null and %s), want %d, %d times the source's %d; %d of them repeat the first window of their owner, which production's graph leaves out: %v",
				name, len(got.windows), got.key, got.predicate, want, copyTestMultiple, len(source), len(repeats), repeats)
		}
	}
}

func buildCopyMeaningGraphs(ctx context.Context, database *store.Store) error {
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		return err
	}
	for {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			return err
		}
		if batch.Done || batch.Paused {
			break
		}
	}
	_, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
	return err
}

// A copy multiplies a source whose every embeddings row holds its vector, as a seed embedded
// before its template does: each replica keeps its source row's content hash beside its embedded
// hash and a vector of its own, so the copy's embedding queue holds no pending row and the
// copy's server embeds none of them again.
func TestTheCopysReplicasOfEmbeddedRowsAreNotPending(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "EMB", 2)
	if _, err := database.Pool.Exec(ctx, `update embeddings set embedded_hash = content_hash, model = 'm', embedded_at = now(), embedding = $1::vector`, copyTestVector(1)); err != nil {
		t.Fatal(err)
	}
	count := func(where string) (n int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where `+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	source := count("not dead")
	if source == 0 {
		t.Fatal("the source holds no embeddings row, so the test proves nothing")
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if copied, pending := count("not dead"), count("embedded_hash is distinct from content_hash and not dead"); copied != 3*source || pending != 0 {
		t.Errorf("the copy holds %d embeddings rows, %d of them pending, want 3 times the source's %d and none pending", copied, pending, source)
	}
}
