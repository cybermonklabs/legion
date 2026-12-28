package refs

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// unbatchedOneSourceSeed is the one-statement seed #10408 carried before the batched one, the
// reference the batched seed is held to.
//
//go:embed testdata/unbatched_one_source_seed.sql
var unbatchedOneSourceSeed string

// oneSourceSeedSample is the read-only sampled count an operator runs on production.
//
//go:embed testdata/refs_one_source_seed_sample.sql
var oneSourceSeedSample string

// steppingClock is a clock whose every Now is step later than the one before it, so a batch's
// held time reads two steps' worth whatever the machine.
func steppingClock(step time.Duration) clock.Clock {
	at := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	return clocktest.WithNow(clock.Real(), func() time.Time {
		at = at.Add(step)
		return at
	})
}

// seedCorpus writes, in tx, a text of each kind the one source seed owes and one beside it it
// must pass over, and answers the rows it owes, the rows its pre-filter holds for and it parses
// without owing them, and the rows only the one-statement seed it replaced owed, each as
// "kind id" in kind then id order. It owes every ask whose block its document's block index holds;
// every document whose latest version holds `:::` and an `answer=` or a `selected=`; and every
// comment, ask, issue message and document whose code (a code span, a tilde fence, a tab or four
// spaces at a line's start past its containers' markers, a block quote's among them, an ask's
// option read part by part) holds a bare key. It parses and does not owe a comment and an ask that
// write a code span and a key in prose beside it, the control that the parse, not the pre-filter,
// decides, nor a block ask whose block left its document and whose question holds no code, which
// both rules read whole. It passes over a comment, an ask and a document with no marker, a direct
// message holding code, which no index reads, a document with no markdown version, and a document
// whose earlier version holds code where its latest does not, since the drain indexes the latest.
// The old seed owed the three it parses, and a comment with code and no key and one with four
// spaces mid-line besides.
func seedCorpus(t *testing.T, tx pgx.Tx) (want, parsedOnly, onlyOld []string) {
	t.Helper()
	ctx := context.Background()
	id := func(what, statement string, args ...any) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(ctx, statement, args...).Scan(&id); err != nil {
			t.Fatalf("write %s: %v", what, err)
		}
		return id
	}
	document := func(slug string, versions ...string) string {
		t.Helper()
		artifact := id("document "+slug, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text`, slug)
		for number, markdown := range versions {
			execAll(t, tx, []any{artifact, number + 1, markdown},
				`insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`)
		}
		return artifact
	}
	comment := func(body string) string {
		t.Helper()
		return id("comment", `insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text`, body)
	}
	answered := document("answered", "Plain.", ":::ask{#q1 state=\"answered\" answer=\"Take CORE-1.\"}\nWhich way?\n:::\n")
	spanned := document("spanned", "Run `CORE-1` first.")
	quoted := document("quoted", "> Quoted.\n>\n>     CORE-1\n")
	document("plain", "Run CORE-1 first.")
	document("fixed-since", "Run `CORE-1` first.", "Run CORE-1 first.")
	document("image")
	held := id("block ask", `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-1?', 'q1', $1) returning id::text`, answered)
	execAll(t, tx, []any{answered}, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'q1', $1::text || '#q1', 'ask', '', 'Which way?', 2, now())`)
	left := id("block ask whose block left", `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-1 now?', 'q2', $1) returning id::text`, answered)
	codeQuestion := id("code question", `insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"session","id":"s1"}', $1) returning id::text`, "Run `CORE-1`?")
	codeOption := id("code option", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which?', jsonb_build_array(jsonb_build_object('label', E'Go\n\n\tCORE-1'))) returning id::text`)
	escapedOption := id("escaped footnote option", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_array(jsonb_build_object('label', $1::text))) returning id::text`,
		`[^a\"b]: ~~~ CORE-1`)
	escapedAnswer := id("escaped footnote free-text answer", `
		insert into asks (issue_key, author, question, answer, state)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?',
		        jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', $1::text, 'at', '2026-12-26T00:00:00Z'),
		        'answered') returning id::text`,
		`[^a""b]: ~~~ CORE-1`)
	footnoteProse := id("footnote prose option", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_array(jsonb_build_object('label', $1::text))) returning id::text`,
		`[^a"b]:    CORE-1`)
	id("plain ask", `insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-1?') returning id::text`)
	fenced := comment("~~~\nCORE-1\n~~~\n")
	tabbed := comment("Prose.\n\n\tCORE-1\n")
	indented := comment("Prose.\n\n    CORE-1\n")
	comment("Blocked on CORE-1.")
	proseBeside := comment("Run `ls` first. Blocked on CORE-1.")
	proseAsk := id("prose ask", `insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"session","id":"s1"}', $1) returning id::text`, "Run `ls`, then CORE-1?")
	codeNoKey := comment("Run `ls` first.")
	midLine := comment("Prose with    four spaces before CORE-1.")
	spannedMessage := id("issue message", `insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"session","id":"s1"}', $1) returning id::text`, "See `CORE-1`.")
	id("direct message", `insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, 'session:s1') returning id::text`, "See `CORE-1`.")
	want = []string{
		"artifact " + answered, "artifact " + spanned, "artifact " + quoted,
		"ask " + held, "ask " + codeQuestion, "ask " + codeOption, "ask " + escapedOption, "ask " + escapedAnswer,
		"comment " + fenced, "comment " + tabbed, "comment " + indented,
		"message " + spannedMessage,
	}
	slices.Sort(want)
	parsedOnly = []string{"ask " + left, "ask " + proseAsk, "ask " + footnoteProse, "comment " + proseBeside}
	slices.Sort(parsedOnly)
	onlyOld = []string{"comment " + codeNoKey, "comment " + midLine}
	slices.Sort(onlyOld)
	return want, parsedOnly, onlyOld
}

// resetOneSourceSeed empties the bootstrap queue and puts the seed's cursor back at the start of
// every kind, as the migration leaves it.
func resetOneSourceSeed(t *testing.T, tx pgx.Tx) {
	t.Helper()
	execAll(t, tx, nil, `delete from refs_one_source_seed_owed`,
		`update refs_one_source_seed_cursor set after_id = null, done_at = null`)
}

// seedInBatches runs SeedOneSourceBatch with limit until it reports the seed done, and answers
// each batch.
func seedInBatches(t *testing.T, tx pgx.Tx, limit int, clk clock.Clock) []OneSourceSeedBatch {
	t.Helper()
	var batches []OneSourceSeedBatch
	for range 1000 {
		batch, err := SeedOneSourceBatch(context.Background(), tx, limit, testOrigins, clk)
		if err != nil {
			t.Fatalf("seed a batch of %d: %v", limit, err)
		}
		batches = append(batches, batch)
		if batch.Done {
			return batches
		}
	}
	t.Fatalf("the seed in batches of %d did not finish in 1000 batches: %+v", limit, batches[len(batches)-1])
	return nil
}

// The batched seed owes exactly the corpus's own list of rows (seedCorpus) whatever its batch
// size: one source a batch, two, three, or more than any kind holds. Its pre-filter holds for
// those and three more, a comment and an ask whose key stands in prose beside a code span and a
// block ask whose block left its document, which it parses and does not owe: the control that the
// parse decides. The one-statement seed this one
// replaced (unbatchedOneSourceSeed) owed every one of those and two more besides, texts whose
// edges the rule does not move. Each batch reads one kind, in the cursor's order (ask, comment,
// message, artifact), and the batch that reads a kind to its end says so; the last says the seed
// is done, and a batch after it reads nothing and says done again. Each batch's held time is read
// on the clock it is given, from its begin to its commit.
func TestTheBatchedSeedOwesWhatTheOneStatementSeedOwed(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	ctx := context.Background()
	want, parsedOnly, onlyOld := seedCorpus(t, tx)
	resetOneSourceSeed(t, tx)
	if _, err := tx.Exec(ctx, unbatchedOneSourceSeed); err != nil {
		t.Fatalf("run the one-statement seed: %v", err)
	}
	oldWant := slices.Sorted(slices.Values(slices.Concat(want, parsedOnly, onlyOld)))
	if owed := queuedRows(t, tx, RefsOneSourceSeedOwed); !slices.Equal(owed, oldWant) {
		t.Fatalf("the one-statement seed this one replaced owes %v, want %v", owed, oldWant)
	}

	for _, limit := range []int{1, 2, 3, 1000} {
		t.Run(fmt.Sprintf("batches of %d", limit), func(t *testing.T) {
			resetOneSourceSeed(t, tx)
			batches := seedInBatches(t, tx, limit, steppingClock(7*time.Millisecond))
			if owed := queuedRows(t, tx, RefsOneSourceSeedOwed); !slices.Equal(owed, want) {
				t.Fatalf("the seed in batches of %d owes %v, want the corpus's own list, %v, and not %v, whose key stands in prose", limit, owed, want, parsedOnly)
			}
			candidates := 0
			for _, batch := range batches {
				candidates += batch.Candidates
			}
			if candidates != len(want)+len(parsedOnly) {
				t.Fatalf("the seed in batches of %d parsed %d sources, want the %d its pre-filter holds for", limit, candidates, len(want)+len(parsedOnly))
			}
			var kinds []string
			for index, batch := range batches {
				if batch.Held != 7*time.Millisecond {
					t.Fatalf("batch %d held %v on a clock that steps 7ms a reading, want 7ms, its begin to its commit", index, batch.Held)
				}
				if batch.Read > limit {
					t.Fatalf("batch %d read %d sources, more than its limit %d", index, batch.Read, limit)
				}
				if len(kinds) == 0 || kinds[len(kinds)-1] != batch.Kind {
					kinds = append(kinds, batch.Kind)
				}
				if batch.NewKind != (batch.Read < limit) {
					t.Fatalf("batch %d read %d of %d and says it finished its kind = %t", index, batch.Read, limit, batch.NewKind)
				}
				if batch.Done != (index == len(batches)-1) {
					t.Fatalf("batch %d of %d says the seed is done = %t", index, len(batches), batch.Done)
				}
			}
			if !slices.Equal(kinds, []string{"ask", "comment", "message", "artifact"}) {
				t.Fatalf("the batches read the kinds %v, want ask, comment, message and artifact in that order", kinds)
			}
			after, err := SeedOneSourceBatch(ctx, tx, limit, testOrigins, steppingClock(time.Millisecond))
			if err != nil || !after.Done || after.Kind != "" || after.Read != 0 {
				t.Fatalf("a batch after the seed finished is %+v (%v), want one that read nothing and says done", after, err)
			}
		})
	}
}

// sampleSection is the statement between the sample file's markers, which a test runs on its own.
func sampleSection(t *testing.T, sample string) string {
	t.Helper()
	_, rest, begun := strings.Cut(sample, "-- sample:begin\n")
	section, _, ended := strings.Cut(rest, "-- sample:end")
	if !begun || !ended {
		t.Fatal("the sample file holds no -- sample:begin ... -- sample:end section")
	}
	return strings.TrimSuffix(strings.TrimSpace(section), ";")
}

// sampledCounts runs section, the sample's statement with its sample taken to every block of each
// table, in tx, and answers its rows by kind as "owed sampled with_issue".
func sampledCounts(t *testing.T, tx pgx.Tx, section string) map[string]string {
	t.Helper()
	whole := strings.ReplaceAll(section, "tablesample system (1)", "tablesample system (100)")
	if whole == section {
		t.Fatal("the sample reads no table through tablesample system (1)")
	}
	rows, err := tx.Query(context.Background(), whole)
	if err != nil {
		t.Fatalf("run the sample over every block: %v", err)
	}
	defer rows.Close()
	counts := map[string]string{}
	for rows.Next() {
		var kind string
		var owed, sampled int64
		var withIssue *int64
		if err := rows.Scan(&kind, &owed, &sampled, &withIssue); err != nil {
			t.Fatalf("scan a sampled count: %v", err)
		}
		counts[kind] = fmt.Sprintf("%d %d", owed, sampled)
		if withIssue != nil {
			counts[kind] += fmt.Sprintf(" %d", *withIssue)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the sampled counts: %v", err)
	}
	return counts
}

// The sampled count an operator runs on production (testdata/refs_one_source_seed_sample.sql)
// reads the seed's own pre-filter, so what it counts is what the seed parses, the most it can owe.
// With its sample taken to every block, its count of each kind is the number of sources the
// batched seed parsed and its sampled count the table's. A control drops the indented block's
// marker from its comment predicate and the counts no longer agree, so the comparison can fail.
// The file is read only: it begins a read-only transaction and rolls back, it holds no statement
// that writes, and it runs whole on a database; a write in such a transaction is refused (25006),
// which is the guard it relies on.
func TestTheSampledCountReadsTheSeedsOwnPredicates(t *testing.T) {
	t.Parallel()
	section := sampleSection(t, oneSourceSeedSample)
	for _, predicate := range []string{
		"where " + OneSourceCodeOwed("body") + ")",
		"where issue_key is not null and " + OneSourceCodeOwed("body") + ")",
		"where " + OneSourceAskOwed + ")",
		"where " + OneSourceCodeOwed("markdown") + " or (" + fmt.Sprintf(OneSourceAskOpener, "markdown") + "))",
	} {
		if !strings.Contains(section, predicate) {
			t.Fatalf("the sample does not read the seed's predicate %q", predicate)
		}
	}
	for _, line := range strings.Split(oneSourceSeedSample, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		if write := regexp.MustCompile(`(?i)\b(insert|update|delete|merge|create|alter|drop|truncate|grant|revoke|copy|call)\b`).FindString(line); write != "" {
			t.Fatalf("the sample's line %q holds %q, a statement that writes", line, write)
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(sqlBody(oneSourceSeedSample)), "begin transaction read only;") ||
		!strings.HasSuffix(strings.TrimSpace(oneSourceSeedSample), "rollback;") {
		t.Fatal("the sample does not begin a read-only transaction and roll it back")
	}

	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, oneSourceSeedSample); err != nil {
		t.Fatalf("run the sample file whole: %v", err)
	}
	_, err := database.Pool.Exec(ctx, `begin transaction read only; insert into refs_one_source_seed_owed (kind, id) values ('comment', gen_random_uuid()); rollback;`)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "25006" {
		t.Fatalf("a write in a read-only transaction answered %v, want it refused (25006)", err)
	}

	tx := formsOwedFixture(t)
	seedCorpus(t, tx)
	resetOneSourceSeed(t, tx)
	parsed := map[string]int{}
	for _, batch := range seedInBatches(t, tx, 2, clock.Real()) {
		parsed[batch.Kind] += batch.Candidates
	}
	var want = map[string]string{}
	rows, err := tx.Query(ctx, `
		select kind,
		       case kind when 'comment' then (select count(*) from comments)
		                 when 'message' then (select count(*) from messages)
		                 when 'ask' then (select count(*) from asks)
		                 else (select count(*) from artifacts) end,
		       case kind when 'message' then (select count(*) from messages where issue_key is not null) end
		from (values ('comment'), ('message'), ('ask'), ('artifact')) k (kind)`)
	if err != nil {
		t.Fatalf("count the tables: %v", err)
	}
	for rows.Next() {
		var kind string
		var total int64
		var withIssue *int64
		if err := rows.Scan(&kind, &total, &withIssue); err != nil {
			t.Fatalf("scan a table's count: %v", err)
		}
		want[kind] = fmt.Sprintf("%d %d", parsed[kind], total)
		if withIssue != nil {
			want[kind] += fmt.Sprintf(" %d", *withIssue)
		}
	}
	rows.Close()
	if got := sampledCounts(t, tx, section); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the sample over every block counts %v (owed, sampled, with an issue), want the seed's %v", got, want)
	}
	drifted := strings.Replace(section, "body ~ "+OneSourceCodeMarker, "body ~ '[`\\t]|~~~'", 1)
	if got := sampledCounts(t, tx, drifted); fmt.Sprint(got) == fmt.Sprint(want) {
		t.Fatalf("a sample whose comment predicate drops the indented block's marker counts %v, the seed's own counts: the comparison cannot fail", got)
	}
}

// sqlBody is sql with its leading comment lines and blank lines dropped.
func sqlBody(sql string) string {
	lines := strings.Split(sql, "\n")
	for len(lines) > 0 && (strings.HasPrefix(strings.TrimSpace(lines[0]), "--") || strings.TrimSpace(lines[0]) == "") {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}

func TestTheAskCatchUpPassOwesExactlyNewlyAdmittedMovedAsks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	insertID := func(what, statement string, args ...any) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, statement, args...).Scan(&id); err != nil {
			t.Fatalf("write %s: %v", what, err)
		}
		return id
	}
	exec("seed project and issue", `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`)
	doc := insertID("document", `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`)
	exec("index ask block", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'q1', $1::text || '#q1', 'ask', '', 'Held?', 1, now())`, doc)

	escapedOption := insertID("escaped option", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_array(jsonb_build_object('label', $1::text))) returning id::text`,
		`[^a\"b]: ~~~ CORE-1`)
	escapedAnswer := insertID("escaped free-text answer", `
		insert into asks (issue_key, author, question, answer, state)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?',
		        jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', $1::text, 'at', '2026-12-26T00:00:00Z'),
		        'answered') returning id::text`,
		`[^a""b]: ~~~ CORE-1`)
	escapedControl := insertID("escaped control option", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_array(jsonb_build_object('label', $1::text))) returning id::text`,
		"[^a\b\"b]: ~~~ CORE-1")
	insertID("footnote prose option", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_array(jsonb_build_object('label', $1::text))) returning id::text`,
		`[^a"b]:    CORE-1`)
	insertID("footnote address answer", `
		insert into asks (issue_key, author, question, answer, state)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?',
		        jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', $1::text, 'at', '2026-12-26T00:00:00Z'),
		        'answered') returning id::text`,
		`[^a"b]: ~~~ dispatch://CORE-1`)
	insertID("already admitted option", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_array(jsonb_build_object('label', E'Go\n\n\tCORE-1'))) returning id::text`)
	insertID("document-held ask", `
		insert into asks (issue_key, author, question, options, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Held?', jsonb_build_array(jsonb_build_object('label', $1::text)), 'q1', $2::uuid) returning id::text`,
		`[^a"b]: ~~~ CORE-1`, doc)
	insertID("question already has code", `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Run `+"`CORE-1`"+`?', jsonb_build_array(jsonb_build_object('label', $1::text))) returning id::text`,
		`[^a"b]: ~~~ CORE-1`)
	insertID("plain ask", `
		insert into asks (issue_key, author, question)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Plain CORE-1?') returning id::text`)
	const totalAsks = 9
	want := []string{"ask " + escapedOption, "ask " + escapedAnswer, "ask " + escapedControl}
	slices.Sort(want)

	seedCursorJSON := func() string {
		t.Helper()
		var out string
		if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(c) order by position)::text from refs_one_source_seed_cursor c`).Scan(&out); err != nil {
			t.Fatalf("read seed cursor: %v", err)
		}
		return out
	}
	catchUpCursor := func() (after *string, done bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select after_id::text, done_at is not null from refs_one_source_ask_catchup_cursor`).Scan(&after, &done); err != nil {
			t.Fatalf("read catch-up cursor: %v", err)
		}
		return after, done
	}
	liveQueued := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select kind || ' ' || id::text from refs_one_source_owed order by kind, id`)
		if err != nil {
			t.Fatalf("read refs_one_source_owed: %v", err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatalf("scan refs_one_source_owed: %v", err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read refs_one_source_owed: %v", err)
		}
		return out
	}

	exec("mark old seed cursor finished", `
		update refs_one_source_seed_cursor
		set after_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff', done_at = '2026-12-25T00:00:00Z'`)
	beforeSeed := seedCursorJSON()

	for _, limit := range []int{1, 2, 3, 1000} {
		t.Run(fmt.Sprintf("batches of %d", limit), func(t *testing.T) {
			exec("reset catch-up and queues", `
				delete from refs_one_source_owed;
				delete from refs_one_source_seed_owed;
				update refs_one_source_ask_catchup_cursor set after_id = null, done_at = null`)
			var read, candidates int
			var owedCount int64
			var done bool
			for range 100 {
				batch, err := CatchUpOneSourceAsksBatch(ctx, database.Pool, limit, testOrigins, steppingClock(5*time.Millisecond))
				if err != nil {
					t.Fatalf("catch-up batch (%d): %v", limit, err)
				}
				if batch.Held != 5*time.Millisecond {
					t.Fatalf("batch held %v, want 5ms", batch.Held)
				}
				if batch.Read > limit {
					t.Fatalf("batch read %d, past limit %d", batch.Read, limit)
				}
				read += batch.Read
				candidates += batch.Candidates
				owedCount += batch.Owed
				if batch.Done {
					done = true
					break
				}
			}
			if !done || read != totalAsks || candidates != len(want)+2 || owedCount != int64(len(want)) {
				t.Fatalf("batches of %d: done=%t read=%d candidates=%d owed=%d, want done=true read=%d candidates=%d owed=%d",
					limit, done, read, candidates, owedCount, totalAsks, len(want)+2, len(want))
			}
			if got := liveQueued(); !slices.Equal(got, want) {
				t.Fatalf("live queue holds %v, want %v", got, want)
			}
			var seedQueueCount int
			if err := database.Pool.QueryRow(ctx, `select count(*) from refs_one_source_seed_owed`).Scan(&seedQueueCount); err != nil || seedQueueCount != 0 {
				t.Fatalf("bootstrap queue holds %d rows (%v), want 0", seedQueueCount, err)
			}
			if got := seedCursorJSON(); got != beforeSeed {
				t.Fatalf("catch-up altered refs_one_source_seed_cursor to %s, want %s", got, beforeSeed)
			}
			after, err := CatchUpOneSourceAsksBatch(ctx, database.Pool, limit, testOrigins, steppingClock(time.Millisecond))
			if err != nil || !after.Done || after.Kind != "" || after.Read != 0 {
				t.Fatalf("batch after done returned %+v (%v), want empty done batch", after, err)
			}
		})
	}

	t.Run("preserves existing live timestamp on conflict", func(t *testing.T) {
		earlier := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		exec("empty the live queue", `delete from refs_one_source_owed`)
		exec("seed pre-existing live row", `
			insert into refs_one_source_owed (kind, id, enqueued_at) values ('ask', $1::uuid, $2)`, escapedOption, earlier)
		exec("reset catch-up", `update refs_one_source_ask_catchup_cursor set after_id = null, done_at = null`)
		batch, err := CatchUpOneSourceAsksBatch(ctx, database.Pool, 1000, testOrigins, steppingClock(time.Millisecond))
		if err != nil || !batch.Done || batch.Owed != int64(len(want)-1) {
			t.Fatalf("catch-up with existing row returned %+v (%v), want done and owed=%d", batch, err, len(want)-1)
		}
		var gotAt time.Time
		if err := database.Pool.QueryRow(ctx, `select enqueued_at from refs_one_source_owed where kind = 'ask' and id = $1::uuid`, escapedOption).Scan(&gotAt); err != nil {
			t.Fatalf("read preserved enqueued_at: %v", err)
		}
		if !gotAt.Equal(earlier) {
			t.Fatalf("conflict moved enqueued_at to %v, want %v", gotAt, earlier)
		}
	})

	t.Run("rolls back enqueue and cursor atomically then resumes on retry", func(t *testing.T) {
		exec("reset catch-up and live queue", `
			delete from refs_one_source_owed;
			update refs_one_source_ask_catchup_cursor set after_id = null, done_at = null`)
		first, err := CatchUpOneSourceAsksBatch(ctx, database.Pool, 1, testOrigins, steppingClock(time.Millisecond))
		if err != nil || first.Done || first.Read != 1 {
			t.Fatalf("first batch returned %+v (%v), want 1 read and not done", first, err)
		}
		afterFirst, doneFirst := catchUpCursor()
		if afterFirst == nil || doneFirst {
			t.Fatalf("cursor after first batch is (%v, done=%t), want non-null after_id and open", afterFirst, doneFirst)
		}
		queuedAfterFirst := liveQueued()
		exec("plant live-queue insert failure", `
			create function refuse_one_source_catchup_insert() returns trigger language plpgsql as $$
			begin
				raise exception 'planted catch-up enqueue failure' using errcode = '57014';
			end $$;
			create trigger refuse_one_source_catchup_insert before insert on refs_one_source_owed
				for each statement execute function refuse_one_source_catchup_insert()`)
		if _, err := CatchUpOneSourceAsksBatch(ctx, database.Pool, 1000, testOrigins, steppingClock(time.Millisecond)); err == nil || !strings.Contains(err.Error(), "57014") {
			t.Fatalf("failing batch returned %v, want planted 57014", err)
		}
		afterFail, doneFail := catchUpCursor()
		if afterFail == nil || *afterFail != *afterFirst || doneFail {
			t.Fatalf("failed batch moved cursor to (%v, done=%t), want (%s, false)", afterFail, doneFail, *afterFirst)
		}
		if got := liveQueued(); !slices.Equal(got, queuedAfterFirst) {
			t.Fatalf("failed batch changed live queue to %v, want %v", got, queuedAfterFirst)
		}
		exec("remove planted failure", `
			drop trigger refuse_one_source_catchup_insert on refs_one_source_owed;
			drop function refuse_one_source_catchup_insert()`)
		resumedRead := first.Read
		for range 100 {
			batch, err := CatchUpOneSourceAsksBatch(ctx, database.Pool, 1, testOrigins, steppingClock(time.Millisecond))
			if err != nil {
				t.Fatalf("resumed batch failed: %v", err)
			}
			resumedRead += batch.Read
			if batch.Done {
				break
			}
		}
		if resumedRead != totalAsks {
			t.Fatalf("resumed catch-up read %d asks total, want %d with no skipped or repeated ask", resumedRead, totalAsks)
		}
		if got := liveQueued(); !slices.Equal(got, want) {
			t.Fatalf("after resume live queue holds %v, want %v", got, want)
		}
		if _, done := catchUpCursor(); !done {
			t.Fatal("catch-up cursor is still open after resume finished")
		}
	})
}
