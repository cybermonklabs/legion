package embedqueue

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issueOwed reports whether embeddings_issue_owed (migration 20261209213003) owes key its text.
func issueOwed(t *testing.T, database *store.Store, key string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from embeddings_issue_owed where issue_key = $1)`, key).Scan(&owed); err != nil {
		t.Fatalf("read whether %s is owed its text: %v", key, err)
	}
	return owed
}

// owedRow is key's owed row: its owed_at, and whether it is due on the database's clock.
func owedRow(t *testing.T, database *store.Store, key string) (owedAt time.Time, due bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select owed_at, next_attempt_at <= now() from embeddings_issue_owed where issue_key = $1`, key).Scan(&owedAt, &due); err != nil {
		t.Fatalf("read the owed row of %s: %v", key, err)
	}
	return owedAt, due
}

// issueRowVersion is the xmin and the ctid of key's embeddings row: an update of the row, even one
// that writes the values it already holds, gives it a new version, which moves both.
func issueRowVersion(t *testing.T, database *store.Store, key string) (xmin, ctid string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select xmin::text, ctid::text from embeddings where kind = 'issue' and id = $1`, key).Scan(&xmin, &ctid); err != nil {
		t.Fatalf("read the version of %s's embeddings row: %v", key, err)
	}
	return xmin, ctid
}

// embeddingsRows is how many rows embeddings holds.
func embeddingsRows(t *testing.T, database *store.Store) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from embeddings`).Scan(&rows); err != nil {
		t.Fatalf("count the embeddings rows: %v", err)
	}
	return rows
}

// countEmbeddingsWrites adds to the test's own database a row trigger after insert or update on
// embeddings that records each row it fires for in a table of its own, and answers how many
// writes of the issue key's row it has recorded since.
func countEmbeddingsWrites(t *testing.T, database *store.Store) func(key string) int {
	t.Helper()
	mustExec(t, database.Pool, `create table embeddings_writes_seen (kind text not null, id text not null)`)
	mustExec(t, database.Pool, `
		create function embeddings_writes_seen_record() returns trigger language plpgsql as $$
		begin
		  insert into embeddings_writes_seen (kind, id) values (new.kind, new.id);
		  return null;
		end $$`)
	mustExec(t, database.Pool, `
		create trigger zz_embeddings_writes_seen after insert or update on embeddings
		  for each row execute function embeddings_writes_seen_record()`)
	return func(key string) int {
		t.Helper()
		var writes int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from embeddings_writes_seen where kind = 'issue' and id = $1`, key).Scan(&writes); err != nil {
			t.Fatalf("count the writes of %s's embeddings row: %v", key, err)
		}
		return writes
	}
}

// hookEmbedder is placeEmbedder with a hook run once, at the start of the first Embed call: a write
// that lands while a claimed text is out to the model service.
type hookEmbedder struct {
	*placeEmbedder
	hook func()
}

func (e *hookEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if hook := e.hook; hook != nil {
		e.hook = nil
		hook()
	}
	return e.placeEmbedder.Embed(ctx, texts, inputType)
}

// processOnce runs one ProcessBatch, failing the test unless it committed or settled succeeded
// rows and sent none back.
func processOnce(t *testing.T, deps Deps, succeeded int) {
	t.Helper()
	got, failed, blocked, throttled, err := ProcessBatch(context.Background(), deps)
	if err != nil || got != succeeded || failed != 0 || blocked || throttled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want %d succeeded and nothing failed", got, failed, blocked, throttled, err, succeeded)
	}
}

// committedIssueRow is what an issue's embeddings row holds once the queue committed it: its text,
// whether its content_hash is the hash of that text, whether it is embedded at that hash, its
// model, whether its vector is oneVector (what placeEmbedder answers), its project, and whether it
// is alive with a committed row's retry state.
type committedIssueRow struct {
	text                     string
	hashOfText, embeddedAtIt bool
	model                    string
	vector                   bool
	project                  string
	settled                  bool
}

func readCommittedIssueRow(t *testing.T, database *store.Store, key string) committedIssueRow {
	t.Helper()
	var row committedIssueRow
	var model, project *string
	if err := database.Pool.QueryRow(context.Background(), `
		select text_snapshot, content_hash = `+contentHash("text_snapshot")+`, embedded_hash is not distinct from content_hash,
		       model, coalesce(embedding = $2::vector, false), project_key,
		       not dead and dead_model is null and attempt_count = 0 and confirmed_failures = 0
		from embeddings where kind = 'issue' and id = $1`, key, embed.Literal(oneVector())).Scan(
		&row.text, &row.hashOfText, &row.embeddedAtIt, &model, &row.vector, &project, &row.settled); err != nil {
		t.Fatalf("read the embeddings row of %s: %v", key, err)
	}
	if model != nil {
		row.model = *model
	}
	if project != nil {
		row.project = *project
	}
	return row
}

// A new version of the spec of an issue whose row holds a vector writes no row of embeddings: the
// issue's row keeps its xmin and its ctid, which any update of the row moves, and no row is added.
// The issue is owed its text instead (embeddings_issue_owed), due at once, and a second version
// moves its owed_at on. As the control, the trigger's body as it stood before migration
// 20261209213003 (20261209083726's), applied again to the test's own database, writes the row on
// the next version, which the same reading sees.
func TestASpecVersionWritesNoVectorBearingRowAndOwesTheIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key = "OWED-1"
	seedIssue(t, database, "OWED", key, "An issue whose spec takes versions")
	spec := seedSpec(t, database.Pool, "OWED", key, "## Summary\n\nThe first version.\n")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	xmin, ctid := issueRowVersion(t, database, key)
	rows := embeddingsRows(t, database)
	if issueOwed(t, database, key) {
		t.Fatalf("%s is owed its text before its spec took a second version", key)
	}

	requireUnwritten := func(stage string) {
		t.Helper()
		if gotXmin, gotCtid := issueRowVersion(t, database, key); gotXmin != xmin || gotCtid != ctid {
			t.Fatalf("%s: the issue's embeddings row moved from xmin %s ctid %s to xmin %s ctid %s, want it unwritten", stage, xmin, ctid, gotXmin, gotCtid)
		}
		if got := embeddingsRows(t, database); got != rows {
			t.Fatalf("%s: embeddings holds %d rows, want the %d it held", stage, got, rows)
		}
	}
	addVersion(t, database.Pool, spec, 2, "## Summary\n\nThe second version.\n")
	requireUnwritten("after the second version")
	firstOwed, due := owedRow(t, database, key)
	if !due {
		t.Errorf("after the second version %s is owed its text but not due", key)
	}
	addVersion(t, database.Pool, spec, 3, "## Summary\n\nThe third version.\n")
	requireUnwritten("after the third version")
	if owedAt, _ := owedRow(t, database, key); !owedAt.After(firstOwed) {
		t.Errorf("the third version left owed_at at %v, want it past the second version's %v", owedAt, firstOwed)
	}

	before, err := store.MigrationText(20261209083726)
	if err != nil {
		t.Fatalf("read the trigger's body before 20261209213003: %v", err)
	}
	mustExec(t, database.Pool, before)
	addVersion(t, database.Pool, spec, 4, "## Summary\n\nThe fourth version.\n")
	if gotXmin, _ := issueRowVersion(t, database, key); gotXmin == xmin {
		t.Fatalf("control: under the body before 20261209213003 the fourth version left the row at xmin %s, so the reading cannot see a write", xmin)
	}
}

// The queue embeds an owed issue: one ProcessBatch builds the issue's title and spec, embeds that
// text, and writes the issue's row once, with that text, its hash, the vector and the configured
// identity, and clears the owed row. A single-version insert and one statement inserting eight
// versions each leave one owed entry and no immediate embedding write; the queue embeds only the
// newest text once, not once per version.
func TestTheQueueEmbedsAnOwedIssueWithOneWriteOfItsRow(t *testing.T) {
	t.Parallel()
	for _, versions := range []int{1, 8} {
		t.Run(fmt.Sprintf("%d versions in one statement", versions), func(t *testing.T) {
			database := storetest.Open(t)
			const key, title, latest = "ONCE-1", "An issue the queue owes", "## Summary\n\nThe latest version.\n"
			seedIssue(t, database, "ONCE", key, title)
			spec := seedSpec(t, database.Pool, "ONCE", key, "## Summary\n\nThe first version.\n")
			embedder := newPlaceEmbedder(configuredIdentity)
			deps := Deps{Store: database, Embedder: embedder}
			drain(t, deps)
			writes := countEmbeddingsWrites(t, database)
			calls := len(embedder.calls)
			mustExec(t, database.Pool, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				select $1, n, case when n = $2::int then $3 else 'Draft ' || n end, '[]'
				from generate_series(2, $2::int) n`, spec, versions+1, latest)
			var owed int
			if err := database.Pool.QueryRow(t.Context(),
				`select count(*) from embeddings_issue_owed where issue_key = $1`, key).Scan(&owed); err != nil || owed != 1 {
				t.Fatalf("the insert left %d owed entries (%v), want one for its %d versions", owed, err, versions)
			}
			if got := writes(key); got != 0 {
				t.Fatalf("the version insert wrote the issue's embeddings row %d times, want none before the drain", got)
			}
			if got := len(embedder.calls) - calls; got != 0 {
				t.Fatalf("the version insert called the embedder %d times, want none before the drain", got)
			}

			processOnce(t, deps, 1)
			want := title + "\n\n" + latest
			if got := embedder.calls[calls:]; len(got) != 1 || !slices.Equal(got[0], []string{want}) {
				t.Errorf("the embedder was called with %q, want one call of the issue's title and newest spec", got)
			}
			if row := readCommittedIssueRow(t, database, key); row != (committedIssueRow{
				text: want, hashOfText: true, embeddedAtIt: true, model: configuredIdentity, vector: true, project: "ONCE", settled: true,
			}) {
				t.Errorf("the issue's row holds %+v, want the newest text embedded at its hash by %s", row, configuredIdentity)
			}
			if issueOwed(t, database, key) {
				t.Error("the issue is still owed its text once the queue wrote it")
			}
			if got := writes(key); got != 1 {
				t.Errorf("the queue wrote the issue's row %d times, want once", got)
			}
		})
	}
}

// An issue whose spec takes a version while the queue embeds its text stays owed: the queue writes
// the text it claimed, and leaves the owed row, whose owed_at the version moved, due; the next
// batch embeds the newer text and clears it.
func TestAnIssueOwedAgainWhileItsTextIsEmbeddedStaysOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key, title = "AGIN-1", "An issue edited mid-embed"
	const second, third = "## Summary\n\nThe second version.\n", "## Summary\n\nThe third version.\n"
	seedIssue(t, database, "AGIN", key, title)
	spec := seedSpec(t, database.Pool, "AGIN", key, "## Summary\n\nThe first version.\n")
	embedder := &hookEmbedder{placeEmbedder: newPlaceEmbedder(configuredIdentity)}
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, second)
	claimedOwedAt, _ := owedRow(t, database, key)
	embedder.hook = func() { addVersion(t, database.Pool, spec, 3, third) }

	processOnce(t, deps, 1)
	if row := readCommittedIssueRow(t, database, key); row.text != title+"\n\n"+second || !row.embeddedAtIt {
		t.Fatalf("after the first batch the issue's row holds %q (embedded at it %t), want the second version's text embedded", row.text, row.embeddedAtIt)
	}
	if !issueOwed(t, database, key) {
		t.Fatal("the third version, written while the second's text was embedded, left the issue owed nothing")
	}
	if owedAt, due := owedRow(t, database, key); !owedAt.After(claimedOwedAt) || !due {
		t.Errorf("the owed row has owed_at %v (due %t), want past the claimed %v and due", owedAt, due, claimedOwedAt)
	}

	processOnce(t, deps, 1)
	if row := readCommittedIssueRow(t, database, key); row.text != title+"\n\n"+third || !row.embeddedAtIt || !row.hashOfText {
		t.Errorf("after the second batch the issue's row holds %+v, want the third version's text embedded at its hash", row)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is still owed its text once the queue wrote the third version's")
	}
}

// Catch-up: specs edited while no process reads embeddings_issue_owed, as while the release before
// 20261209213003 serves alone, leave their issues owed and their rows at the text they were
// embedded at, and the scan loop's due time (nextPendingDue) names them. Once a queue of this
// release runs, it embeds each issue at its text, one row a statement, clears every owed row, and
// leaves nothing due.
func TestIssuesOwedWithNoQueueRunningAreEmbeddedOnceItRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const issues = 5
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	specs := make([]string, issues)
	for i := range issues {
		key := fmt.Sprintf("CTCH-%d", i+1)
		seedIssue(t, database, "CTCH", key, "Issue "+key)
		specs[i] = seedSpec(t, database.Pool, "CTCH", key, "## Summary\n\nThe first version.\n")
	}
	drain(t, deps)
	for i, spec := range specs {
		addVersion(t, database.Pool, spec, 2, fmt.Sprintf("## Summary\n\nThe version written while no queue ran, %d.\n", i+1))
	}
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings_issue_owed`).Scan(&owed); err != nil || owed != issues {
		t.Fatalf("%d issues are owed their text (%v), want all %d", owed, err, issues)
	}
	var due *time.Time
	if err := database.Pool.QueryRow(ctx, nextPendingDue).Scan(&due); err != nil || due == nil {
		t.Fatalf("with every issue owed and no row pending the next due time is %v (%v), want one", due, err)
	}

	drain(t, deps)
	for i := range issues {
		key := fmt.Sprintf("CTCH-%d", i+1)
		want := fmt.Sprintf("Issue %s\n\n## Summary\n\nThe version written while no queue ran, %d.\n", key, i+1)
		if row := readCommittedIssueRow(t, database, key); row.text != want || !row.hashOfText || !row.embeddedAtIt || row.model != configuredIdentity {
			t.Errorf("%s's row holds %+v, want %q embedded at its hash by %s", key, row, want, configuredIdentity)
		}
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings_issue_owed`).Scan(&owed); err != nil || owed != 0 {
		t.Errorf("%d issues are still owed their text (%v), want none", owed, err)
	}
	if err := database.Pool.QueryRow(ctx, nextPendingDue).Scan(&due); err != nil || due != nil {
		t.Errorf("once every owed issue is embedded the next due time is %v (%v), want none", due, err)
	}
}

// An owed issue with no embeddings row - written before the trigger existed, or with it off, or
// whose row was deleted - gets one from the queue: its text, its hash, the vector, the configured
// identity and the issue's project, as embeddings_enqueue and the commit would leave it.
func TestAnOwedIssueWithNoEmbeddingsRowGetsOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key, title, spec = "NROW-1", "An issue the queue holds no row of", "## Summary\n\nIts spec.\n"
	seedIssue(t, database, "NROW", key, title)
	mustExec(t, database.Pool, `delete from embeddings where kind = 'issue' and id = $1`, key)
	var document string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'NROW', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`, key).Scan(&document); err != nil {
		t.Fatalf("seed the primary document of %s: %v", key, err)
	}
	addVersion(t, database.Pool, document, 1, spec)
	if rows := embeddingsRows(t, database); rows != 0 || !issueOwed(t, database, key) {
		t.Fatalf("after the spec's version embeddings holds %d rows and the issue is owed %t, want no row and owed", rows, issueOwed(t, database, key))
	}

	processOnce(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}, 1)
	if row := readCommittedIssueRow(t, database, key); row != (committedIssueRow{
		text: title + "\n\n" + spec, hashOfText: true, embeddedAtIt: true, model: configuredIdentity, vector: true, project: "NROW", settled: true,
	}) {
		t.Errorf("the row the queue added holds %+v, want the issue's text embedded at its hash by %s, in project NROW", row, configuredIdentity)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is still owed its text once the queue gave it a row")
	}
}

// An owed issue whose row already holds its text - a version that wrote the markdown the spec held
// - is cleared by the claim alone: no model call and no write of the row, as embeddings_enqueue
// writes nothing for a text a row already holds. The batch counts it settled.
func TestAnOwedIssueWhoseRowHoldsItsTextIsClearedWithNoWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key, markdown = "SAME-1", "## Summary\n\nThe one text.\n"
	seedIssue(t, database, "SAME", key, "An issue saved again as it was")
	spec := seedSpec(t, database.Pool, "SAME", key, markdown)
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, markdown)
	xmin, ctid := issueRowVersion(t, database, key)
	calls := len(embedder.calls)

	processOnce(t, deps, 1)
	if got := len(embedder.calls) - calls; got != 0 {
		t.Errorf("the embedder was called %d times, want none", got)
	}
	if gotXmin, gotCtid := issueRowVersion(t, database, key); gotXmin != xmin || gotCtid != ctid {
		t.Errorf("the issue's row moved from xmin %s ctid %s to xmin %s ctid %s, want it unwritten", xmin, ctid, gotXmin, gotCtid)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is still owed a text its row holds")
	}
}

// An owed issue whose text has nothing to embed - a blank title and a blank spec - is settled with
// no model call, as a pending row with such a text is: its row takes the text, no vector, and the
// configured identity, embedded at its hash.
func TestAnOwedIssueWithNothingToEmbedIsSettledWithNoCall(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key = "BLKO-1"
	seedIssue(t, database, "BLKO", key, " ")
	spec := seedSpec(t, database.Pool, "BLKO", key, "A spec under a blank title")
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, " \n\t ")
	calls := len(embedder.calls)

	processOnce(t, deps, 1)
	if got := len(embedder.calls) - calls; got != 0 {
		t.Errorf("the embedder was called %d times, want none", got)
	}
	var text, model string
	var vector, embeddedAtIt bool
	if err := database.Pool.QueryRow(context.Background(), `
		select text_snapshot, embedding is not null, embedded_hash = content_hash and content_hash = `+contentHash("text_snapshot")+`, coalesce(model, '')
		from embeddings where kind = 'issue' and id = $1`, key).Scan(&text, &vector, &embeddedAtIt, &model); err != nil {
		t.Fatalf("read the settled row: %v", err)
	}
	if text != " " || vector || !embeddedAtIt || model != configuredIdentity {
		t.Errorf("the row holds %q (vector %t, embedded at its hash %t, model %q), want the blank title settled with no vector by %s", text, vector, embeddedAtIt, model, configuredIdentity)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is still owed its text once the queue settled it")
	}
}

// An owed issue whose embed call fails waits in its own row: the retry writes the issue's text and
// hash to the row with the retry's state, keeping the vector of the text it was embedded at, which
// meaning search still reads, and clears the owed row; a later batch embeds the row as a pending
// row.
func TestAnOwedIssueWhoseEmbedFailsWaitsInItsRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key, title, second = "FAIL-1", "An issue whose embed is throttled", "## Summary\n\nThe second version.\n"
	seedIssue(t, database, "FAIL", key, title)
	spec := seedSpec(t, database.Pool, "FAIL", key, "## Summary\n\nThe first version.\n")
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, second)

	throttled := Deps{Store: database, Embedder: identityEmbedder{
		Embedder: &throttleThenSucceedEmbedder{inner: newPlaceEmbedder(configuredIdentity), throttleFor: 1},
		identity: configuredIdentity,
	}}
	succeeded, failed, blocked, wasThrottled, err := ProcessBatch(context.Background(), throttled)
	if err != nil || succeeded != 0 || failed != 1 || blocked || !wasThrottled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want the one owed issue throttled and sent back", succeeded, failed, blocked, wasThrottled, err)
	}
	want := title + "\n\n" + second
	var text string
	var hashOfText, pending, vector, later bool
	var attempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select text_snapshot, content_hash = `+contentHash("text_snapshot")+`, embedded_hash is distinct from content_hash,
		       embedding is not null, attempt_count, next_attempt_at > now()
		from embeddings where kind = 'issue' and id = $1`, key).Scan(&text, &hashOfText, &pending, &vector, &attempts, &later); err != nil {
		t.Fatalf("read the issue's row after the throttle: %v", err)
	}
	if text != want || !hashOfText || !pending || !vector || attempts != 1 || !later {
		t.Errorf("after the throttle the row holds %q (its hash %t, pending %t, vector %t, attempts %d, due later %t), want the new text pending with the old vector, one attempt and a later retry",
			text, hashOfText, pending, vector, attempts, later)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is still owed its text once its retry wrote it to its row")
	}

	forceEligible(t, database, "issue", key)
	processOnce(t, deps, 1)
	if row := readCommittedIssueRow(t, database, key); row.text != want || !row.embeddedAtIt || !row.settled {
		t.Errorf("after the retry the row holds %+v, want the new text embedded", row)
	}
}

// An owed write leaves the copy of the issue's vector into its project's partition of
// meaning_vectors to the owner repair: each text embeds as a vector of its own, and once the queue
// has written the owed issue's new text, its row holds the new text's vector while the partition's
// copy still holds the earlier text's, and the owner repair queue names the issue. The repair then
// writes the copy, which holds the row's vector and model.
func TestAnOwedWriteLeavesItsMeaningCopyToTheOwnerRepair(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key = "OCPY-1"
	seedIssue(t, database, "OCPY", key, "An issue whose copy the repair writes")
	spec := seedSpec(t, database.Pool, "OCPY", key, "## Summary\n\nThe first version.\n")
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	texts := 0
	deps := Deps{Store: database, Embedder: &fakeEmbedder{vector: func(string) []float32 {
		texts++
		vector := oneVector()
		vector[0] = float32(texts + 1)
		return vector
	}}}
	drain(t, deps)
	copies := func() (copies, current, queued int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from meaning_vectors where kind = 'issue' and id = $1),
			       (select count(*) from meaning_vectors m join embeddings e on e.kind = m.kind and e.id = m.id
			         where m.kind = 'issue' and m.id = $1
			           and (m.model, m.embedding) is not distinct from (e.model, e.embedding::halfvec(1536))),
			       (select count(*) from meaning_vectors_owner_repairs where kind = 'issue' and owner_id = $1)`, key).
			Scan(&copies, &current, &queued); err != nil {
			t.Fatal(err)
		}
		return copies, current, queued
	}
	if copies, current, _ := copies(); copies != 1 || current != 1 {
		t.Fatalf("once embedded %s has %d meaning copies, %d of them its row's vector; want its one", key, copies, current)
	}
	addVersion(t, database.Pool, spec, 2, "## Summary\n\nThe second, longer version.\n")
	processOnce(t, deps, 1)
	if issueOwed(t, database, key) {
		t.Fatalf("%s is still owed its text once the queue wrote it", key)
	}
	if copies, current, queued := copies(); copies != 1 || current != 0 || queued == 0 {
		t.Fatalf("once its owed text was written %s has %d meaning copies, %d of them its row's vector, and %d owner repairs queued; want the earlier text's copy and the repair queued",
			key, copies, current, queued)
	}
	if _, err := store.RepairMeaningVectorOwners(ctx, database.Pool, 20, store.DefaultMeaningVectorOwnerRepairCopies); err != nil {
		t.Fatalf("the owner repair: %v", err)
	}
	if copies, current, queued := copies(); copies != 1 || current != 1 || queued != 0 {
		t.Errorf("after the owner repair %s has %d meaning copies, %d of them its row's vector, and %d owner repairs queued; want its row's vector copied and none queued",
			key, copies, current, queued)
	}
}

// identityEmbedder answers identity for an embedder of another one, so a fake of this file that
// carries Bedrock's identity embeds as the identity the coverage tests configure.
type identityEmbedder struct {
	embed.Embedder
	identity string
}

func (e identityEmbedder) Identity() string { return e.identity }

// A renewal of the claim on an owed issue pushes its owed row's next_attempt_at claimWindow past
// the database's clock, and leaves alone an owed row a version moved since the claim, which that
// version made due at once.
func TestARenewalKeepsTheClaimOnAnOwedIssueUntilAVersionMovesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key = "RNWO-1"
	seedIssue(t, database, "RNWO", key, "An issue whose claim is renewed")
	spec := seedSpec(t, database.Pool, "RNWO", key, "## Summary\n\nThe first version.\n")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	// The queue's clock, on which the renewal reads the claim's age: the test moves it on by the
	// renewal's interval rather than dating the claim back.
	queueClock := clocktest.Held()
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity), Clock: queueClock}
	addVersion(t, database.Pool, spec, 2, "## Summary\n\nThe second version.\n")
	claimed, settled, err := scanPending(ctx, deps)
	if err != nil || settled != 0 || len(claimed) != 1 || !claimed[0].owed || claimed[0].id != key {
		t.Fatalf("scanPending = %+v, %d settled, %v; want %s's owed row claimed alone", claimed, settled, err, key)
	}
	nextAttempt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := database.Pool.QueryRow(ctx, `select next_attempt_at from embeddings_issue_owed where issue_key = $1`, key).Scan(&at); err != nil {
			t.Fatalf("read the owed row's next_attempt_at: %v", err)
		}
		return at
	}

	renewal := newClaimRenewal(deps, claimed, queueClock.Now())
	queueClock.Advance(renewClaimInterval)
	before := databaseNow(t, database)
	renewal.renew(ctx, 0)
	if at := nextAttempt(); at.Before(before.Add(claimWindow)) {
		t.Errorf("after the renewal the owed row is due at %v, want at least claimWindow past %v", at, before)
	}

	addVersion(t, database.Pool, spec, 3, "## Summary\n\nThe third version.\n")
	movedTo := nextAttempt()
	queueClock.Advance(renewClaimInterval)
	renewal.renew(ctx, 0)
	if at := nextAttempt(); !at.Equal(movedTo) {
		t.Errorf("a renewal after the third version moved the owed row's next_attempt_at from %v to %v, want it left due", movedTo, at)
	}
}

// An owed issue counts as an item without a current vector, as a pending one did, and as the
// trigger's embeddings_enqueue left it: alive, and waiting since its spec changed, not since its row
// last waited. Of two issues embedded and then edited, one whose row last waited three days ago
// and one whose row died at an older text, the report counts both lacking, neither failed, and the
// oldest lacking age is the edits', not three days. Once the queue writes their texts both are
// current, and the report answers what main's statements answer.
func TestAnOwedIssueCountsAsLackingSinceItsSpecChanged(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	seedIssue(t, database, "LACK", "LACK-1", "An issue embedded three days ago")
	waited := seedSpec(t, database.Pool, "LACK", "LACK-1", "## Summary\n\nThe first version.\n")
	seedIssue(t, database, "LACK", "LACK-2", "An issue whose row died at an older text")
	died := seedSpec(t, database.Pool, "LACK", "LACK-2", "## Summary\n\nThe first version.\n")
	drain(t, deps)
	updateRow(t, database.Pool, "issue", "LACK-1", `pending_since = now() - interval '3 days'`)
	updateRow(t, database.Pool, "issue", "LACK-2",
		`embedded_hash = 'an older text', dead = true, confirmed_failures = 10, dead_model = $3, pending_since = now() - interval '3 days'`, configuredIdentity)
	fillCounts(t, database)
	requireMainsAnswer(t, database, "before the edits")
	if _, current, lacking, failed, _ := coverage(t, database, configuredIdentity); current != 1 || lacking != 0 || failed != 1 {
		t.Fatalf("before the edits the report counts %d current, %d lacking, %d failed, want 1, 0 and 1", current, lacking, failed)
	}

	addVersion(t, database.Pool, waited, 2, "## Summary\n\nA new version.\n")
	addVersion(t, database.Pool, died, 2, "## Summary\n\nA new version.\n")
	items, current, lacking, failed, oldest := coverage(t, database, configuredIdentity)
	if items != 2 || current != 0 || lacking != 2 || failed != 0 {
		t.Errorf("with both issues owed the report counts %d items, %d current, %d lacking, %d failed, want 2, 0, 2 and 0", items, current, lacking, failed)
	}
	if oldest == nil || *oldest >= int64(time.Hour/time.Second) {
		t.Errorf("with both issues owed the oldest lacking age is %v seconds, want the edits' few, not their rows' three days", oldest)
	}

	drain(t, deps)
	if items, current, lacking, failed, oldest := coverage(t, database, configuredIdentity); items != 2 || current != 2 || lacking != 0 || failed != 0 || oldest != nil {
		t.Errorf("once the queue wrote both texts the report counts %d items, %d current, %d lacking, %d failed, oldest %v, want 2 current", items, current, lacking, failed, oldest)
	}
	requireMainsAnswer(t, database, "once the queue wrote both texts")
}

// The owed write writes no row another write changed since the claim: a title edit that lands
// while the claimed text is out to the model service rewrites the issue's row with a text at least
// as new (its trigger builds the title and the spec the claim read), so the write leaves that row,
// as the commit of a pending row whose text changed does, and the owed row with it. The batch
// counts the issue unwritten. Once the owed row's claim lapses, the next claim finds the issue's
// row holding its text and clears it, and the title edit's text is embedded as a pending row.
func TestAnOwedWriteLeavesARowAWriteChangedSinceTheClaim(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key, title = "RACE-1", "An issue retitled mid-embed"
	seedIssue(t, database, "RACE", key, title)
	spec := seedSpec(t, database.Pool, "RACE", key, "## Summary\n\nThe first version.\n")
	embedder := &hookEmbedder{placeEmbedder: newPlaceEmbedder(configuredIdentity)}
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, "## Summary\n\nThe second version.\n")
	embedder.hook = func() { mustExec(t, database.Pool, `update issues set title = 'Retitled' where key = $1`, key) }

	succeeded, failed, blocked, throttled, err := ProcessBatch(ctx, deps)
	if err != nil || succeeded != 0 || failed != 1 || blocked || throttled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want the owed write to find its row changed, write nothing and count it unwritten", succeeded, failed, blocked, throttled, err)
	}
	want := "Retitled\n\n## Summary\n\nThe second version.\n"
	if text, pending := issueRow(t, database, key); text != want || !pending {
		t.Errorf("the issue's row holds %q (pending %t), want the title edit's text, pending", text, pending)
	}
	if !issueOwed(t, database, key) {
		t.Error("the owed write cleared an owed row whose issue's row it did not write")
	}
	// The claim's lapse, staged rather than waited out.
	mustExec(t, database.Pool, `update embeddings_issue_owed set next_attempt_at = now() where issue_key = $1`, key)
	drain(t, deps)
	if row := readCommittedIssueRow(t, database, key); row.text != want || !row.embeddedAtIt {
		t.Errorf("once drained the row holds %+v, want the title edit's text embedded", row)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is still owed a text its row holds once drained")
	}
}

// A spec that goes back to the text the issue's row holds while a claimed text is out to the model
// service keeps that claimed text off the row: another process's scan finds the row holding the
// issue's text again and deletes the owed row, and the older claim's write, finding no owed row,
// writes nothing and counts the issue unwritten. The row holds the issue's text, and nothing is
// owed because nothing needs to be.
func TestASpecThatGoesBackKeepsAnOlderClaimsTextOffTheRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key, title = "BACK-1", "An issue whose spec goes back mid-embed"
	const first, second = "## Summary\n\nThe first version.\n", "## Summary\n\nThe second version.\n"
	seedIssue(t, database, "BACK", key, title)
	spec := seedSpec(t, database.Pool, "BACK", key, first)
	embedder := &hookEmbedder{placeEmbedder: newPlaceEmbedder(configuredIdentity)}
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, second)
	other := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	embedder.hook = func() {
		addVersion(t, database.Pool, spec, 3, first)
		if claimed, settled, err := scanPending(ctx, other); err != nil || len(claimed) != 0 || settled != 1 {
			t.Errorf("another process's scan = %d claimed, %d settled, %v; want the owed row deleted, its issue's row holding its text, and nothing claimed", len(claimed), settled, err)
		}
	}

	succeeded, failed, blocked, throttled, err := ProcessBatch(ctx, deps)
	if err != nil || succeeded != 0 || failed != 1 || blocked || throttled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want the owed write to find no owed row, write nothing and count it unwritten", succeeded, failed, blocked, throttled, err)
	}
	if row := readCommittedIssueRow(t, database, key); row.text != title+"\n\n"+first || !row.hashOfText || !row.embeddedAtIt {
		t.Errorf("the issue's row holds %+v, want the first version's text, which the spec went back to, embedded at its hash", row)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is owed a text its row holds")
	}
}

// claimPauseLock is the advisory lock key a paused claim (pausedClaimDeps) waits on.
const claimPauseLock = 287802

// pausedClaimDeps answers Deps whose connections, through a search_path of their own, resolve
// now() to embedqueue_pause.now(), a function it adds to the test's own database: it waits for the
// advisory lock claimPauseLock, which a test holds with holdClaimPause, and then answers
// pg_catalog.now(). A queue statement run on such a connection takes its snapshot as any
// statement does and then waits at its first now(), before it reads or locks a row through that
// call's row. Every other connection, the database's own pool among them, resolves now() in
// pg_catalog as ever, so the queue's other statements and the test's writes run as they would.
func pausedClaimDeps(t *testing.T, database *store.Store) Deps {
	t.Helper()
	mustExec(t, database.Pool, `create schema embedqueue_pause`)
	mustExec(t, database.Pool, fmt.Sprintf(`
		create function embedqueue_pause.now() returns timestamptz language plpgsql volatile as $$
		begin
			perform pg_catalog.pg_advisory_lock_shared(%[1]d);
			perform pg_catalog.pg_advisory_unlock_shared(%[1]d);
			return pg_catalog.now();
		end $$`, claimPauseLock))
	config := database.Pool.Config()
	params := maps.Clone(config.ConnConfig.RuntimeParams)
	if params == nil {
		params = map[string]string{}
	}
	params["search_path"] = "embedqueue_pause, pg_catalog, public"
	config.ConnConfig.RuntimeParams = params
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the paused claim's pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return Deps{Store: &store.Store{Pool: store.NewPool(pool)}, Embedder: newPlaceEmbedder(configuredIdentity)}
}

// holdClaimPause holds claimPauseLock in a transaction of its own, so a statement of
// pausedClaimDeps waits at its first now(), and answers the function that ends that transaction.
// The test's cleanup ends it too.
func holdClaimPause(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pause's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, claimPauseLock); err != nil {
		t.Fatalf("hold the pause: %v", err)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("end the pause: %v", err)
		}
	}
}

// waitForPausedClaim waits until a statement of pausedClaimDeps waits for claimPauseLock in the
// test's database: its snapshot is taken, and it has locked no row.
func waitForPausedClaim(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Eventually(t, "the paused claim to wait for the pause's advisory lock", func() bool {
		var waiting bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (
				select 1 from pg_locks
				where locktype = 'advisory' and not granted and classid = 0 and objid = $1 and objsubid = 1
				  and database = (select oid from pg_database where datname = current_database()))`, claimPauseLock).Scan(&waiting); err != nil {
			t.Fatalf("read the advisory lock waits: %v", err)
		}
		return waiting
	})
}

// An owed write that commits after a claim's snapshot and before the claim locks the owed row
// leaves the issue owed. The schedule, run on real PostgreSQL in READ COMMITTED: worker A claims
// the second version's text (H1) while the issue's row holds the first's (H0); while that text is
// out to the model service the spec goes back to the first version, which owes the issue again;
// worker B's claim statement takes its snapshot, in which the row holds H0 and the spec's text is
// H0, and pauses before its first row lock (pausedClaimDeps); A's write commits H1, since the
// owed row still exists; B then goes on. Judged at its snapshot alone B would delete the owed row,
// the row holding the text the spec holds, and leave H1 on the row with nothing owed. B must read
// the row at A's committed H1, which is not the snapshot's, and leave the owed row due; the next
// drain embeds the first version's text again.
func TestAnOwedWriteCommittedAfterAClaimsSnapshotLeavesTheIssueOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key, title = "SNAP-1", "An issue written while a claim waits"
	const first, second = "## Summary\n\nThe first version.\n", "## Summary\n\nThe second version.\n"
	seedIssue(t, database, "SNAP", key, title)
	spec := seedSpec(t, database.Pool, "SNAP", key, first)
	embedder := &hookEmbedder{placeEmbedder: newPlaceEmbedder(configuredIdentity)}
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, second)
	paused := pausedClaimDeps(t, database)
	release := holdClaimPause(t, database)

	type claimResult struct {
		owed, blank []pendingRow
		cleared     int
		err         error
	}
	results := make(chan claimResult, 1)
	embedder.hook = func() {
		addVersion(t, database.Pool, spec, 3, first)
		go func() {
			var r claimResult
			r.owed, r.blank, r.cleared, r.err = claimOwed(ctx, paused, 10, claimEnd{owedAt: claimFarEnd})
			results <- r
		}()
		waitForPausedClaim(t, database)
	}
	processOnce(t, deps, 1)
	if row := readCommittedIssueRow(t, database, key); row.text != title+"\n\n"+second {
		t.Fatalf("A's write left the row holding %q, want the second version's text", row.text)
	}
	release()
	b := testwait.Receive(t, "the paused claim to end", results)
	if b.err != nil || b.cleared != 0 || len(b.owed) != 0 || len(b.blank) != 0 {
		t.Errorf("the paused claim = %d owed, %d blank, %d cleared, %v; want the owed row left, neither claimed nor deleted", len(b.owed), len(b.blank), b.cleared, b.err)
	}
	if !issueOwed(t, database, key) {
		t.Fatalf("the claim deleted the owed row of an issue whose row holds the second version's text and whose spec is the first's")
	}
	drain(t, deps)
	if row := readCommittedIssueRow(t, database, key); row.text != title+"\n\n"+first || !row.hashOfText || !row.embeddedAtIt {
		t.Errorf("once drained the row holds %+v, want the first version's text embedded at its hash", row)
	}
	if issueOwed(t, database, key) {
		t.Error("the issue is owed a text its row holds once drained")
	}
}

// An owed write holds its issue's owed row FOR KEY SHARE: a version insert's upsert of that row
// does not wait for it, and moves owed_at and makes the row due as ever, while a claim skips the
// row, the version's new one included, rather than deleting it under the write. A transaction
// that takes the same lock stands in for the write; the version insert runs under a lock_timeout,
// so a wait fails the test rather than hanging it. Once the holder ends, the next scan claims the
// issue.
func TestAnOwedWritesLockStopsAClaimAndNotAVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key = "KSHR-1"
	seedIssue(t, database, "KSHR", key, "An issue whose owed row a write holds")
	spec := seedSpec(t, database.Pool, "KSHR", key, "## Summary\n\nThe first version.\n")
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, "## Summary\n\nThe second version.\n")
	before, _ := owedRow(t, database, key)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select 1 from embeddings_issue_owed where issue_key = $1 for key share`, key); err != nil {
		t.Fatalf("hold the owed row: %v", err)
	}

	version, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version insert: %v", err)
	}
	defer func() { _ = version.Rollback(context.Background()) }()
	mustExec(t, version, `set local lock_timeout = '5s'`)
	mustExec(t, version, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 3, $2, '[]')`, spec, "## Summary\n\nThe third version.\n")
	if err := version.Commit(ctx); err != nil {
		t.Fatalf("commit the version insert beside the held owed row: %v", err)
	}
	if owedAt, due := owedRow(t, database, key); !owedAt.After(before) || !due {
		t.Errorf("after the version the owed row has owed_at %v (due %t), want past %v and due", owedAt, due, before)
	}
	if claimed, settled, err := scanPending(ctx, deps); err != nil || len(claimed) != 0 || settled != 0 {
		t.Errorf("with the owed row held scanPending = %d claimed, %d settled, %v; want the row skipped", len(claimed), settled, err)
	}
	if !issueOwed(t, database, key) {
		t.Fatal("a claim deleted an owed row a write held")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the holder: %v", err)
	}
	if claimed, _, err := scanPending(ctx, deps); err != nil || len(claimed) != 1 || claimed[0].id != key {
		t.Errorf("once the holder ended scanPending claimed %d rows (%v), want the owed issue", len(claimed), err)
	}
}

// A claim of an owed issue never waits on a lock of the issue's embeddings row: a row a pending
// claim holds FOR UPDATE leaves the owed row neither claimed nor deleted, and due, rather than
// holding the owed row, and a version insert behind it, until the pending claim ends. Once the
// holder ends, the next scan claims the issue.
func TestAnOwedClaimSkipsAnIssueWhoseRowAClaimHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key = "EHLD-1"
	seedIssue(t, database, "EHLD", key, "An issue whose row a claim holds")
	spec := seedSpec(t, database.Pool, "EHLD", key, "## Summary\n\nThe first version.\n")
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	drain(t, deps)
	addVersion(t, database.Pool, spec, 2, "## Summary\n\nThe second version.\n")
	release := holdRows(t, database, `select 1 from embeddings where kind = 'issue' and id = $1`, key)

	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if claimed, settled, err := scanPending(bounded, deps); err != nil || len(claimed) != 0 || settled != 0 {
		t.Errorf("with the issue's row held scanPending = %d claimed, %d settled, %v; want the owed row left", len(claimed), settled, err)
	}
	if _, due := owedRow(t, database, key); !due {
		t.Error("the skipped owed row is not due")
	}
	release()
	if claimed, _, err := scanPending(ctx, deps); err != nil || len(claimed) != 1 || claimed[0].id != key {
		t.Errorf("once the holder ended scanPending claimed %d rows (%v), want the owed issue", len(claimed), err)
	}
}

// orderingFixture is an owed issue, embedded and then given a spec version, and count pending
// comment windows with no vector, each a row scanPending claims in one statement; owedWaited and
// windowsWaited are how long before the database's now() the owed row and every window fall due.
// It answers the owed issue's key and the windows' ids in key order.
func orderingFixture(t *testing.T, database *store.Store, count int, owedWaited, windowsWaited string) (key string, windows []string) {
	t.Helper()
	key = "ORDR-1"
	seedIssue(t, database, "ORDR", key, "An issue whose spec waits in the batch order")
	spec := seedSpec(t, database.Pool, "ORDR", key, "## Summary\n\nThe first version.\n")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	addVersion(t, database.Pool, spec, 2, "## Summary\n\nThe second version.\n")
	mustExec(t, database.Pool, `update embeddings_issue_owed set next_attempt_at = now() - $2::interval where issue_key = $1`, key, owedWaited)
	mustExec(t, database.Pool, `
		select embeddings_enqueue_window('comment_block', 'comment/order-' || lpad(g::text, 4, '0') || '#b1', 'A window waiting ' || g, array['b1'])
		from generate_series(1, $1::int) g`, count)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = now() - $1::interval where kind = 'comment_block'`, windowsWaited)
	lowerPendingHead(t, database)
	rows, err := database.Pool.Query(context.Background(), `select id from embeddings where kind = 'comment_block' order by id`)
	if err != nil {
		t.Fatalf("read the windows: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read a window: %v", err)
		}
		windows = append(windows, id)
	}
	if err := rows.Err(); err != nil || len(windows) != count {
		t.Fatalf("staged %d windows (%v), want %d", len(windows), err, count)
	}
	return key, windows
}

// claimedSplit is what one scanPending claimed (splitClaim).
func claimedSplit(t *testing.T, deps Deps, key string) (owed bool, pending []string) {
	t.Helper()
	claimed, settled, err := scanPending(context.Background(), deps)
	if err != nil || settled != 0 {
		t.Fatalf("scanPending = %d claimed, %d settled, %v; want rows claimed and none settled", len(claimed), settled, err)
	}
	return splitClaim(t, claimed, key)
}

// splitClaim is what a claim took: whether it claimed the owed issue key, and the ids of the
// pending rows it claimed, in key order: an UPDATE's RETURNING answers its rows in no order.
func splitClaim(t *testing.T, claimed []pendingRow, key string) (owed bool, pending []string) {
	t.Helper()
	for _, row := range claimed {
		switch {
		case row.owed && row.id == key:
			owed = true
		case row.owed:
			t.Fatalf("the claim took an owed issue %s the fixture never owed", row.id)
		default:
			pending = append(pending, row.id)
		}
	}
	slices.Sort(pending)
	return owed, pending
}

// One queue of pending rows and owed issues is claimed oldest due first: an owed issue due an
// hour ago takes its place in a batch ahead of a full batch of pending rows due a minute ago, and
// the newest of those pending rows waits for the next batch in its stead.
func TestAnOlderOwedIssueTakesItsPlaceAheadOfAFullBatchOfNewerPendingRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	embedder := newPlaceEmbedder(configuredIdentity)
	limit := embedder.Limits().MaxBatchTexts
	key, windows := orderingFixture(t, database, limit, "1 hour", "1 minute")

	owed, pending := claimedSplit(t, Deps{Store: database, Embedder: embedder}, key)
	if !owed || !slices.Equal(pending, windows[:limit-1]) {
		t.Errorf("the batch claimed the owed issue %t and %d pending rows, want the owed issue and the %d oldest pending rows", owed, len(pending), limit-1)
	}
}

// The opposite order holds too: an owed issue due a minute ago waits behind a full batch of
// pending rows due an hour ago, and the next batch claims it.
func TestANewerOwedIssueWaitsBehindAFullBatchOfOlderPendingRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	embedder := newPlaceEmbedder(configuredIdentity)
	limit := embedder.Limits().MaxBatchTexts
	key, windows := orderingFixture(t, database, limit, "1 minute", "1 hour")
	deps := Deps{Store: database, Embedder: embedder}

	if owed, pending := claimedSplit(t, deps, key); owed || !slices.Equal(pending, windows) {
		t.Errorf("the first batch claimed the owed issue %t and %d pending rows, want the %d older pending rows alone", owed, len(pending), limit)
	}
	if owed, pending := claimedSplit(t, deps, key); !owed || len(pending) != 0 {
		t.Errorf("the second batch claimed the owed issue %t and %d pending rows, want the owed issue alone", owed, len(pending))
	}
}

// At one moment an owed issue comes before the pending rows due then, so the order is total: of a
// full batch of pending rows due at the owed issue's moment, the owed issue takes a place and the
// last pending row by key waits.
func TestAtOneMomentAnOwedIssueComesBeforeThePendingRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	embedder := newPlaceEmbedder(configuredIdentity)
	limit := embedder.Limits().MaxBatchTexts
	key, windows := orderingFixture(t, database, limit, "1 hour", "1 hour")
	mustExec(t, database.Pool, `
		update embeddings set next_attempt_at = (select next_attempt_at from embeddings_issue_owed where issue_key = $1)
		where kind = 'comment_block'`, key)

	owed, pending := claimedSplit(t, Deps{Store: database, Embedder: embedder}, key)
	if !owed || !slices.Equal(pending, windows[:limit-1]) {
		t.Errorf("the batch claimed the owed issue %t and %d pending rows, want the owed issue and the %d first pending rows by key", owed, len(pending), limit-1)
	}
}

// holdRows begins a transaction that locks every row selection names (a select of the rows of one
// table, to which it adds FOR UPDATE), as an open version insert holds an owed row and another
// process's claim statement holds the rows it claims, and answers the function that ends it. The
// test's cleanup ends it too.
func holdRows(t *testing.T, database *store.Store, selection string, args ...any) (release func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, selection+` for update`, args...); err != nil {
		t.Fatalf("hold the rows of %q: %v", selection, err)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("end the holder: %v", err)
		}
	}
}

// seedOwedIssues writes count issues of project HELD, each with a primary document of one version.
// It deletes each issue's embeddings row before its version, so the version owes an issue with no
// row, due waited before the database's now(). The owed issues are their only work and the queue
// gives each a row. It answers how many issues are owed their text.
func seedOwedIssues(t *testing.T, database *store.Store, count int, waited string) int {
	t.Helper()
	q := database.Pool
	mustExec(t, q, `insert into projects (key, name, default_assignee) values ('HELD', 'Test', 'alice') on conflict (key) do nothing`)
	mustExec(t, q, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'HELD-' || g, 'HELD', g, 'An owed issue ' || g, '{"kind":"user","id":"alice"}', 'A'
		from generate_series(1, $1::int) g`, count)
	mustExec(t, q, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select 'HELD-' || g, 'HELD', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::int) g`, count)
	mustExec(t, q, `delete from embeddings where kind = 'issue' and id like 'HELD-%'`)
	mustExec(t, q, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 1, 'The spec of ' || a.issue_key, '[]' from artifacts a where a.project_key = 'HELD'`)
	mustExec(t, q, `update embeddings_issue_owed set next_attempt_at = now() - $1::interval where issue_key like 'HELD-%'`, waited)
	var owed int
	if err := q.QueryRow(context.Background(), `select count(*) from embeddings_issue_owed where issue_key like 'HELD-%'`).Scan(&owed); err != nil {
		t.Fatalf("count the owed issues: %v", err)
	}
	return owed
}

// countEmbedded is how many rows of kind hold a vector at their content_hash.
func countEmbedded(t *testing.T, database *store.Store, kind string) int {
	t.Helper()
	var embedded int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from embeddings where kind = $1 and embedding is not null and embedded_hash = content_hash`, kind).Scan(&embedded); err != nil {
		t.Fatalf("count the embedded %s rows: %v", kind, err)
	}
	return embedded
}

// A full batch of older owed issues that other transactions hold - open version inserts, or another
// process's claim statement - leaves the batch to the newer pending rows available beside them, as
// one queue under FOR UPDATE SKIP LOCKED would: the queue embeds the pending rows while every owed
// row is held, and the owed issues once their holder ends.
func TestAHeldFullBatchOfOlderOwedIssuesLeavesTheBatchToNewerPendingRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	embedder := newPlaceEmbedder(configuredIdentity)
	limit := embedder.Limits().MaxBatchTexts
	deps := Deps{Store: database, Embedder: embedder}
	if owed := seedOwedIssues(t, database, limit, "1 hour"); owed != limit {
		t.Fatalf("%d issues are owed their text, want a full batch of %d", owed, limit)
	}
	mustExec(t, database.Pool, `
		select embeddings_enqueue_window('comment_block', 'comment/held-' || g || '#b1', 'A window beside held owed issues ' || g, array['b1'])
		from generate_series(1, 3) g`)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = now() - interval '1 minute' where kind = 'comment_block'`)
	release := holdRows(t, database, `select 1 from embeddings_issue_owed where issue_key like 'HELD-%'`)

	processOnce(t, deps, 3)
	if embedded := countEmbedded(t, database, "comment_block"); embedded != 3 {
		t.Errorf("with every owed row held the queue embedded %d of the 3 pending rows, want all 3", embedded)
	}
	release()
	drain(t, deps)
	if embedded := countEmbedded(t, database, issueKind); embedded != limit {
		t.Errorf("once the holder ended the queue embedded %d of the %d owed issues, want all", embedded, limit)
	}
}

// The reverse: a full batch of older pending rows that other transactions hold leaves the batch to
// a newer owed issue available beside them, which the queue embeds while every pending row is held;
// the pending rows follow once their holder ends.
func TestAHeldFullBatchOfOlderPendingRowsLeavesTheBatchToANewerOwedIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	embedder := newPlaceEmbedder(configuredIdentity)
	limit := embedder.Limits().MaxBatchTexts
	key, _ := orderingFixture(t, database, limit, "1 minute", "1 hour")
	deps := Deps{Store: database, Embedder: embedder}
	release := holdRows(t, database, `select 1 from embeddings where kind = 'comment_block'`)

	processOnce(t, deps, 1)
	if row := readCommittedIssueRow(t, database, key); row.text != "An issue whose spec waits in the batch order\n\n## Summary\n\nThe second version.\n" || !row.embeddedAtIt || issueOwed(t, database, key) {
		t.Errorf("with every pending row held the issue's row holds %+v and the issue is owed %t, want its new text embedded and nothing owed", row, issueOwed(t, database, key))
	}
	release()
	drain(t, deps)
	if embedded := countEmbedded(t, database, "comment_block"); embedded != limit {
		t.Errorf("once the holder ended the queue embedded %d of the %d pending rows, want all", embedded, limit)
	}
}

// Pending rows that come free between the read of the batch and its claim take no place the batch
// gave an owed issue. The owed issue is the oldest due row; a full batch of newer pending rows is
// held, and a full batch of still newer ones is free. The read of the batch, made while the held
// rows are held, gives it the owed issue and the oldest free pending rows but one; the holder then
// ends before the claim, and the claim takes the owed issue and as many pending rows as the batch
// gave them, the oldest of them, now free, rather than a full batch of pending rows.
func TestPendingRowsFreedBeforeTheClaimTakeNoPlaceOfAnOlderOwedIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	embedder := newPlaceEmbedder(configuredIdentity)
	limit := embedder.Limits().MaxBatchTexts
	key, windows := orderingFixture(t, database, 2*limit, "1 hour", "1 minute")
	deps := Deps{Store: database, Embedder: embedder}
	release := holdRows(t, database, `select 1 from embeddings where kind = 'comment_block' and id = any($1)`, windows[:limit])

	end, err := claimBound(ctx, deps, limit)
	if err != nil {
		t.Fatalf("read the batch: %v", err)
	}
	if end.owedRows != 1 || end.pendingRows != limit-1 {
		t.Fatalf("the batch holds %d owed issues and %d pending rows, want the owed issue and %d pending rows", end.owedRows, end.pendingRows, limit-1)
	}
	release()
	claimed, settled, err := claimUpTo(ctx, deps, end)
	if err != nil || settled != 0 {
		t.Fatalf("claimUpTo = %d claimed, %d settled, %v; want rows claimed and none settled", len(claimed), settled, err)
	}
	if owed, pending := splitClaim(t, claimed, key); !owed || !slices.Equal(pending, windows[:limit-1]) {
		t.Errorf("the claim took the owed issue %t and %d pending rows, want the owed issue and the %d oldest pending rows", owed, len(pending), limit-1)
	}
}

// A created issue's pending snapshot is its full title and spec before the first model call.
// The issue insert initially queues the title alone; the spec version must replace that
// vectorless snapshot, not send both the stale title and the full text to the model. Insert one
// version or eight in the create's transaction, without seedSpec's explicit enqueueOwedText.
func TestACreatedIssueEmbedsItsFullTextWithoutAStaleTitleInput(t *testing.T) {
	t.Parallel()
	for _, versions := range []int{1, 8} {
		t.Run(fmt.Sprintf("%d versions", versions), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			const project, key, title = "FRESH", "FRESH-1", "Chart the reef passages"
			const spec = "## Summary\n\nThe chart's notes.\n"
			want := title + "\n\n" + spec
			mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice')`, project)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the issue's create: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			mustExec(t, tx, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ($1, $2, 1, $3, '{"kind":"user","id":"alice"}', 'A')`, key, project, title)
			var document string
			if err := tx.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
				returning id::text`, key, project).Scan(&document); err != nil {
				t.Fatalf("create the primary document: %v", err)
			}
			mustExec(t, tx, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				select $1, n, case when n = $2::int then $3 else 'Draft ' || n end, '[]'
				from generate_series(1, $2::int) n`, document, versions, spec)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the issue's create: %v", err)
			}
			text, pending := issueRow(t, database, key)
			if text != want || !pending {
				t.Errorf("the created issue's pending snapshot is %q (pending %t), want its full title and spec %q", text, pending, want)
			}

			embedder := newPlaceEmbedder(configuredIdentity)
			drain(t, Deps{Store: database, Embedder: embedder})
			if len(embedder.calls) != 1 || !slices.Equal(embedder.calls[0], []string{want}) {
				t.Errorf("the created issue sent model inputs %q, want only its full title and spec once, with no stale-title input", embedder.calls)
			}
			if row := readCommittedIssueRow(t, database, key); row != (committedIssueRow{
				text: want, hashOfText: true, embeddedAtIt: true, model: configuredIdentity, vector: true, project: project, settled: true,
			}) {
				t.Errorf("the created issue's row holds %+v, want its full text's expected vector at its hash", row)
			}
			if issueOwed(t, database, key) {
				t.Error("the created issue is still owed its text after the drain")
			}
		})
	}
}

// A spec edit never waits for another session's embeddings-row lock, whether that row holds a
// vector or not. A held vectorless row uses the owed path too; once released, a later version can
// update it in place while the earlier owed row remains, and the drain embeds only the new text.
func TestASpecVersionSkipsAHeldVectorlessOrVectorBearingRow(t *testing.T) {
	t.Parallel()
	for _, vector := range []bool{false, true} {
		t.Run(fmt.Sprintf("vector %t", vector), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			const key, title = "FREE-1", "An issue whose embedding row is held"
			seedIssue(t, database, "FREE", key, title)
			document := seedSpec(t, database.Pool, "FREE", key, "The first spec.")
			deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
			if vector {
				drain(t, deps)
			}
			xmin, ctid := issueRowVersion(t, database, key)
			release := holdRows(t, database, `select 1 from embeddings where kind = 'issue' and id = $1`, key)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the spec edit: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			mustExec(t, tx, `set local lock_timeout = '2s'`)
			addVersion(t, tx, document, 2, "The spec beside the held row.")
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the spec beside the held row: %v", err)
			}
			if gotXmin, gotCtid := issueRowVersion(t, database, key); gotXmin != xmin || gotCtid != ctid {
				t.Errorf("the spec wrote the held row: xmin %s ctid %s became %s %s", xmin, ctid, gotXmin, gotCtid)
			}
			if !issueOwed(t, database, key) {
				t.Fatal("the spec beside the held row left the issue owed nothing")
			}
			if _, due := owedRow(t, database, key); !due {
				t.Error("the spec beside the held row left the issue not due")
			}
			release()
			addVersion(t, database.Pool, document, 3, "The newest spec after the holder.")
			drain(t, deps)
			want := title + "\n\nThe newest spec after the holder."
			if row := readCommittedIssueRow(t, database, key); row.text != want || !row.embeddedAtIt || !row.vector || issueOwed(t, database, key) {
				t.Errorf("after the drain the row holds %+v (owed %t), want the newest spec embedded and nothing owed", row, issueOwed(t, database, key))
			}
		})
	}
}

// A pending claim releases its row lock before the model call. A spec version can therefore
// update that vectorless row in place while its old input is in flight. The pending commit's
// content_hash guard must reject the old vector and leave the new text pending, as for a title
// edit in TestProcessBatchRefusesToMarkStaleContentEmbedded.
func TestASpecVersionLeavesAClaimedVectorlessRowPendingAtItsNewText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key, title = "CLMD-1", "An issue whose first vector is in flight"
	seedIssue(t, database, "CLMD", key, title)
	document := seedSpec(t, database.Pool, "CLMD", key, "The first spec.")
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	claimed, settled, err := scanPending(ctx, deps)
	if err != nil || settled != 0 || len(claimed) != 1 || claimed[0].owed {
		t.Fatalf("scanPending = %+v, %d settled, %v; want one pending claim", claimed, settled, err)
	}
	addVersion(t, database.Pool, document, 2, "The spec written during the model call.")
	written, permanent, err := commitEmbeddings(ctx, deps, claimed, [][]float32{oneVector()}, nil)
	if err != nil || written != 0 || len(permanent) != 0 {
		t.Fatalf("the old pending commit = %d written, %d permanent, %v; want it skipped", written, len(permanent), err)
	}
	want := title + "\n\nThe spec written during the model call."
	if text, pending := issueRow(t, database, key); text != want || !pending {
		t.Fatalf("after the stale commit the row holds %q (pending %t), want %q pending", text, pending, want)
	}
	processOnce(t, deps, 1)
	if row := readCommittedIssueRow(t, database, key); row.text != want || !row.embeddedAtIt || !row.vector {
		t.Errorf("after the next batch the row holds %+v, want the new text embedded", row)
	}
}
