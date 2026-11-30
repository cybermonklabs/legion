package embedqueue

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The queue and the coverage pass of each vector set (dispatch://INFRA-5538, the plan's "Writers",
// and the check cc-next-set-queue): a live write reaches every live set and each set's queue
// embeds it at its own text and size, nothing of the embeddings store's set changes with no next
// set, and the background passes of two sets keep to their deployments' background shares.

// nextIdentity is a next embedder's identity: a deployment other than configuredIdentity's.
const nextIdentity = "azure:example.services.ai.azure.com/embed-v-5-0"

// nextDimension is a next set's size here: another size than the embeddings store's 1,536
// (embed.Dimension), so a vector of the other set's size fails the set's commit.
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
	sets, err := vectorsets.Register(context.Background(), database, vectorsets.Setup{Current: current, Next: next})
	if err != nil {
		t.Fatalf("register the vector sets: %v", err)
	}
	return sets.State()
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
	defer rows.Close()
	read := map[string]setRow{}
	for rows.Next() {
		var key string
		var row setRow
		if err := rows.Scan(&key, &row.text, &row.current, &row.dimension); err != nil {
			t.Fatalf("read the rows of %s: %v", set, err)
		}
		read[key] = row
	}
	if err := rows.Err(); err != nil {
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
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.Dimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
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
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.Dimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
	current, next := *state.Current, *state.Next
	const corpus = 10
	seedManyIssues(t, database, "BOTH", corpus, func(i int) string { return fmt.Sprintf("Corpus issue %d", i+1) })
	currentEmbedder := newSizedEmbedder(configuredIdentity, embed.Dimension)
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

// The issue triggers reach a set of the new store only from the moment its catalog row is visible
// to them, so an issue written before that and committed after the boot pass's insert has no row
// of the set until a later run of the coverage pass's steps adds it. Here such an issue is written
// with the trigger off, as a restore writes one, after the boot pass of the next set's queue (Run)
// has parked; the coverage loop's next recheck adds its row at the set's text version and the
// queue embeds it at the set's size. The set records that it holds every issue (issues_filled_at)
// only after a run that adds and repairs no row: neither the boot pass, which added an issue
// written with the trigger off before it, nor the recheck that added the missed one, but the
// recheck after that. Each recheck is reached as in
// TestTheIdentityRecheckDropsAVectorCommittedAfterAPassThatFoundNone: the test reads its moment on
// the queue's clock and moves the clock there.
func TestARecheckAddsAnIssueTheTriggerDidNotSendToTheNextSet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.Dimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension))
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
	if issuesFilled(t, database, next) {
		t.Errorf("the boot pass, which added MISS-2's row, recorded that %s holds every issue: only a run that adds and repairs no row may", next)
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
	if issuesFilled(t, database, next) {
		t.Errorf("the recheck that added MISS-3's row recorded that %s holds every issue: only a run that adds and repairs no row may", next)
	}

	fake.Set(armedRecheck(t, fake, first))
	testwait.Receive(t, "the coverage loop to park after its second recheck", parks)
	if !issuesFilled(t, database, next) {
		t.Errorf("the recheck that added and repaired no row left %s without issues_filled_at", next)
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
	state := registerSets(t, database, setKey(configuredIdentity, itemblocks.TextOne, embed.Dimension), nil)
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
		setKey(configuredIdentity, itemblocks.TextOne, embed.Dimension), setKey(configuredIdentity, itemblocks.TextTwo, nextDimension), configuredIdentity)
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
		setKey(configuredIdentity, itemblocks.TextOne, embed.Dimension), setKey(nextIdentity, itemblocks.TextTwo, nextDimension), nextIdentity)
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
