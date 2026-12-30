package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// TestTheTextsStepWritesEachReplicasTextsOnce stops a copy at multiple 3 after its first table and
// runs the texts step again over issues, whose second text is an array, and comments, whose texts
// are plain, with shards of one block, so the comments take several. Each comment that names an issue has one
// row for each replica, naming that replica's issue, and the step run again adds none.
func TestTheTextsStepWritesEachReplicasTextsOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "TXT", 2)
	const comments = 1000
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select 'TXT-1', '{"kind":"user","id":"alice"}'::jsonb, 'This one names TXT-2, item ' || g
		from generate_series(1, $1::integer) g`, comments); err != nil {
		t.Fatalf("write the comments that name an issue: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set labels = array['plain', 'after TXT-2'] where key = 'TXT-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "texts", Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC(), TextShardBlocks: 1,
	}); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the copy ended with %v, want errCopyStopped after its texts", err)
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"first", "second"} {
		if _, err := database.Pool.Exec(ctx, `delete from loadtest_copy_progress where step = $1 and table_name = ''`, copyStepTexts); err != nil {
			t.Fatal(err)
		}
		mp := &copyMultiplier{db: database, progress: copyProgress{pool: database.Pool, copyID: "texts"}, rec: &copyRecord{Multiple: 3}, meta: meta}
		if err := mp.writeTexts(ctx, newLogger("copy"), copyOptions{TextShardBlocks: 1}, []string{"issues", "comments"}); err != nil {
			t.Fatalf("%s run: %v", run, err)
		}
		var shards, labels int
		if err := database.Pool.QueryRow(ctx, `select (select count(*) from loadtest_copy.shards where use = 'texts' and table_name = 'comments'),
			(select count(*) from loadtest_copy.texts_issues x join loadtest_copy.issue_map m on m.r = x.r and m.old_key = 'TXT-2' where x.c1 = array['plain', 'after ' || m.new_key])`).Scan(&shards, &labels); err != nil {
			t.Fatal(err)
		}
		if shards < 2 {
			t.Errorf("%s run: the comments took %d shards, want several", run, shards)
		}
		if labels != 2 {
			t.Errorf("%s run: %d replicas hold the issue's labels naming their own issue, want 2", run, labels)
		}
		for r := 1; r < 3; r++ {
			var held, own int
			if err := database.Pool.QueryRow(ctx, `select count(*), count(distinct x.k) filter (where x.c0 = replace(c.body, 'TXT-2', m.new_key))
				from loadtest_copy.texts_comments x join comments c on jsonb_build_array(c.id)::text = x.k join loadtest_copy.issue_map m on m.r = x.r and m.old_key = 'TXT-2'
				where x.r = $1 and c.body like 'This one names%'`, r).Scan(&held, &own); err != nil {
				t.Fatal(err)
			}
			if held != comments || own != comments {
				t.Errorf("%s run: replica %d has %d texts, %d of them naming its own issue once, want %d", run, r, held, own, comments)
			}
		}
	}
}

// TestAReplicaTakesOldVersionsAsTheyAreStored copies at multiple 3 a spec of seven versions that
// each name an issue. A check result names version 3. A person approved versions 2, 5 and 6 in
// that order and then asked for changes to 6, so 5 stands approved and 6 is the person's newest
// approval; the newest plan review approves 4. Each replica says the replica's issue in those
// versions and its newest, and its source's in version 2. The rows the paused triggers keep are the
// ones they would write: the document's search row and its issue's search vector, each version's own
// vector and revision, and the issue's coverage. The triggers are on again after it.
// Each table is written in shards of one block.
func TestAReplicaTakesOldVersionsAsTheyAreStored(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "OLD", 2)
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, summary, authors)
		select a.id, v.number + g, 'Version ' || g || ' waits for OLD-2, word' || g, 'after OLD-2', v.authors
		from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1, generate_series(1, 6) g where a.issue_key = 'OLD-1' and a.is_primary`); err != nil {
		t.Fatalf("write the versions: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
		select a.id, r.version, r.state, r.kind, '{"kind":"user","id":"alice"}', r.seq from artifacts a
		cross join (values (2, 'approved', 'person', 101), (5, 'approved', 'person', 102), (6, 'approved', 'person', 103), (6, 'changes_requested', 'person', 104), (4, 'approved', 'plan_review', 105)) r (version, state, kind, seq)
		where a.issue_key = 'OLD-1' and a.is_primary`); err != nil {
		t.Fatalf("write the reviews: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set labels = array['after OLD-2'] where key = 'OLD-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		select 'OLD-1', 'OLD-1', id, 'c-one', 3, repeat('a', 64), 'tester', repeat('b', 40), 'pass', '{"kind":"user","id":"alice"}' from artifacts where issue_key = 'OLD-1' and is_primary`); err != nil {
		t.Fatalf("write the check's result: %v", err)
	}
	triggers := func() string {
		t.Helper()
		var out string
		if err := database.Pool.QueryRow(ctx, `select string_agg(tgrelid::regclass || ' ' || tgname || ' ' || tgenabled::text, e'\n' order by tgrelid, tgname) from pg_trigger where not tgisinternal`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := triggers()
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "old", Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), RowShardBlocks: 1,
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if after := triggers(); after != before {
		t.Errorf("the copy left the triggers as\n%s\nwant\n%s", after, before)
	}
	for r := 1; r < 3; r++ {
		rows, err := database.Pool.Query(ctx, `select v.number, v.markdown like '%waits for ' || m.new_key || ',%', v.markdown = s.markdown, v.summary = 'after ' || m.new_key,
				v.search = search_vector('', search_document_text(v.markdown)), (select sum(q.weight) from question_version_revisions q where q.artifact_id = v.artifact_id and q.number = v.number)
					is not distinct from (select sum(q.weight) from question_version_revisions q where q.artifact_id = s.artifact_id and q.number = s.number)
			from artifacts a join artifact_versions s on s.artifact_id = a.id join artifact_versions v on v.id = md5(s.id::text || ':' || $1::integer)::uuid
			join issues i on i.key = 'OLD-2' join lateral (select 'OLD-' || (i.number + $1::integer * 2) as new_key) m on true
			where a.issue_key = 'OLD-1' and a.is_primary and s.number > 1 order by v.number`, r)
		if err != nil {
			t.Fatal(err)
		}
		var number, seen int
		var own, stored, summary, vector, revised bool
		for rows.Next() {
			if err := rows.Scan(&number, &own, &stored, &summary, &vector, &revised); err != nil {
				t.Fatal(err)
			}
			seen++
			if rewritten := number != 2; own != rewritten || stored == rewritten || summary != rewritten {
				t.Errorf("replica %d, version %d: names its replica's issue %t, in its summary %t, is its source's text %t, want rewritten %t", r, number, own, summary, stored, rewritten)
			}
			if !vector || !revised {
				t.Errorf("replica %d, version %d: its search vector is its text's %t, its revision is its source's %t, want both", r, number, vector, revised)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if seen != 6 {
			t.Errorf("replica %d holds %d of the 6 written versions", r, seen)
		}
	}
	var sharded int
	if err := database.Pool.QueryRow(ctx, `select count(*) from loadtest_copy_progress where copy_id = 'old' and step = 'replicate shard'`).Scan(&sharded); err != nil {
		t.Fatal(err)
	}
	if sharded == 0 {
		t.Error("no table was written in more than one shard, so the test shows nothing of the shards")
	}
	var document, issue, count, coverage bool
	if err := database.Pool.QueryRow(ctx, `select
		(select bool_and(d.number = v.number and d.search = v.search and d.created_at = v.created_at) from artifacts a join document_search d on d.artifact_id = a.id
			join lateral (select * from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true),
		(select bool_and(search = issue_search_vector(key, title, issue_embedding_spec(key))) from issues),
		(select count(*) = 3 * count(*) filter (where a.issue_key in ('OLD-1', 'OLD-2')) from artifacts a),
		(select count(*) = (select count(*) from issues) from search_coverage_issues)`).Scan(&document, &issue, &count, &coverage); err != nil {
		t.Fatal(err)
	}
	if !document || !issue || !count || !coverage {
		t.Errorf("the rows the triggers keep: each document's search row is its newest version's %t, each issue's vector holds its spec %t, each document has its 2 replicas %t, each issue has a coverage row %t; want all", document, issue, count, coverage)
	}
}

func TestTheSpansOfATextAreItsReferencesAndItsBareKeys(t *testing.T) {
	t.Parallel()
	x := &copyRemapper{issues: map[string][]string{"TXT-1": {"", "TXT-11"}, "TXT-2": {"", "TXT-12"}}}
	body := "TXT-1 before [the plan](dispatch://TXT-2/artifact/plan)TXT-9, then dispatch://TXT-1/spec. And (TXT-2)."
	want := []copySpan{{at: 0, text: "TXT-1"}, {at: 24, text: "dispatch://TXT-2/artifact/plan"}, {at: 67, text: "dispatch://TXT-1/spec"}, {at: 95, text: "TXT-2"}}
	if got := x.spans(body); !slices.Equal(got, want) {
		t.Errorf("spans(%q) = %+v, want %+v", body, got, want)
	}
}

// A search from each bare key to the text's next reference reads a text of n keys n times.
func TestTheSpansOfALongTextOfBareKeysTakeOnePass(t *testing.T) {
	t.Parallel()
	const keys = 8000
	x := &copyRemapper{issues: map[string][]string{"TXT-1": {"", "TXT-11"}}}
	body := strings.Repeat("| TXT-1 | the words of one table row |\n", keys)
	began := time.Now()
	if got := len(x.spans(body)); got != keys {
		t.Errorf("a text of %d keys has %d spans", keys, got)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the spans of a text of %d bytes took %s, want under 3 s", len(body), took)
	}
}

func spansByReferenceAt(x *copyRemapper, body string) []copySpan {
	located, err := mentions.Mentions(body, text.Origins{}, x)
	if err != nil {
		return nil
	}
	var spans []copySpan
	at := 0
	for _, loc := range located {
		if loc.Offset < at {
			continue
		}
		span := text.ReferenceAt(body, loc.Offset)
		if span == "" && loc.IssueKey != "" && strings.HasPrefix(body[loc.Offset:], loc.IssueKey) {
			span = loc.IssueKey
		}
		if span == "" || x.remapSpan(span, 1) == span {
			continue
		}
		spans = append(spans, copySpan{at: loc.Offset, text: span})
		at = loc.Offset + len(span)
	}
	return spans
}

func TestTheOldAndTheNewSpansAgree(t *testing.T) {
	t.Parallel()
	x := &copyRemapper{issues: map[string][]string{"TXT-1": {"", "TXT-11"}, "TXT-2": {"", "TXT-12"}}}
	parts := []string{"TXT-1", "TXT-2", "TXT-9", "dispatch://", "dispatch://TXT-1", "dispatch://TXT-2/spec", "dispatch://TXT-1/artifact/plan@v2#b-r1", "dispatch://agent/abc-1", "https://", "http://", "https://[::1]:80/", "https://example.com/TXT-1", "http://example.com/dispatch://TXT-1",
		"[w](", "![c](", "[@Bob](", "[@O'Neil](", ")", "(", "](", "[", "]", "`", "```\n", "\n", " ", ".", ",", "*", "_", "~", "|", "<", ">", "\"", "'", "@", "/", "#b-r1", "://", "dispatch", "http", "é", "\u00a0", "x"}
	random := rand.New(rand.NewPCG(9502, 7159))
	texts, places := 0, 0
	for range 400000 {
		var body strings.Builder
		for range 1 + random.IntN(12) {
			body.WriteString(parts[random.IntN(len(parts))])
		}
		before, after := spansByReferenceAt(x, body.String()), x.spans(body.String())
		if !slices.Equal(before, after) {
			t.Fatalf("%q: before %+v, after %+v", body.String(), before, after)
		}
		if len(after) > 0 {
			texts++
		}
		places += len(after)
	}
	t.Logf("AGREE: %d places in %d of 400000 texts", places, texts)
	long := strings.Repeat("| TXT-1 | the words of one table row |\n", 8000)
	began := time.Now()
	n := len(spansByReferenceAt(x, long))
	old := time.Since(began)
	began = time.Now()
	m := len(x.spans(long))
	t.Logf("LONG: before %d spans in %s, after %d in %s", n, old, m, time.Since(began))
}
