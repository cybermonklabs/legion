package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The queue and the coverage pass of each vector set (dispatch://INFRA-5538, the plan's "Writers",
// and the check cc-next-set-queue): a live write reaches every live set and each set's queue
// embeds it at its own text and size, nothing of the embeddings store's set changes with no next
// set, and the background passes of two sets keep to their deployments' background shares.

// nextIdentity is a next embedder's identity: a deployment other than configuredIdentity's.
const nextIdentity = "azure:example.services.ai.azure.com/embed-v-5-0"

// nextDimension is a next set's size here: another size than the embeddings store's 1,536
// (embed.DefaultDimension), so a vector of the other set's size fails the set's commit.
const nextDimension = 1024

// setKey is one configured embedder as vectorsets.Register reads it.
func setKey(identity string, version itemblocks.TextVersion, dimension int) *vectorsets.Key {
	return &vectorsets.Key{Identity: identity, TextVersion: version, Dimension: dimension}
}

// registerSets registers current and next, next nil for none, as a process configured with them
// registers at boot, and answers the sets it registered. Until the settings of a next embedder
// exist, a next set reaches the queue as a Go value, as here.
func registerSets(t *testing.T, database *store.Store, current, next *vectorsets.Key) *vectorsets.State {
	t.Helper()
	return registeredSets(t, database, current, next).State()
}

// registeredSets is registerSets, answering the process's Sets themselves, as the counts loop and
// the coverage loop hold them (CountsDeps.Sets, Deps.Sets).
func registeredSets(t *testing.T, database *store.Store, current, next *vectorsets.Key) *vectorsets.Sets {
	t.Helper()
	sets, err := vectorsets.Register(context.Background(), database, vectorsets.Setup{Current: current, Next: next})
	if err != nil {
		t.Fatalf("register the vector sets: %v", err)
	}
	return sets
}

// sizedVectors is n healthy, identical vectors of dimension floats.
func sizedVectors(n, dimension int) [][]float32 {
	vectors := make([][]float32, n)
	for i := range vectors {
		vectors[i] = make([]float32, dimension)
		for j := range vectors[i] {
			vectors[i][j] = 1
		}
	}
	return vectors
}

// sizedEmbedder is placeEmbedder answering vectors of a size of its own, as a next embedder of
// another size than the embeddings store's does; it records every call as placeEmbedder does.
type sizedEmbedder struct {
	*placeEmbedder
	dimension int
}

func newSizedEmbedder(identity string, dimension int) *sizedEmbedder {
	return &sizedEmbedder{placeEmbedder: newPlaceEmbedder(identity), dimension: dimension}
}

func (e *sizedEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.calls = append(e.calls, append([]string(nil), texts...))
	return sizedVectors(len(texts), e.dimension), nil
}

// setRow is one row of embedding_set_rows: its text, whether it holds a vector of that text, and
// how many floats its vector holds (0 with none).
type setRow struct {
	text      string
	current   bool
	dimension int
}

// setRows is every row of set in embedding_set_rows, by kind/id.
func setRows(t *testing.T, database *store.Store, set vectorsets.Set) map[string]setRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind || '/' || id, text_snapshot, coalesce(embedding is not null and embedded_hash = content_hash, false),
		       coalesce(vector_dims(embedding), 0)
		from embedding_set_rows where set_id = $1`, set.ID)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", set, err)
	}
	read := map[string]setRow{}
	var key string
	var row setRow
	if _, err := pgx.ForEachRow(rows, []any{&key, &row.text, &row.current, &row.dimension}, func() error {
		read[key] = row
		return nil
	}); err != nil {
		t.Fatalf("read the rows of %s: %v", set, err)
	}
	return read
}

// newStoreRowsAndMarks counts the rows of embedding_set_rows and of embedding_windows_owed.
func newStoreRowsAndMarks(t *testing.T, database *store.Store) (rows, marks int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select (select count(*) from embedding_set_rows), (select count(*) from embedding_windows_owed)`).Scan(&rows, &marks); err != nil {
		t.Fatalf("count the new store's rows and marks: %v", err)
	}
	return rows, marks
}

// The row "no next set | live write | only the current set's rows change" of the plan's state
// table of a set's move. The current embedder's set is the embeddings store's, and the only set of
// the new store is one whose drop is recorded, which is no next set. A live write of every kind -
// an issue's insert and its retitle, each window kind's window through main's
// embeddings_enqueue_window, and a write that owes a comment its windows (windows_owed_at) - and
// the coverage pass and the queue of the current set then change the embeddings store's rows
// alone: every one is embedded at its current text under the configured identity, the retitled
// issue's at its new title, and no row of embedding_set_rows and no owed mark of the new store
// exists.
func TestWithNoNextSetALiveWriteChangesOnlyTheCurrentSetsRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
	mustExec(t, database.Pool, `update embedding_sets set dropped_at = now() where id = $1`, state.Next.ID)

	seeded := seedEveryKind(t, database.Pool, "NONX")
	mustExec(t, database.Pool, `
		insert into comment_block_state (comment_id, windows_owed_at)
		select id, now() from comments where issue_key = $1
		on conflict (comment_id) do update set windows_owed_at = excluded.windows_owed_at`, "NONX-1")
	const retitled = "Retitled while no next set is live"
	mustExec(t, database.Pool, `update issues set title = $1 where key = 'NONX-1'`, retitled)
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity), Set: *state.Current}
	cover(t, deps)
	drain(t, deps)

	if rows, marks := newStoreRowsAndMarks(t, database); rows != 0 || marks != 0 {
		t.Errorf("with no next set live, the new store holds %d rows and %d owed marks, want none", rows, marks)
	}
	rows := snapshotRows(t, database)
	if len(rows) != seeded {
		t.Errorf("the embeddings store holds %d rows, want the %d the writes made", len(rows), seeded)
	}
	for key, row := range rows {
		if row.embedding == "" || row.embeddedHash != row.contentHash || row.model != configuredIdentity {
			t.Errorf("%s: vector %t, embedded at its current text %t, model %q; want a vector of its current text by %q",
				key, row.embedding != "", row.embeddedHash == row.contentHash, row.model, configuredIdentity)
		}
	}
	if text, pending := issueRow(t, database, "NONX-1"); text != retitled || pending {
		t.Errorf("the retitled issue's row holds %q, pending %t; want its new title %q, embedded", text, pending, retitled)
	}
}

// RC4's live writes to both sets (dispatch://INFRA-5538): a next set of another size (1,024
// dimensions), at text version 2 and on another deployment, is live beside the current set, with
// half the corpus embedded by it. A live write then - an issue with its spec, a retitle of an
// issue of the corpus, and a comment's window as the window writer writes it into each set - is
// embedded by both sets' queues, each at its set's text version and size: in the current set at
// main's text, 1,536 floats under the configured identity, and in the next set at its version-2
// text, which names the issue, 1,024 floats. The next set's queue fills the half of the corpus it
// lacked too, and no row of the current set that the write did not touch changes.
func TestALiveWriteIsEmbeddedByBothSets(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
	current, next := *state.Current, *state.Next
	const corpus = 10
	seedManyIssues(t, database, "BOTH", corpus, func(i int) string { return fmt.Sprintf("Corpus issue %d", i+1) })
	currentEmbedder := newSizedEmbedder(configuredIdentity, embed.DefaultDimension)
	nextEmbedder := newSizedEmbedder(nextIdentity, nextDimension)
	nextEmbedder.limits.MaxBatchTexts = corpus / 2
	currentDeps := Deps{Store: database, Embedder: currentEmbedder, Set: current}
	nextDeps := Deps{Store: database, Embedder: nextEmbedder, Set: next}
	drain(t, currentDeps)
	if succeeded, failed, _, _, err := ProcessBatch(ctx, nextDeps); err != nil || succeeded != corpus/2 || failed != 0 {
		t.Fatalf("the next set's first batch = %d, %d, %v; want half the corpus, %d, embedded", succeeded, failed, err, corpus/2)
	}
	embedded := 0
	for _, row := range setRows(t, database, next) {
		if row.current {
			embedded++
		}
	}
	if embedded != corpus/2 {
		t.Fatalf("the next set holds %d of the corpus's %d issues embedded, want half", embedded, corpus)
	}
	before := snapshotRows(t, database)

	const (
		live         = "BOTH-11"
		liveTitle    = "Written while the next set fills"
		liveSpec     = "# Why\n\nA live write reaches every live set."
		retitled     = "BOTH-1"
		retitle      = "Retitled while the next set fills"
		commentBody  = "A comment written live"
		currentText  = retitle + "\n\n" + commentBody
		nextTextOf   = retitled + ": " + retitle + "\n\n" + commentBody
		liveMainText = liveTitle + "\n\n" + liveSpec
	)
	seedIssue(t, database, "BOTH", live, liveTitle)
	seedSpec(t, database.Pool, "BOTH", live, liveSpec)
	mustExec(t, database.Pool, `update issues set title = $1 where key = $2`, retitle, retitled)
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, retitled, commentBody).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	window := "comment/" + comment + "#b1"
	mustExec(t, database.Pool, `select embeddings_enqueue_window('comment_block', $1, $2, $3)`, window, currentText, []string{"b1"})
	mustExec(t, database.Pool, `select embedding_set_enqueue_window($1, 'comment_block', $2, $3, $4)`, next.ID, window, nextTextOf, []string{"b1"})
	drain(t, currentDeps)
	drain(t, nextDeps)

	after := snapshotRows(t, database)
	for key, row := range before {
		if key != "issue/"+retitled && after[key] != row {
			t.Errorf("the current set's row %s changed, which the live write did not touch", key)
		}
	}
	for key, text := range map[string]string{"issue/" + live: liveMainText, "issue/" + retitled: retitle, "comment_block/" + window: currentText} {
		row := after[key]
		if row.textSnapshot != text || row.embedding == "" || row.embeddedHash != row.contentHash || row.model != configuredIdentity {
			t.Errorf("the current set's %s: text %q, vector %t, embedded at its current text %t, model %q; want %q embedded by %q",
				key, row.textSnapshot, row.embedding != "", row.embeddedHash == row.contentHash, row.model, text, configuredIdentity)
		}
	}

	rows := setRows(t, database, next)
	if len(rows) != corpus+2 {
		t.Errorf("the next set holds %d rows, want %d: the corpus's %d, the live issue and the comment's window", len(rows), corpus+2, corpus)
	}
	for key, row := range rows {
		if !row.current || row.dimension != nextDimension {
			t.Errorf("the next set's %s: embedded at its current text %t, %d floats; want a vector of %d floats", key, row.current, row.dimension, nextDimension)
		}
	}
	var liveNextText string
	if err := database.Pool.QueryRow(ctx,
		`select embedding_issue_text(2::smallint, key, title, issue_embedding_spec(key)) from issues where key = $1`, live).Scan(&liveNextText); err != nil {
		t.Fatalf("read the live issue's text at version 2: %v", err)
	}
	if !strings.HasPrefix(liveNextText, live+": "+liveTitle) {
		t.Fatalf("the live issue's text at version 2 is %q, which does not name the issue first", liveNextText)
	}
	for key, text := range map[string]string{"issue/" + live: liveNextText, "issue/" + retitled: retitled + ": " + retitle, "comment_block/" + window: nextTextOf} {
		if got := rows[key].text; got != text {
			t.Errorf("the next set's %s holds %q, want its text at version 2, %q", key, got, text)
		}
	}
	sent := slices.Concat(nextEmbedder.calls...)
	for _, text := range []string{liveNextText, nextTextOf} {
		if !slices.Contains(sent, text) {
			t.Errorf("the next embedder was never sent %q", text)
		}
	}
}

// issuesFilled reads whether set records that it holds a row of every issue
// (embedding_sets.issues_filled_at).
func issuesFilled(t *testing.T, database *store.Store, set vectorsets.Set) bool {
	t.Helper()
	var filled bool
	if err := database.Pool.QueryRow(context.Background(),
		`select issues_filled_at is not null from embedding_sets where id = $1`, set.ID).Scan(&filled); err != nil {
		t.Fatalf("read whether %s holds every issue: %v", set, err)
	}
	return filled
}

// A new set's boot pass adds the row of every issue its trigger did not send it - here one
// written with the trigger off before the pass, as a restore writes one - so the first run of its
// issue steps changes rows and is no evidence that the set holds a row of every issue. The pass
// runs the steps once more at once, and that run, which adds and repairs nothing, records it
// (issues_filled_at) when the pass ends, rather than the recheck identityRecheckInterval later
// (coverSetRows).
func TestABootPassThatAddsIssueRowsRecordsTheSetHoldsEveryIssueWhenItEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
	next := *state.Next
	seedIssue(t, database, "BOOT", "BOOT-1", "Sent by its trigger")
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('BOOT-2', 'BOOT', 2, 'Written with its trigger off before the boot', '{"kind":"user","id":"alice"}', 'A')`)
	})
	if _, ok := setRows(t, database, next)["issue/BOOT-2"]; ok || issuesFilled(t, database, next) {
		t.Fatalf("before the boot pass the next set holds BOOT-2's row (%t) or records that it holds every issue (%t)", ok, issuesFilled(t, database, next))
	}
	cover(t, Deps{Store: database, Embedder: newSizedEmbedder(nextIdentity, nextDimension), Set: next})
	if row, ok := setRows(t, database, next)["issue/BOOT-2"]; !ok || row.text != "BOOT-2: Written with its trigger off before the boot" {
		t.Errorf("after the boot pass the next set's BOOT-2 is %+v (held %t), want its row at the set's text version", row, ok)
	}
	if !issuesFilled(t, database, next) {
		t.Errorf("the boot pass, whose first run added BOOT-2's row and whose second added none, left %s without issues_filled_at", next)
	}
}

// The issue triggers reach a set of the new store only from the moment its catalog row is visible
// to them, so an issue written before that and committed after the boot pass's insert has no row
// of the set until a later run of the coverage pass's steps adds it. Here such an issue is written
// with the trigger off, as a restore writes one, after the boot pass of the next set's queue (Run)
// has parked; the coverage loop's next recheck adds its row at the set's text version and the
// queue embeds it at the set's size. The recheck is reached as in
// TestTheIdentityRecheckDropsAVectorCommittedAfterAPassThatFoundNone: the test reads its moment on
// the queue's clock and moves the clock there.
func TestARecheckAddsAnIssueTheTriggerDidNotSendToTheNextSet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
	next := *state.Next
	seedIssue(t, database, "MISS", "MISS-1", "Sent by its trigger")
	writeUnseen := func(number int, title string) {
		t.Helper()
		withTableTriggersOff(t, database, "issues", func(q querier) {
			mustExec(t, q, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('MISS-' || $1::int, 'MISS', $1, $2, '{"kind":"user","id":"alice"}', 'A')`, number, title)
		})
	}
	writeUnseen(2, "Written with its trigger off before the boot")
	requireHeld := func(when string, want map[string]string) {
		t.Helper()
		rows := setRows(t, database, next)
		for key, text := range want {
			row, ok := rows[key]
			if !ok || row.text != text || !row.current || row.dimension != nextDimension {
				t.Errorf("%s, the next set's %s is %+v (held %t), want %q embedded at %d floats", when, key, row, ok, text, nextDimension)
			}
		}
	}

	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parks := make(chan struct{}, 4)
	loop.start(t, context.Background(), Deps{Store: database, Embedder: newSizedEmbedder(nextIdentity, nextDimension), Set: next,
		coverageParked: func(awaitingAnswer bool) {
			if !awaitingAnswer {
				parks <- struct{}{}
			}
		}})
	testwait.Receive(t, "the coverage loop to park after its boot pass", parks)
	loop.rest(t, "the scan loop to rest once the boot pass's row is embedded")
	requireHeld("after the boot pass", map[string]string{
		"issue/MISS-1": "MISS-1: Sent by its trigger",
		"issue/MISS-2": "MISS-2: Written with its trigger off before the boot",
	})
	if !issuesFilled(t, database, next) {
		t.Errorf("the boot pass, whose second run of the issue steps added no row, left %s without issues_filled_at", next)
	}

	writeUnseen(3, "Missed by its trigger after the boot pass")
	first := armedRecheck(t, fake, booted)
	fake.Set(first)
	testwait.Receive(t, "the coverage loop to park after its first recheck", parks)
	// The recheck's row wakes the scan loop, which embeds it; with no row added nothing would wake
	// it, so the row is read before the loop is let on.
	if row, ok := setRows(t, database, next)["issue/MISS-3"]; !ok {
		t.Fatalf("after the first recheck the next set holds no row of MISS-3, which its trigger never sent: the recheck must add it")
	} else if want := "MISS-3: Missed by its trigger after the boot pass"; row.text != want {
		t.Fatalf("after the first recheck the next set's MISS-3 holds %q, want %q", row.text, want)
	}
	loop.rest(t, "the scan loop to rest once the recheck's row is embedded")
	requireHeld("after the first recheck", map[string]string{"issue/MISS-3": "MISS-3: Missed by its trigger after the boot pass"})
	if !issuesFilled(t, database, next) {
		t.Errorf("the recheck that added MISS-3's row took back that %s holds every issue: the first record stands", next)
	}
}

// RC4's "nothing changes with no next embedder", for the queue (dispatch://INFRA-5538): with the
// current embedder's set alone registered, every text the current set's queue sends its embedder
// is main's byte for byte, for every kind. An issue's is issue_embedding_text of its title and
// spec, the expression main's trigger queues, whether its trigger queued it, the coverage pass
// added it (an issue written with the trigger off) or the coverage pass repaired it (a retitle with
// the trigger off), and each window kind's is the text main's window writer queued through
// embeddings_enqueue_window. The new store holds no row.
func TestWithNoNextEmbedderEveryQueuedTextIsMains(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), nil)
	if state.Next != nil || state.Current.Store != vectorsets.EmbeddingsStore {
		t.Fatalf("registered %+v, want the embeddings store's set alone", state)
	}
	items := seedItems(t, database.Pool, "MAIN")
	seedSpec(t, database.Pool, "MAIN", items.issueKey, "# The spec\n\nWhat main embeds under the title.")
	windows := []struct{ kind, owner, text string }{
		{"document_block", items.document, "notes.md\n\n# Latest — naïve café"},
		{"comment_block", "comment/" + items.comment, "Ünïcödé title — 日本語 ✓ 🚀\n\nA comment's window"},
		{"message_block", "message/" + items.message, "Ünïcödé title — 日本語 ✓ 🚀\n\nMessage — ✉"},
		{"ask_part", "ask/" + items.unanswered, "Ship it?\n\nShip it?\n\nYes\n\nNo"},
	}
	var want []string
	for _, window := range windows {
		enqueueWindow(t, database.Pool, window.kind, window.owner, "b1", window.text, "b1")
		want = append(want, window.text)
	}
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('MAIN-2', 'MAIN', 2, 'Written with its trigger off', '{"kind":"user","id":"alice"}', 'A')`)
		mustExec(t, q, `update issues set title = 'Retitled with its trigger off' where key = $1`, items.issueKey)
	})
	rows, err := database.Pool.Query(ctx, `select issue_embedding_text(title, issue_embedding_spec(key)) from issues`)
	if err != nil {
		t.Fatalf("read main's text of each issue: %v", err)
	}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatalf("read main's text of each issue: %v", err)
		}
		want = append(want, text)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read main's text of each issue: %v", err)
	}

	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder, Set: *state.Current}
	cover(t, deps)
	drain(t, deps)

	sent := slices.Concat(embedder.calls...)
	slices.Sort(sent)
	slices.Sort(want)
	if !slices.Equal(sent, want) {
		t.Errorf("with no next embedder the queue sent:\n\t%q\nwant main's texts, byte for byte:\n\t%q", sent, want)
	}
	kinds := map[string]bool{}
	for key := range snapshotRows(t, database) {
		kind, _, _ := strings.Cut(key, "/")
		kinds[kind] = true
	}
	for _, kind := range coverageKinds {
		if !kinds[kind] {
			t.Errorf("no row of kind %s was queued, so its text was not held to main's", kind)
		}
	}
	if rows, marks := newStoreRowsAndMarks(t, database); rows != 0 || marks != 0 {
		t.Errorf("with no next embedder the new store holds %d rows and %d owed marks, want none", rows, marks)
	}
}

// The quota every background pass of the two tests below shares a deployment's, its background
// share (two thirds of it, as each place reports its BackgroundTokensPerMinute), and the span of
// the queue's clock they run for: long beside the real time the run takes, which refills each
// bucket too.
const (
	quotaTokensPerMinute = 1800
	backgroundShare      = quotaTokensPerMinute * 2 / 3
	quotaWindow          = 30 * time.Second
)

// meteredEmbedder is a place's embedder at the background share: one text a call, and a record of
// each call's estimated tokens (embed.EstimateTokens, what a reservation draws) at the moment the
// queue's clock read as it was made.
type meteredEmbedder struct {
	identity  string
	dimension int
	clock     *clocktest.Fake
	mu        sync.Mutex
	calls     []meteredCall
}

type meteredCall struct {
	at     time.Time
	tokens int
}

func (e *meteredEmbedder) Identity() string { return e.identity }

func (e *meteredEmbedder) Limits() embed.Limits {
	return embed.Limits{MaxBatchTexts: 1, BackgroundTokensPerMinute: backgroundShare}
}

func (e *meteredEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	e.calls = append(e.calls, meteredCall{at: e.clock.Now(), tokens: embed.EstimateTokens(texts)})
	e.mu.Unlock()
	return sizedVectors(len(texts), e.dimension), nil
}

// taken is the tokens of every call made at or before end, and the most one call carried.
func (e *meteredEmbedder) taken(end time.Time) (total, most int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, call := range e.calls {
		most = max(most, call.tokens)
		if !call.at.After(end) {
			total += call.tokens
		}
	}
	return total, most
}

// quotaPasses registers current and next, writes enough issues for each set's pass to run past
// quotaWindow, empties embeddings_rate_limit and gives every identity of identities an empty row of
// embedding_rate_limits, as each pass's bucket stands once in debt, and records configuredIdentity
// as embedder_active's, the embeddings store's identity. It answers each set's queue on fake, each
// with a meteredEmbedder of its set's identity and size, and the database's moment the buckets were
// emptied at.
func quotaPasses(t *testing.T, database *store.Store, fake *clocktest.Fake, current, next *vectorsets.Key, identities ...string) (passes []Deps, emptied time.Time) {
	t.Helper()
	ctx := context.Background()
	state := registerSets(t, database, current, next)
	seedManyIssues(t, database, "SHRD", 200, func(i int) string { return fmt.Sprintf("Background share issue %03d of the quota test", i) })
	mustExec(t, database.Pool, `insert into embedder_active (identity) values ($1) on conflict (one) do update set identity = excluded.identity`, configuredIdentity)
	for _, identity := range identities {
		mustExec(t, database.Pool, `
			insert into embedding_rate_limits (identity, tokens_available, last_refill_at) values ($1, 0, now())
			on conflict (identity) do update set tokens_available = 0, last_refill_at = now()`, identity)
	}
	if err := database.Pool.QueryRow(ctx,
		`update embeddings_rate_limit set tokens_available = 0, last_refill_at = now() returning last_refill_at`).Scan(&emptied); err != nil {
		t.Fatalf("empty the shared bucket: %v", err)
	}
	for _, set := range []vectorsets.Set{*state.Current, *state.Next} {
		passes = append(passes, Deps{Store: database, Embedder: &meteredEmbedder{identity: setIdentity(set, current), dimension: set.Dimension, clock: fake}, Set: set, Clock: fake})
	}
	return passes, emptied
}

// setIdentity is the identity set's embedder has: the set's own for a set of the new store, and the
// current embedder's for the embeddings store's set, whose catalog row names none.
func setIdentity(set vectorsets.Set, current *vectorsets.Key) string {
	if set.Store == vectorsets.EmbeddingsStore {
		return current.Identity
	}
	return set.Identity
}

// runQuotaPasses runs each of passes' queue (ProcessBatch, batch after batch) on fake until the
// queue's clock has passed quotaWindow from started, and answers how long the buckets refilled
// for: quotaWindow, which each move of fake also takes off every bucket's last_refill_at so the
// next reservation refills by it, and the time PostgreSQL's clock passed on its own since emptied,
// by which a reservation refills too. fake moves only to a wait on a bucket's debt, never to a
// call's bound (callBound), and only once some pass waits.
func runQuotaPasses(t *testing.T, database *store.Store, fake *clocktest.Fake, started, emptied time.Time, passes []Deps) (elapsed float64) {
	t.Helper()
	ctx := context.Background()
	failures := make([]error, len(passes))
	var wg sync.WaitGroup
	for i, deps := range passes {
		wg.Go(func() {
			for {
				succeeded, failed, _, _, err := ProcessBatch(ctx, deps)
				switch {
				case err != nil:
					failures[i] = err
					return
				case succeeded+failed == 0:
					failures[i] = fmt.Errorf("its set had no row left to embed %v into the window on the queue's clock", fake.Now().Sub(started))
					return
				}
				if fake.Now().Sub(started) > quotaWindow {
					return
				}
			}
		})
	}
	stopped := make(chan struct{})
	go func() {
		wg.Wait()
		close(stopped)
	}()
	// A wait on a bucket's debt is at most both passes' reservations at the refill rate, about a
	// second; a call's bound is armed callBound on.
	const debtWait = 10 * time.Second
	testwait.Until(t, "every pass to stop once the window has passed on the queue's clock", func() (string, bool) {
		select {
		case <-stopped:
			return "stopped", true
		default:
		}
		now := fake.Now()
		armed := fake.Armed()
		if len(armed) == 0 || armed[0].Sub(now) >= debtWait {
			return fmt.Sprintf("armed %v at %v", armed, now), false
		}
		span := armed[0].Sub(now).Seconds()
		mustExec(t, database.Pool, `update embeddings_rate_limit set last_refill_at = last_refill_at - make_interval(secs => $1)`, span)
		mustExec(t, database.Pool, `update embedding_rate_limits set last_refill_at = last_refill_at - make_interval(secs => $1)`, span)
		fake.Set(armed[0])
		return fmt.Sprintf("moved to %v", armed[0]), false
	})
	for i, err := range failures {
		if err != nil {
			t.Fatalf("the background pass of %s: %v", passes[i].Set, err)
		}
	}
	var drifted float64
	if err := database.Pool.QueryRow(ctx, `select extract(epoch from now() - $1::timestamptz)::float8`, emptied).Scan(&drifted); err != nil {
		t.Fatalf("read how far PostgreSQL's clock passed: %v", err)
	}
	return quotaWindow.Seconds() + drifted
}

// RC6's quota share while a next set fills (dispatch://INFRA-5538): the current embedder and a
// next embedder are on one deployment (one identity), the next at text version 2 and 1,024
// dimensions, each reporting the deployment's background share of its quota. Their two background
// passes, each its set's queue, run at once from an empty bucket, and together take no more than
// the background share over the span they ran (one reservation of each in flight at its end
// aside): the next set's queue draws from the bucket the current set's draws from,
// embeddings_rate_limit, the embeddings store's identity's, and never from a row of its own in
// embedding_rate_limits, which stays as it was given.
func TestTwoPassesOnOneDeploymentStayInsideTheBackgroundShare(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	fake := newQueueClock(t, database)
	passes, emptied := quotaPasses(t, database, fake,
		setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), setKey(configuredIdentity, itemblocks.TextTwo, nextDimension), configuredIdentity)
	started := fake.Now()
	elapsed := runQuotaPasses(t, database, fake, started, emptied, passes)

	total, most, taken := 0, 0, make([]int, len(passes))
	for i, pass := range passes {
		var largest int
		taken[i], largest = pass.Embedder.(*meteredEmbedder).taken(started.Add(quotaWindow))
		total += taken[i]
		most = max(most, largest)
	}
	if limit := float64(backgroundShare)/60*elapsed + float64(2*most); float64(total) > limit {
		t.Errorf("the two passes on one deployment took %d tokens in %.1fs (%v), want at most %.0f: the background share, %d a minute, of a %d quota",
			total, elapsed, taken, limit, backgroundShare, quotaTokensPerMinute)
	}
	if taken[0] == 0 || taken[1] == 0 {
		t.Errorf("tokens taken = %v, want each pass to take some", taken)
	}
	var own float64
	if err := database.Pool.QueryRow(ctx, `select tokens_available from embedding_rate_limits where identity = $1`, configuredIdentity).Scan(&own); err != nil {
		t.Fatalf("read the identity's own row of embedding_rate_limits: %v", err)
	}
	if own != 0 {
		t.Errorf("the identity's own row of embedding_rate_limits holds %v tokens, want the 0 it was given: the embeddings store's identity draws from embeddings_rate_limit alone", own)
	}
}

// RC6's other half (dispatch://INFRA-5538): the current embedder and a next embedder are on two
// deployments (two identities), each reporting its deployment's background share. Their two
// background passes, run at once from empty buckets, each keep their own share: each takes about
// its share over the span (three quarters of it at least), as one pass alone would, where one
// bucket between them would leave each about half. The current set's queue draws from
// embeddings_rate_limit and the next set's from its identity's row of embedding_rate_limits.
func TestPassesOnTwoDeploymentsEachKeepTheirShare(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fake := newQueueClock(t, database)
	passes, emptied := quotaPasses(t, database, fake,
		setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension), nextIdentity)
	started := fake.Now()
	elapsed := runQuotaPasses(t, database, fake, started, emptied, passes)

	share := float64(backgroundShare) / 60 * quotaWindow.Seconds()
	for _, pass := range passes {
		taken, most := pass.Embedder.(*meteredEmbedder).taken(started.Add(quotaWindow))
		if float64(taken) < 0.75*share {
			t.Errorf("the pass of %s took %d tokens over %v on the queue's clock (%.1fs with PostgreSQL's), want at least three quarters of its deployment's share, %.0f: two deployments keep a bucket each",
				pass.Set, taken, quotaWindow, elapsed, 0.75*share)
		}
		if limit := float64(backgroundShare)/60*elapsed + float64(backgroundShare) + float64(most); float64(taken) > limit {
			t.Errorf("the pass of %s took %d tokens in %.1fs, want at most %.0f: its deployment's background share, %d a minute",
				pass.Set, taken, elapsed, limit, backgroundShare)
		}
	}
}

// The move of search from the current set to the next one (dispatch://INFRA-5538, RC4, the plan's
// "The move" and its state table, and the check cc-next-set-queue), which each fold of the counts
// loop runs in the fold's transaction (CountsDeps.fold, vectorsets.Move), and the drop of the sets
// no process names, which the coverage loop's recheck runs (maintainSets, vectorsets.Drop).

// moveCorpus is how many issues a move rig writes.
const moveCorpus = 6

// moveRig is a process configured with the current embedder's set, the embeddings store's, and a
// next set of another size (nextDimension) at text version 2, over moveCorpus issues that each set
// holds a row of and has embedded, with the embeddings store's counts filled. Each test leaves out
// of ready the one condition of the move it holds, and then gives it.
type moveRig struct {
	database              *store.Store
	sets                  *vectorsets.Sets
	current, next         vectorsets.Set
	currentDeps, nextDeps Deps
	project               string
}

func newMoveRig(t *testing.T, project string) *moveRig {
	t.Helper()
	database := storetest.Open(t)
	sets := registeredSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
	state := sets.State()
	rig := &moveRig{
		database: database, sets: sets, current: *state.Current, next: *state.Next, project: project,
		currentDeps: Deps{Store: database, Embedder: newSizedEmbedder(configuredIdentity, embed.DefaultDimension), Set: *state.Current},
		nextDeps:    Deps{Store: database, Embedder: newSizedEmbedder(nextIdentity, nextDimension), Set: *state.Next},
	}
	seedManyIssues(t, database, project, moveCorpus, func(i int) string { return fmt.Sprintf("Moved issue %d", i+1) })
	fillCounts(t, database)
	drain(t, rig.currentDeps)
	drain(t, rig.nextDeps)
	return rig
}

// issue is the key of the rig's i'th issue, from 1.
func (r *moveRig) issue(i int) string { return fmt.Sprintf("%s-%d", r.project, i) }

// index builds every live set's indexes, as the boot and each recheck do (vectorsets.BuildIndexes).
func (r *moveRig) index(t *testing.T) {
	t.Helper()
	if err := vectorsets.BuildIndexes(context.Background(), r.database); err != nil {
		t.Fatalf("build the vector sets' indexes: %v", err)
	}
}

// mark marks the owners of every set not yet marked, as the boot and each recheck do
// (vectorsets.MarkOwners), and so records the next set's marked_at.
func (r *moveRig) mark(t *testing.T) {
	t.Helper()
	if err := vectorsets.MarkOwners(context.Background(), r.database); err != nil {
		t.Fatalf("mark the vector sets' owners: %v", err)
	}
}

// ready gives the next set every step of its fill but the counts' fold: its indexes, the marks of
// its owners, and the coverage pass that finds a row of every issue (issues_filled_at).
func (r *moveRig) ready(t *testing.T) {
	t.Helper()
	r.index(t)
	r.mark(t)
	cover(t, r.nextDeps)
}

// fold runs one fold of the counts loop of the rig's process (CountsDeps.fold): the counts of
// every set, the fill of the next set, and the move.
func (r *moveRig) fold(t *testing.T) {
	t.Helper()
	if err := (CountsDeps{Store: r.database, Sets: r.sets}).fold(context.Background()); err != nil {
		t.Fatalf("fold: %v", err)
	}
}

// moveRow is one row of embedding_set_moves.
type moveRow struct {
	from, to                        int64
	toLacking, toFailed, fromFailed int64
}

// moves is every row of embedding_set_moves.
func moves(t *testing.T, database *store.Store) []moveRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select from_set_id, to_set_id, to_lacking, to_failed, from_failed from embedding_set_moves order by moved_at`)
	if err != nil {
		t.Fatalf("read the moves: %v", err)
	}
	var read []moveRow
	var row moveRow
	if _, err := pgx.ForEachRow(rows, []any{&row.from, &row.to, &row.toLacking, &row.toFailed, &row.fromFailed}, func() error {
		read = append(read, row)
		return nil
	}); err != nil {
		t.Fatalf("read the moves: %v", err)
	}
	return read
}

// filled reads whether set is recorded filled (embedding_sets.filled_at).
func filled(t *testing.T, database *store.Store, set vectorsets.Set) bool {
	t.Helper()
	var recorded bool
	if err := database.Pool.QueryRow(context.Background(),
		`select filled_at is not null from embedding_sets where id = $1`, set.ID).Scan(&recorded); err != nil {
		t.Fatalf("read whether %s is filled: %v", set, err)
	}
	return recorded
}

// requireNoMove fails the test if a move is recorded, or if the process's state reads one.
func (r *moveRig) requireNoMove(t *testing.T, when string) {
	t.Helper()
	if recorded := moves(t, r.database); len(recorded) != 0 {
		t.Fatalf("%s: the fold recorded the moves %+v, want none", when, recorded)
	}
	if state := r.sets.State(); state.Moved || state.Read().ID != r.current.ID {
		t.Fatalf("%s: the process's state is moved %t and search reads %s, want the current set %s", when, state.Moved, state.Read(), r.current)
	}
}

// requireMoved fails the test unless one move from the current set to the next is recorded, with
// the next set's lacking and failed counts and the current set's failed count want holds, and the
// process's state, which the fold read again, reads the next set.
func (r *moveRig) requireMoved(t *testing.T, when string, want moveRow) {
	t.Helper()
	want.from, want.to = r.current.ID, r.next.ID
	if recorded := moves(t, r.database); len(recorded) != 1 || recorded[0] != want {
		t.Fatalf("%s: the moves recorded are %+v, want the one %+v", when, recorded, want)
	}
	if state := r.sets.State(); !state.Moved || state.Read().ID != r.next.ID {
		t.Fatalf("%s: the process's state is moved %t and search reads %s, want the next set %s", when, state.Moved, state.Read(), r.next)
	}
}

// failIssues makes each of keys failed for good in set: dead, with no vector of its text, as the
// queue leaves a row whose embedding failed for good.
func failIssues(t *testing.T, database *store.Store, set vectorsets.Set, keys ...string) {
	t.Helper()
	if set.Store == vectorsets.EmbeddingsStore {
		mustExec(t, database.Pool, `update embeddings set dead = true, embedding = null, embedded_hash = null where kind = 'issue' and id = any($1)`, keys)
		return
	}
	mustExec(t, database.Pool, `update embedding_set_rows set dead = true, embedding = null, embedded_hash = null where set_id = $1 and kind = 'issue' and id = any($2)`, set.ID, keys)
}

// moveWindow is a comment window's id and texts the move tests write into a set, under an owner
// that no block index reached, so nothing but the test writes it: the current set's text at
// version 1 and the next set's at version 2.
const (
	moveWindow        = "comment/6b8f0c1e-3a52-4d8e-9a43-2f2d5f8a1c70#b1"
	moveWindowText    = "A window of a comment"
	moveWindowTextTwo = "MOVE-1: Moved issue 1\n\nA window of a comment"
)

// RC4's "covers every kind, with no item lacking": a next set filled, with every issue embedded but
// a comment window waiting for its vector, is not moved to; nor, once that window is embedded, is
// a next set that holds no row of an issue the current set holds, written with its trigger off
// after the next set recorded that it held every issue, so its own counts count no lacking issue
// (the counts of a set of the new store count its own rows alone); once its recheck adds that
// issue's row and its queue embeds it, the move is recorded.
func TestTheMoveWaitsUntilEveryKindIsWhole(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "MOVE")
	rig.ready(t)
	mustExec(t, rig.database.Pool, `select embeddings_enqueue_window('comment_block', $1, $2, $3)`, moveWindow, moveWindowText, []string{"b1"})
	drain(t, rig.currentDeps)
	mustExec(t, rig.database.Pool, `select embedding_set_enqueue_window($1, 'comment_block', $2, $3, $4)`, rig.next.ID, moveWindow, moveWindowTextTwo, []string{"b1"})
	rig.fold(t)
	if !filled(t, rig.database, rig.next) {
		t.Fatalf("the fold did not record the next set filled: its indexes stand, its owners are marked and it holds every issue")
	}
	rig.requireNoMove(t, "with a comment window of the next set lacking its vector")

	drain(t, rig.nextDeps)
	missed := rig.issue(moveCorpus + 1)
	withTableTriggersOff(t, rig.database, "issues", func(q querier) {
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, $3, 'Written with its trigger off', '{"kind":"user","id":"alice"}', 'A')`, missed, rig.project, moveCorpus+1)
	})
	cover(t, rig.currentDeps)
	drain(t, rig.currentDeps)
	if _, ok := setRows(t, rig.database, rig.next)["issue/"+missed]; ok {
		t.Fatalf("the next set holds a row of %s, which its trigger never sent: the test cannot tell a whole set from one that lacks it", missed)
	}
	rig.fold(t)
	rig.requireNoMove(t, "with an issue of the current set that the next set holds no row of")

	cover(t, rig.nextDeps)
	drain(t, rig.nextDeps)
	rig.fold(t)
	rig.requireMoved(t, "once the next set holds every item of every kind, each embedded", moveRow{})
}

// RC4's "no more items failed than the current set has", over the whole set: a next set with two
// issues failed for good beside a current set with one is not moved to, and once the current set
// has two the move is recorded, with both failed counts.
func TestTheMoveWaitsWhileTheNextSetFailedMore(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "FAIL")
	rig.ready(t)
	failIssues(t, rig.database, rig.next, rig.issue(1), rig.issue(2))
	failIssues(t, rig.database, rig.current, rig.issue(3))
	rig.fold(t)
	rig.requireNoMove(t, "with the next set's two issues failed beside the current set's one")

	failIssues(t, rig.database, rig.current, rig.issue(4))
	rig.fold(t)
	rig.requireMoved(t, "once the current set has as many failed as the next", moveRow{toFailed: 2, fromFailed: 2})
}

// leaveIndexInvalid drops the next set's index whose name ends in suffix and leaves an INVALID one
// of its name in its place, as a concurrent build that failed leaves it (pg_index's indisvalid
// false): a build over a row the index cannot take, which the test then deletes. For the HNSW
// index of one kind's vectors (suffix `_cosine_<kind>`) the row is of that kind, and the HNSW index
// of every kind's vectors, which would refuse the row at its insert, is dropped beside it and built
// again, valid, once the row is gone.
func (r *moveRig) leaveIndexInvalid(t *testing.T, suffix string) {
	t.Helper()
	ctx := context.Background()
	named := func(suffix string) vectorsets.Index {
		t.Helper()
		for _, candidate := range vectorsets.IndexStatements(r.next) {
			if strings.HasSuffix(candidate.Name, suffix) {
				return candidate
			}
		}
		t.Fatalf("%s has no index ending in %s", r.next, suffix)
		return vectorsets.Index{}
	}
	index := named(suffix)
	// The index goes first: a vector of the wrong size is refused at its insert by an HNSW index
	// that stands.
	mustExec(t, r.database.Pool, "drop index "+index.Name)
	kind, ofOneKind := strings.CutPrefix(suffix, "_cosine_")
	var whole vectorsets.Index
	if ofOneKind {
		whole = named("_cosine")
		mustExec(t, r.database.Pool, "drop index "+whole.Name)
	}
	statement, refused := index.Statement, `delete from embedding_set_rows where set_id = $1 and id like 'REFUSED-%'`
	switch {
	case suffix == "_kind_project":
		// Two rows of one kind and one project, which a unique build of the index refuses.
		for _, id := range []string{"REFUSED-1", "REFUSED-2"} {
			mustExec(t, r.database.Pool, `select embedding_set_enqueue($1, 'issue', $2, 'A refused row', null, 'REFUSED')`, r.next.ID, id)
		}
		statement = strings.Replace(statement, "create index concurrently if not exists", "create unique index concurrently", 1)
	case ofOneKind:
		// A vector of the kind of another size than the set's, which the cast of the index's
		// expression refuses.
		mustExec(t, r.database.Pool, `
			insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedded_hash, embedding)
			values ($1, $2, 'REFUSED-1#b1', 'A refused row', 'h', 'h', '[1,2,3]')`, r.next.ID, kind)
	default:
		// A vector of another size than the set's, which the cast of the index's expression refuses.
		mustExec(t, r.database.Pool, `
			insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedded_hash, embedding)
			values ($1, 'document_block', 'REFUSED-1#b1', 'A refused row', 'h', 'h', '[1,2,3]')`, r.next.ID)
	}
	if _, err := r.database.Pool.Exec(ctx, statement); err == nil {
		t.Fatalf("the build of %s over a row it cannot take succeeded; it must fail and leave the index INVALID", index.Name)
	}
	mustExec(t, r.database.Pool, refused, r.next.ID)
	if ofOneKind {
		mustExec(t, r.database.Pool, whole.Statement)
	}
	var valid bool
	if err := r.database.Pool.QueryRow(ctx, `select indisvalid from pg_index where indexrelid = to_regclass($1)`, index.Name).Scan(&valid); err != nil || valid {
		t.Fatalf("the failed build left %s valid %t (%v), want an INVALID index of its name", index.Name, valid, err)
	}
}

// RC4's index condition, case B of the plan (main makes no per-project index): a next set filled,
// with nothing lacking and nothing failed, is not moved to while one index its reads need is
// INVALID in pg_index - its HNSW index of every kind's vectors, its HNSW index of the issues', the
// ask windows' or the message windows' vectors alone (main's embeddings_cosine_issue,
// embeddings_cosine_ask_part and embeddings_cosine_message_block, dispatch://INFRA-6601), or its
// B-tree on kind and project - though the set was recorded filled while every index stood; once
// the builder builds that index again the move is recorded. The first fold records the set filled
// and moves nothing, for a comment window of the next set still lacks its vector then.
func TestTheMoveWaitsForEachIndexItsReadsNeed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, suffix string }{
		{"the base HNSW index invalid", "_cosine"},
		{"the HNSW index of the issues invalid", "_cosine_issue"},
		{"the HNSW index of the ask windows invalid", "_cosine_ask_part"},
		{"the HNSW index of the message windows invalid", "_cosine_message_block"},
		{"the B-tree on kind and project invalid", "_kind_project"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMoveRig(t, "INDX")
			rig.ready(t)
			mustExec(t, rig.database.Pool, `select embedding_set_enqueue_window($1, 'comment_block', $2, $3, $4)`, rig.next.ID, moveWindow, moveWindowTextTwo, []string{"b1"})
			rig.fold(t)
			if !filled(t, rig.database, rig.next) {
				t.Fatalf("the fold did not record the next set filled while every index stood")
			}
			rig.requireNoMove(t, "with a window lacking")

			rig.leaveIndexInvalid(t, row.suffix)
			drain(t, rig.nextDeps)
			rig.fold(t)
			rig.requireNoMove(t, "with "+row.name)

			rig.index(t)
			rig.fold(t)
			rig.requireMoved(t, "once the builder built the index again", moveRow{})
		})
	}
}

// indexedComment writes a comment on the rig's first issue and leaves it as the block index and
// the window arm leave a comment whose windows they wrote: its state row holds its body's sum and
// owes nothing (windows_owed_at null), and no set holds a mark of it, the mark the trigger on the
// state table made at the comment's write deleted as the window write deletes it. It answers the
// comment's owner key.
func (r *moveRig) indexedComment(t *testing.T) string {
	t.Helper()
	var comment string
	if err := r.database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'A comment the index reached') returning id::text`,
		r.issue(1)).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	mustExec(t, r.database.Pool, `update comment_block_state set body_sha256 = 'indexed', owed_at = null, windows_owed_at = null where comment_id = $1`, comment)
	owner := "comment/" + comment
	mustExec(t, r.database.Pool, `delete from embedding_windows_owed where owner_key = $1`, owner)
	return owner
}

// RC4's "whole" for an owner's windows: a retitle owes each owner whose context at text version 2
// names the title its windows in the next set, which is at that version (embedding_windows_owe_issue),
// while the current set, at main's text, is owed nothing. With that mark left the next set is not
// recorded filled and not moved to, whatever its counts; once the owner's window write deletes the
// mark the fold records it filled and the move.
func TestTheMoveWaitsWhileAnOwnerIsOwedForTheNextTextVersion(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "OWED")
	ctx := context.Background()
	owner := rig.indexedComment(t)
	rig.ready(t)
	// The backfill marked the comment too, as it marks every owner the index reached; this mark is
	// the retitle's alone.
	mustExec(t, rig.database.Pool, `delete from embedding_windows_owed`)
	mustExec(t, rig.database.Pool, `update issues set title = 'Retitled' where key = $1`, rig.issue(1))
	drain(t, rig.currentDeps)
	drain(t, rig.nextDeps)
	var owed []int64
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(array_agg(set_id), '{}') from embedding_windows_owed where owner_key = $1`, owner).Scan(&owed); err != nil {
		t.Fatalf("read the retitle's marks: %v", err)
	}
	if !slices.Equal(owed, []int64{rig.next.ID}) {
		t.Fatalf("the retitle marked %s owed in the sets %v, want the next set %d alone", owner, owed, rig.next.ID)
	}
	rig.fold(t)
	if filled(t, rig.database, rig.next) {
		t.Fatalf("the fold recorded the next set filled while %s is owed its windows in it", owner)
	}
	rig.requireNoMove(t, "with an owner owed its windows at the next set's text version")

	mustExec(t, rig.database.Pool, `delete from embedding_windows_owed where owner_key = $1`, owner)
	rig.fold(t)
	rig.requireMoved(t, "once the owner's window write deleted its mark", moveRow{})
}

// The state table's row "next set registered, not indexed | fold with nothing lacking | no move
// (not indexed)": a next set that holds every issue, embedded, with its owners marked, but none of
// its indexes, is not recorded filled and not moved to; once the builder builds them it is both.
func TestTheMoveWaitsUntilTheNextSetIsIndexed(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "NIDX")
	rig.mark(t)
	cover(t, rig.nextDeps)
	rig.fold(t)
	if filled(t, rig.database, rig.next) {
		t.Fatalf("the fold recorded the next set filled with none of its indexes built")
	}
	rig.requireNoMove(t, "with the next set not indexed")

	rig.index(t)
	rig.fold(t)
	rig.requireMoved(t, "once the next set is indexed", moveRow{})
}

// The state table's row "next set indexed, owners marked | fold while a mark of the set remains |
// no move (not filled)": the backfill marks every owner the window arm would take for the new set
// (vectorsets.MarkOwners) and records marked_at; while one of those marks is left, the next set is
// not recorded filled and not moved to, and once the owner's window write deletes it, it is both.
func TestTheMoveWaitsForEachMarkOfTheBackfill(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "BKFL")
	ctx := context.Background()
	owner := rig.indexedComment(t)
	rig.ready(t)
	var marks int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from embedding_windows_owed where set_id = $1 and owner_key = $2`, rig.next.ID, owner).Scan(&marks); err != nil || marks != 1 {
		t.Fatalf("the backfill left %d marks of the comment in the next set (%v), want one", marks, err)
	}
	rig.fold(t)
	if filled(t, rig.database, rig.next) {
		t.Fatalf("the fold recorded the next set filled while the backfill's mark is left")
	}
	rig.requireNoMove(t, "with a mark of the backfill left")

	mustExec(t, rig.database.Pool, `delete from embedding_windows_owed where set_id = $1`, rig.next.ID)
	rig.fold(t)
	rig.requireMoved(t, "once the backfill's mark is gone", moveRow{})
}

// A mark made after the set was recorded filled holds the move too: filled_at is recorded once
// and never cleared (vectorsets' recordFilled), so a retitle or a rename after it leaves an owner
// whose windows the set holds at the title or the name before, with no count of the set changed.
// The move reads the owed marks again for that reason, and waits for the owner's window write.
//
// The first fold here records the set filled and moves nothing, for a window of the next set
// still lacks its vector; the retitle then marks the comment in the next set, which is at text
// version 2, and both sets are drained of the issue text it changed.
func TestTheMoveWaitsForAMarkMadeAfterTheSetWasFilled(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "LATE")
	ctx := context.Background()
	owner := rig.indexedComment(t)
	rig.ready(t)
	// The backfill marked the comment, as it marks every owner the index reached; the marks below
	// are the retitle's alone, as the comment's window write would have left it.
	mustExec(t, rig.database.Pool, `delete from embedding_windows_owed`)
	mustExec(t, rig.database.Pool, `select embedding_set_enqueue_window($1, 'comment_block', $2, $3, $4)`, rig.next.ID, moveWindow, moveWindowTextTwo, []string{"b1"})
	rig.fold(t)
	if !filled(t, rig.database, rig.next) {
		t.Fatalf("the fold did not record the next set filled: its indexes stand, its owners are marked and it holds every issue")
	}
	rig.requireNoMove(t, "with a window of the next set lacking its vector")

	drain(t, rig.nextDeps)
	mustExec(t, rig.database.Pool, `update issues set title = 'Retitled' where key = $1`, rig.issue(1))
	drain(t, rig.currentDeps)
	drain(t, rig.nextDeps)
	var owed []int64
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(array_agg(set_id), '{}') from embedding_windows_owed where owner_key = $1`, owner).Scan(&owed); err != nil {
		t.Fatalf("read the retitle's marks: %v", err)
	}
	if !slices.Equal(owed, []int64{rig.next.ID}) {
		t.Fatalf("the retitle marked %s owed in the sets %v, want the next set %d alone", owner, owed, rig.next.ID)
	}
	rig.fold(t)
	rig.requireNoMove(t, "with an owner marked owed after the set was recorded filled")

	mustExec(t, rig.database.Pool, `delete from embedding_windows_owed where owner_key = $1`, owner)
	rig.fold(t)
	rig.requireMoved(t, "once the owner's window write deleted the mark", moveRow{})
}

// The state table's rows "every condition holds | fold | one move row with its counts;
// notification" and "moved | second fold | no second move row": the fold records the move once,
// with the next set's lacking (0) and failed counts and the current set's failed count, notifies
// vectorsets.MovedChannel in its transaction, and reads the process's state again, which then reads
// the next set. A second fold records no second row and notifies nothing: the notification the
// listener reads after it is the test's own marker.
func TestTheMoveIsRecordedOnceWithItsCounts(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "ONCE")
	ctx := context.Background()
	listener, err := rig.database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listening connection: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(ctx, "listen "+vectorsets.MovedChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	nextPayload := func() string {
		t.Helper()
		notification, err := listener.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for a notification: %v", err)
		}
		return notification.Payload
	}
	rig.ready(t)
	failIssues(t, rig.database, rig.next, rig.issue(1))
	failIssues(t, rig.database, rig.current, rig.issue(2), rig.issue(3))
	rig.fold(t)
	rig.requireMoved(t, "after the fold", moveRow{toLacking: 0, toFailed: 1, fromFailed: 2})
	if payload := nextPayload(); payload != "" {
		t.Errorf("the move's notification carries %q, want none", payload)
	}

	rig.fold(t)
	rig.requireMoved(t, "after a second fold", moveRow{toLacking: 0, toFailed: 1, fromFailed: 2})
	mustExec(t, rig.database.Pool, `select pg_notify($1, 'marker')`, vectorsets.MovedChannel)
	if payload := nextPayload(); payload != "marker" {
		t.Errorf("the notification read after the second fold carries %q, want the test's marker: a second fold records and announces no move", payload)
	}
}

// movePastBoundLine is the line a fold logs where its bound ended the move's statement.
const movePastBoundLine = "dispatch embedqueue: the move's check ran past its bound; the fold keeps its counts and the next fold tries again"

// A fold whose bound ends the move's statement keeps the counts it folded (attemptMove): the move
// runs behind a savepoint, rolled back to on its bound, so the fold commits. Another session holds
// embedding_set_moves in share mode, which lets every read of the move run and holds its insert
// until the move's bound, 300 ms here (CountsDeps.moveBound), ends it. A component written before
// the fold leaves a delta row, which the fold folds into the counts and commits, with no move
// recorded and the line logged; once the lock is released the next fold records the move.
func TestAFoldWhoseBoundEndsTheMoveKeepsItsCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newMoveRig(t, "BOUND")
	rig.ready(t)
	seedComponentsArchitecture(t, rig.database.Pool, rig.project, 911)
	insertComponent(t, rig.database.Pool, rig.project, "written-before-the-fold", 911)
	if deltaRows(t, rig.database) == 0 {
		t.Fatalf("the component's write left no delta row: the test cannot tell a committed fold from one rolled back")
	}

	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(ctx))
	if _, err := holder.Exec(ctx, `lock table embedding_set_moves in share mode`); err != nil {
		t.Fatal(err)
	}
	records := &logtest.Recorder{}
	if err := (CountsDeps{Store: rig.database, Sets: rig.sets, Logger: slog.New(records), moveBound: 300 * time.Millisecond}).fold(ctx); err != nil {
		t.Fatalf("the fold whose bound ended the move failed: %v", err)
	}
	if left := deltaRows(t, rig.database); left != 0 {
		t.Errorf("after the fold %d delta rows are left: the fold's counts were not committed", left)
	}
	var components int64
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(sum(items), 0) from search_coverage_counts where kind = 'component'`).Scan(&components); err != nil {
		t.Fatal(err)
	}
	if components != 1 {
		t.Errorf("the counts hold %d components after the fold, want the 1 it folded", components)
	}
	if logged := passRecords(records, slog.LevelWarn, movePastBoundLine); len(logged) != 1 {
		t.Errorf("the fold logged %q %d times, want once", movePastBoundLine, len(logged))
	}
	rig.requireNoMove(t, "after the fold whose bound ended the move")

	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rig.fold(t)
	rig.requireMoved(t, "after the lock was released", moveRow{})
}

// countingEmbedder is sizedEmbedder counting, beside the queue's goroutine, every text it is sent.
type countingEmbedder struct {
	*sizedEmbedder
	texts atomic.Int64
}

func (e *countingEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	e.texts.Add(int64(len(texts)))
	return e.sizedEmbedder.Embed(ctx, texts, inputType)
}

// storedRow is what a row of a set of the new store holds of its vector: its text's hash, the hash
// its vector was embedded at, its vector and when, and its attempts.
type storedRow struct {
	contentHash, embeddedHash, embedding, embeddedAt string
	attempts                                         int
}

// storedRows is every row of set, by kind/id, as storedRow reads it.
func storedRows(t *testing.T, database *store.Store, set vectorsets.Set) map[string]storedRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind || '/' || id, content_hash, coalesce(embedded_hash, ''), coalesce(embedding::text, ''),
		       coalesce(embedded_at::text, ''), attempt_count
		from embedding_set_rows where set_id = $1`, set.ID)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", set, err)
	}
	read := map[string]storedRow{}
	var key string
	var row storedRow
	if _, err := pgx.ForEachRow(rows, []any{&key, &row.contentHash, &row.embeddedHash, &row.embedding, &row.embeddedAt, &row.attempts}, func() error {
		read[key] = row
		return nil
	}); err != nil {
		t.Fatalf("read the rows of %s: %v", set, err)
	}
	return read
}

// ageNamed records each of ids named by its last registration longer ago than the drop's grace,
// as a set the process that names it registered at its boot, longer ago than the drop waits out.
func ageNamed(t *testing.T, database *store.Store, ids ...int64) {
	t.Helper()
	mustExec(t, database.Pool, `update embedding_sets set named_at = now() - interval '1 hour' where id = any($1)`, ids)
}

// setDropped reads whether set is recorded dropped, and whether its catalog row is there at all.
func setDropped(t *testing.T, database *store.Store, set vectorsets.Set) (dropped, cataloged bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `select dropped_at is not null from embedding_sets where id = $1`, set.ID).Scan(&dropped)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read whether %s is dropped: %v", set, err)
	}
	return dropped, true
}

// embeddingsStoreRows counts the rows of embeddings and of embedding_issue_sources.
func embeddingsStoreRows(t *testing.T, database *store.Store) (rows, sources int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select (select count(*) from embeddings), (select count(*) from embedding_issue_sources)`).Scan(&rows, &sources); err != nil {
		t.Fatalf("count the embeddings store's rows: %v", err)
	}
	return rows, sources
}

// liveNamingProcess records a live server process naming vectorSets
// (server_processes.vector_set_ids), nil for a process of a build before the column, which names
// the embeddings store's set, and answers its instance.
func liveNamingProcess(t *testing.T, database *store.Store, vectorSets []int64) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, signing_keys, owner_lock_protocol, vector_set_ids)
		values (gen_random_uuid(), '{fingerprint}', $1, $2) returning instance::text`,
		store.OwnerLockProtocol, vectorSets).Scan(&instance); err != nil {
		t.Fatalf("record a live server process naming the vector sets %v: %v", vectorSets, err)
	}
	return instance
}

// recheck runs one recheck of the coverage loop of deps' queue (recheckCoverage), the drop among
// its upkeep of every set when deps is the queue of its process's current set.
func recheck(t *testing.T, deps Deps) {
	t.Helper()
	if _, err := recheckCoverage(context.Background(), deps); err != nil {
		t.Fatalf("recheck: %v", err)
	}
}

// RC4's closing setup (dispatch://INFRA-5538): after the move, the closing apply sets the current
// embedder to the moved set's values - its identity, its text version, its size and its embedder's
// limits, tokens a minute included - and removes the next embedder. A process with that setup takes
// the moved set's own catalog row at its registration, and its queue and coverage pass, run to the
// coverage loop's recheck, embed nothing (its embedder is sent no text and no row of the moved set is
// pending), change no vector of the moved set, and at that recheck drop the old set, the embeddings
// store's, which a move from is recorded and no live process names: once the recheck ends embeddings
// and embedding_issue_sources hold no row and the old set's catalog row records its drop.
func TestTheClosingSetupQueuesNothingAgainAndDropsTheOldSet(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "CLOS")
	rig.ready(t)
	rig.fold(t)
	rig.requireMoved(t, "before the closing setup", moveRow{})
	if rows, _ := embeddingsStoreRows(t, rig.database); rows == 0 {
		t.Fatalf("the embeddings store holds no row before the closing setup: the test cannot tell a drop from nothing")
	}
	before := storedRows(t, rig.database, rig.next)

	closing := registeredSets(t, rig.database, setKey(nextIdentity, itemblocks.TextTwo, nextDimension), nil)
	moved := closing.State().Current
	if moved.ID != rig.next.ID || closing.State().Next != nil {
		t.Fatalf("the closing setup registered %+v, want the moved set %s as its current set and no next set", closing.State(), rig.next)
	}
	ageNamed(t, rig.database, rig.current.ID)
	embedder := &countingEmbedder{sizedEmbedder: newSizedEmbedder(nextIdentity, nextDimension)}
	embedder.limits = rig.nextDeps.Embedder.Limits()
	fake := newQueueClock(t, rig.database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parks := make(chan struct{}, 4)
	loop.start(t, context.Background(), Deps{Store: rig.database, Embedder: embedder, Set: *moved, Sets: closing,
		coverageParked: func(awaitingAnswer bool) {
			if !awaitingAnswer {
				parks <- struct{}{}
			}
		}})
	testwait.Receive(t, "the coverage loop to park after its boot pass", parks)
	loop.rest(t, "the scan loop to rest after the boot pass")
	if dropped, _ := setDropped(t, rig.database, rig.current); dropped {
		t.Fatalf("the boot pass dropped the old set: only the coverage loop's recheck drops one")
	}
	fake.Set(armedRecheck(t, fake, booted))
	testwait.Receive(t, "the coverage loop to park after its recheck", parks)

	if sent := embedder.texts.Load(); sent != 0 {
		t.Errorf("the closing setup's queue sent its embedder %d texts, want none: nothing is embedded again", sent)
	}
	after := storedRows(t, rig.database, rig.next)
	if !maps.Equal(after, before) {
		t.Errorf("the moved set's rows changed under the closing setup:\nbefore %v\nafter  %v", before, after)
	}
	for key, row := range after {
		if row.embedding == "" || row.embeddedHash != row.contentHash {
			t.Errorf("the moved set's %s holds vector %t at its current text %t, want its vector kept", key, row.embedding != "", row.embeddedHash == row.contentHash)
		}
	}
	if dropped, cataloged := setDropped(t, rig.database, rig.current); !dropped || !cataloged {
		t.Errorf("after the recheck the old set is dropped %t, its catalog row kept %t; want both", dropped, cataloged)
	}
	if rows, sources := embeddingsStoreRows(t, rig.database); rows != 0 || sources != 0 {
		t.Errorf("after the recheck embeddings holds %d rows and embedding_issue_sources %d, want none: the old set is still stored", rows, sources)
	}
}

// The embeddings store's set is dropped only once a move from it is recorded and no live process
// names it, a process of a build before vector_set_ids (a null) among those that name it, and its
// drop stops its writers before it empties the table: at the truncate the catalog records the set
// dropped (a test trigger reads it there), and after it neither an issue's trigger, nor the window
// writer's enqueue, nor a registration of main's current embedder and its coverage pass puts a row
// in embeddings again.
func TestTheOldStoreIsTruncatedOnlyAfterARecordedMove(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "TRNC")
	ctx := context.Background()
	mustExec(t, rig.database.Pool, `create table test_truncate_seen (dropped boolean not null)`)
	mustExec(t, rig.database.Pool, `
		create function test_truncate_seen() returns trigger language plpgsql as $$
		begin
		  insert into test_truncate_seen select dropped_at is not null from embedding_sets where store = 'embeddings';
		  return null;
		end $$`)
	mustExec(t, rig.database.Pool, `create trigger test_truncate_seen before truncate on embeddings for each statement execute function test_truncate_seen()`)
	closing := registeredSets(t, rig.database, setKey(nextIdentity, itemblocks.TextTwo, nextDimension), nil)
	deps := Deps{Store: rig.database, Embedder: newSizedEmbedder(nextIdentity, nextDimension), Set: *closing.State().Current, Sets: closing}
	ageNamed(t, rig.database, rig.current.ID)
	stored, _ := embeddingsStoreRows(t, rig.database)
	requireKept := func(when string) {
		t.Helper()
		if dropped, _ := setDropped(t, rig.database, rig.current); dropped {
			t.Fatalf("%s: the recheck dropped the embeddings store's set", when)
		}
		if rows, _ := embeddingsStoreRows(t, rig.database); rows != stored {
			t.Fatalf("%s: embeddings holds %d rows, want the %d it held", when, rows, stored)
		}
	}
	recheck(t, deps)
	requireKept("with no move from the set recorded")

	mustExec(t, rig.database.Pool, `insert into embedding_set_moves (from_set_id, to_set_id, to_lacking, to_failed, from_failed) values ($1, $2, 0, 0, 0)`,
		rig.current.ID, rig.next.ID)
	earlier := liveNamingProcess(t, rig.database, nil)
	recheck(t, deps)
	requireKept("with the move recorded and a live process of a build before vector_set_ids")

	mustExec(t, rig.database.Pool, `delete from server_processes where instance = $1::uuid`, earlier)
	recheck(t, deps)
	if dropped, cataloged := setDropped(t, rig.database, rig.current); !dropped || !cataloged {
		t.Fatalf("once no live process names it the embeddings store's set is dropped %t, its catalog row kept %t; want both", dropped, cataloged)
	}
	if rows, sources := embeddingsStoreRows(t, rig.database); rows != 0 || sources != 0 {
		t.Fatalf("after the drop embeddings holds %d rows and embedding_issue_sources %d, want none", rows, sources)
	}
	var seen []bool
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(array_agg(dropped), '{}') from test_truncate_seen`).Scan(&seen); err != nil {
		t.Fatalf("read what the truncate saw: %v", err)
	}
	if !slices.Equal(seen, []bool{true}) {
		t.Errorf("the truncates of embeddings saw the set dropped %v, want one truncate that saw it dropped: dropped_at stops the writers first", seen)
	}

	seedIssue(t, rig.database, rig.project, rig.issue(moveCorpus+1), "Written after the drop")
	mustExec(t, rig.database.Pool, `select embeddings_enqueue_window('comment_block', $1, $2, $3)`, moveWindow, moveWindowText, []string{"b1"})
	again := registeredSets(t, rig.database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), nil).State().Current
	if again.Store != vectorsets.SetRowsStore {
		t.Errorf("main's current embedder registered after the drop takes %s, want a set of the new store", again)
	}
	cover(t, Deps{Store: rig.database, Embedder: newSizedEmbedder(configuredIdentity, embed.DefaultDimension), Set: *again})
	if rows, _ := embeddingsStoreRows(t, rig.database); rows != 0 {
		t.Errorf("after the drop an issue's trigger, the window enqueue and a coverage pass left %d rows in embeddings, want none", rows)
	}
	if _, ok := setRows(t, rig.database, rig.next)["issue/"+rig.issue(moveCorpus+1)]; !ok {
		t.Errorf("the issue written after the drop has no row in the moved set: its trigger reaches every live set")
	}
}

// The state table's row "closing setup, old set named by a live process | recheck | old set kept":
// after the move, a process under the closing setup rechecks while a process of this build that
// still names the old set is live, and the old set stays, with every row; once that process stops,
// the next recheck drops it.
func TestTheOldSetNamedByALiveProcessIsKeptAtTheRecheck(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "KEPT")
	rig.ready(t)
	rig.fold(t)
	rig.requireMoved(t, "before the closing setup", moveRow{})
	closing := registeredSets(t, rig.database, setKey(nextIdentity, itemblocks.TextTwo, nextDimension), nil)
	deps := Deps{Store: rig.database, Embedder: newSizedEmbedder(nextIdentity, nextDimension), Set: *closing.State().Current, Sets: closing}
	ageNamed(t, rig.database, rig.current.ID)
	stored, _ := embeddingsStoreRows(t, rig.database)
	rolling := liveNamingProcess(t, rig.database, rig.sets.IDs())
	recheck(t, deps)
	if dropped, _ := setDropped(t, rig.database, rig.current); dropped {
		t.Fatalf("the recheck dropped the old set, which a live process names")
	}
	if rows, _ := embeddingsStoreRows(t, rig.database); rows != stored {
		t.Fatalf("the recheck left embeddings %d rows, want the %d it held", rows, stored)
	}

	mustExec(t, rig.database.Pool, `delete from server_processes where instance = $1::uuid`, rolling)
	recheck(t, deps)
	if dropped, _ := setDropped(t, rig.database, rig.current); !dropped {
		t.Errorf("once no live process names it the recheck kept the old set")
	}
}

// The state table's row "next set removed from the setup before a move | recheck | next set
// dropped, current kept": a process restarted with its current embedder alone names its current
// set and no next one; at its recheck the next set, which no live process names, is dropped - its
// indexes, its rows, its owed marks and its counts, the catalog row kept - and the current set,
// which no move left, keeps every row.
func TestANextSetRemovedFromTheSetupBeforeAMoveIsDroppedAtTheRecheck(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "GONE")
	rig.ready(t)
	mustExec(t, rig.database.Pool, `insert into embedding_windows_owed (set_id, kind, owner_key) values ($1, 'comment_block', $2)`, rig.next.ID, "comment/"+strings.Split(moveWindow, "#")[0])
	stored, _ := embeddingsStoreRows(t, rig.database)
	restarted := registeredSets(t, rig.database, setKey(configuredIdentity, itemblocks.TextOne, embed.DefaultDimension), nil)
	ageNamed(t, rig.database, rig.next.ID)
	recheck(t, Deps{Store: rig.database, Embedder: newSizedEmbedder(configuredIdentity, embed.DefaultDimension), Set: *restarted.State().Current, Sets: restarted})

	if dropped, cataloged := setDropped(t, rig.database, rig.next); !dropped || !cataloged {
		t.Fatalf("the recheck left the next set dropped %t, its catalog row kept %t; want both", dropped, cataloged)
	}
	var rows, marks, counts, indexes int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from embedding_set_rows where set_id = $1),
		       (select count(*) from embedding_windows_owed where set_id = $1),
		       (select count(*) from embedding_set_counts where set_id = $1) + (select count(*) from embedding_set_count_deltas where set_id = $1),
		       (select count(*) from pg_class where relname = any($2))`,
		rig.next.ID, vectorsets.IndexNames(rig.next)).Scan(&rows, &marks, &counts, &indexes); err != nil {
		t.Fatalf("read what is left of the next set: %v", err)
	}
	if rows != 0 || marks != 0 || counts != 0 || indexes != 0 {
		t.Errorf("the dropped next set keeps %d rows, %d owed marks, %d count rows and %d indexes, want none", rows, marks, counts, indexes)
	}
	if dropped, _ := setDropped(t, rig.database, rig.current); dropped {
		t.Errorf("the recheck dropped the current set")
	}
	if now, _ := embeddingsStoreRows(t, rig.database); now != stored {
		t.Errorf("the recheck left the current set %d rows, want the %d it held", now, stored)
	}
}

// The coverage loop's recheck marks the owners of a set its backfill did not finish
// (vectorsets.MarkOwners), as the boot does: a backfill that failed at the boot - here one whose
// context ended before its first page - leaves the next set unmarked (marked_at null) and its
// owner unmarked, and the next recheck of the current set's queue marks it and records marked_at.
func TestARecheckMarksASetWhoseBackfillFailed(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "RMRK")
	ctx := context.Background()
	owner := rig.indexedComment(t)
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := vectorsets.MarkOwners(ended, rig.database); err == nil {
		t.Fatalf("a backfill whose context had ended succeeded; the test cannot stand for a failed one")
	}
	marked := func() (bool, int) {
		t.Helper()
		var at bool
		var marks int
		if err := rig.database.Pool.QueryRow(ctx, `
			select (select marked_at is not null from embedding_sets where id = $1),
			       (select count(*) from embedding_windows_owed where set_id = $1 and owner_key = $2)`,
			rig.next.ID, owner).Scan(&at, &marks); err != nil {
			t.Fatalf("read the next set's marks: %v", err)
		}
		return at, marks
	}
	if at, marks := marked(); at || marks != 0 {
		t.Fatalf("after the failed backfill the next set is marked %t with %d marks of the comment, want neither", at, marks)
	}
	recheck(t, Deps{Store: rig.database, Embedder: rig.currentDeps.Embedder, Set: rig.current, Sets: rig.sets})
	if at, marks := marked(); !at || marks != 1 {
		t.Errorf("after the recheck the next set is marked %t with %d marks of the comment, want marked with one", at, marks)
	}
}
