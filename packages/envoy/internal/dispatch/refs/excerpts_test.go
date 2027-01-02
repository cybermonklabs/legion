package refs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOwedExcerptsAreFoundThroughTheDriftIndexAndRecordedOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]')`, document); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	if _, err := replaceRefs(ctx, tx, "artifact", document, text.Refs(text.ExtractAt("see dispatch://CORE-1 and dispatch://CORE-2", text.NewOrigins("https://dispatch.example"))), nil, true); err != nil {
		t.Fatalf("index mentions: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, nil)
	if err != nil || len(drifted) != 1 || drifted[0] != (ExcerptDrift{FromID: document, Version: 1}) {
		t.Fatalf("drift before recording = %#v, %v; want the document at version 1", drifted, err)
	}
	excerpt := model.GraphExcerpt{BlockID: "b1", Text: "see dispatch://CORE-1"}
	moved, err := recordAllExcerpts(ctx, database.Pool, document, 1, map[Target]model.GraphExcerpt{{Kind: "issue", ID: "CORE-1"}: excerpt})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if want := []Target{{Kind: "issue", ID: "CORE-1"}}; !slices.Equal(moved, want) {
		t.Fatalf("moved by the first record = %#v, want %#v", moved, want)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, nil); err != nil || len(drifted) != 0 {
		t.Fatalf("drift after recording = %#v, %v; want none", drifted, err)
	}
	if stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", []string{document}); err != nil || stored[document] != excerpt {
		t.Fatalf("stored = %#v, %v; want %#v", stored, err, excerpt)
	}
	if stored, _ := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-2", []string{document}); len(stored) != 0 {
		t.Fatalf("a mention in no block stored %#v; want none", stored)
	}
	requireFreshness(t, database.Pool, "the record of version 1", document, 1)

	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'v2', '[]')`, document); err != nil {
		t.Fatalf("write version 2 with no record, as an older binary would: %v", err)
	}
	if marked, err := MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 2 {
		t.Fatalf("marked stale = %d, %v; want both mentions", marked, err)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, nil); err != nil || len(drifted) != 1 || drifted[0].Version != 2 {
		t.Fatalf("drift after an older binary's version = %#v, %v; want the document at version 2", drifted, err)
	}
	if stored, _ := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", []string{document}); len(stored) != 0 {
		t.Fatalf("a mention owed an excerpt serves %#v; want no stored excerpt", stored)
	}
	requireFreshness(t, database.Pool, "the marking", document, 1)
	if marked, err := MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 0 {
		t.Fatalf("marking again = %d, %v; want none, owed rows being not stale", marked, err)
	}
}

func recordAllExcerpts(ctx context.Context, q BatchQueryer, fromID string, version int, excerpts map[Target]model.GraphExcerpt) ([]Target, error) {
	moved, more, err := RecordExcerpts(ctx, q, fromID, version, excerpts, math.MaxInt32)
	if more {
		return nil, errors.New("one write without a bound left some of the document's excerpts")
	}
	return moved, err
}

// TestExcerptsWrittenInPartsAreThoseOfOneWrite writes version 2 on a document that holds each kind of stored
// excerpt, once two references at a time and once whole. The writes in parts leave the document owed until the
// last of them, and then the two hold the same. Version 2 also has two excerpts with no reference, as many as
// one call takes, which must not keep the document owed for good.
func TestExcerptsWrittenInPartsAreThoseOfOneWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "CORE")
	cut := map[Target]model.GraphExcerpt{
		{Kind: "issue", ID: "CORE-98"}: {BlockID: "b98", Text: "no reference"},
		{Kind: "issue", ID: "CORE-99"}: {BlockID: "b99", Text: "no reference"},
	}
	stored := func(slug string) string {
		document, _ := createReferenceArtifact(t, tx, "", "CORE", slug)
		exec := func(sql string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, sql, args...); err != nil {
				t.Fatalf("write the document %s: %v", slug, err)
			}
		}
		exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]'), ($1, 2, 'v2', '[]')`, document)
		for number, held := range []struct {
			version       *int
			block, served string
			of            string
		}{
			{nil, "", "", "owed"}, {nil, "", "", "owed"}, {nil, "", "", "owed"}, {nil, "", "", "owed and no longer cited"},
			{new(1), "b5", "the same", "unchanged"}, {new(1), "b6", "before", "changed"},
			{new(1), "b7", "before", "no longer cited"}, {new(2), "b8", "of version 2", "of version 2"},
		} {
			target := Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", number+1)}
			exec(`insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text)
				values ('artifact', $1, $2, $3, $4, nullif($5, ''), nullif($6, ''))`,
				document, target.Kind, target.ID, held.version, held.block, held.served)
			switch held.of {
			case "owed", "changed":
				cut[target] = model.GraphExcerpt{BlockID: fmt.Sprintf("b%d", number+1), Text: "of version 2"}
			case "unchanged":
				cut[target] = model.GraphExcerpt{BlockID: held.block, Text: held.served}
			}
		}
		exec(`insert into reference_excerpt_owed (artifact_id, version) values ($1, 2)`, document)
		return document
	}
	whole, parts := stored("whole"), stored("parts")
	read := func(document string) (rows []string, owed, fresh bool) {
		t.Helper()
		if err := tx.QueryRow(ctx, `
			select array(select format('%s: version %s, %s, %s', to_id, excerpt_version, excerpt_block_id, excerpt_text)
			             from refs where from_kind = 'artifact' and from_id = $1 order by to_id),
			       exists (select from reference_excerpt_owed where artifact_id = $1::uuid),
			       exists (select from reference_excerpt_freshness where artifact_id = $1::uuid and version = 2)`, document,
		).Scan(&rows, &owed, &fresh); err != nil {
			t.Fatal(err)
		}
		return rows, owed, fresh
	}

	movedWhole, err := recordAllExcerpts(ctx, tx, whole, 2, cut)
	if err != nil {
		t.Fatal(err)
	}
	var movedInParts []Target
	for call := 1; ; call++ {
		moved, more, err := RecordExcerpts(ctx, tx, parts, 2, cut, 2)
		if err != nil {
			t.Fatal(err)
		}
		movedInParts = append(movedInParts, moved...)
		if last := call == 4; more == last {
			t.Fatalf("call %d of two references at a time says that it left some: %t, want the fourth to end the six to write", call, more)
		}
		if _, owed, fresh := read(parts); owed != more || fresh == more {
			t.Fatalf("after call %d the document is owed %t and fresh %t, want it owed until the last call alone", call, owed, fresh)
		}
		if !more {
			break
		}
	}
	slices.SortFunc(movedInParts, func(a, b Target) int { return strings.Compare(a.ID, b.ID) })
	if len(movedWhole) == 0 || !slices.Equal(movedInParts, movedWhole) {
		t.Errorf("the writes in parts moved %v, and the whole one %v", movedInParts, movedWhole)
	}
	wanted, _, _ := read(whole)
	if got, _, _ := read(parts); len(wanted) != 8 || !slices.Equal(got, wanted) {
		t.Errorf("the writes in parts left\n%s\nand the whole one\n%s", strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

func TestStoredExcerptsOfReadsOnlyTheDocumentsItIsGiven(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "CORE")
	excerpts := map[string]model.GraphExcerpt{}
	var documents []string
	for _, slug := range []string{"first", "second"} {
		document, _ := createReferenceArtifact(t, tx, "", "CORE", slug)
		if _, err := tx.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version)
			values ('artifact', $1, 'issue', 'CORE-1', 'b1', $2, 1)`, document, "The "+slug+" cites dispatch://CORE-1."); err != nil {
			t.Fatalf("cite CORE-1 from %s: %v", slug, err)
		}
		excerpts[document] = model.GraphExcerpt{BlockID: "b1", Text: "The " + slug + " cites dispatch://CORE-1."}
		documents = append(documents, document)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	first, second := documents[0], documents[1]

	if stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", documents); err != nil || len(stored) != 2 {
		t.Fatalf("StoredExcerptsOf both = %#v, %v; want both documents'", stored, err)
	}
	if stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", []string{first}); err != nil || len(stored) != 1 || stored[first] != excerpts[first] {
		t.Fatalf("StoredExcerptsOf the first = %#v, %v; want its excerpt alone", stored, err)
	}
	if stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", []string{referencedByMissingUUID}); err != nil || len(stored) != 0 {
		t.Fatalf("StoredExcerptsOf a document that cites nothing = %#v, %v; want none", stored, err)
	}
	recorder := &recordingQueryer{inner: database.Pool}
	if stored, err := StoredExcerptsOf(ctx, recorder, model.Actor{}, "issue", "CORE-1", nil); err != nil || len(stored) != 0 || len(recorder.statements) != 0 {
		t.Fatalf("StoredExcerptsOf no documents = %#v, %v after %d statements; want none, and no statement", stored, err, len(recorder.statements))
	}

	named := model.GraphExcerpt{Text: "second"}
	edges := []Edge{
		{GraphEdge: model.GraphEdge{Kind: "mentions", Node: model.GraphNode{Kind: "artifact", ID: second}}},
		{GraphEdge: model.GraphEdge{Kind: "attached_to", Node: model.GraphNode{Kind: "artifact", ID: first}, Excerpt: &named}},
	}
	edges[0].ReplaceExcerpt(&named, ExcerptSource{Head: "second"})
	recorder = &recordingQueryer{inner: database.Pool}
	if err := SetDocumentMentionExcerpts(ctx, recorder, model.Actor{}, Query{Direction: "in", Kind: "issue", ID: "CORE-1"}, edges); err != nil {
		t.Fatalf("set the document mention excerpts: %v", err)
	}
	if edges[0].Excerpt == nil || *edges[0].Excerpt != excerpts[second] || edges[0].Source() != (ExcerptSource{}) {
		t.Errorf("the second document's mention carries %#v from %#v; want its stored excerpt %#v from no source", edges[0].Excerpt, edges[0].Source(), excerpts[second])
	}
	if edges[1].Excerpt != &named {
		t.Errorf("the first document's attachment carries %#v; want its own excerpt", edges[1].Excerpt)
	}
	if len(recorder.statements) != 1 {
		t.Errorf("SetDocumentMentionExcerpts sent %d statements; want the one read of the second document's excerpt", len(recorder.statements))
	}
	recorder = &recordingQueryer{inner: database.Pool}
	if err := SetDocumentMentionExcerpts(ctx, recorder, model.Actor{}, Query{Direction: "in", Kind: "issue", ID: "CORE-1"}, edges[1:]); err != nil || len(recorder.statements) != 0 {
		t.Errorf("SetDocumentMentionExcerpts of no document's mention: %v after %d statements; want no statement", err, len(recorder.statements))
	}
}

func owedDocument(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'CORE project', 'alice') on conflict (key) do nothing`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	document, _ := createReferenceArtifact(t, tx, "", "CORE", slug)
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]')`, document); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	if _, err := replaceRefs(ctx, tx, "artifact", document, text.Refs(text.ExtractAt("see dispatch://CORE-1", text.NewOrigins("https://dispatch.example"))), nil, true); err != nil {
		t.Fatalf("index mentions: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return document
}

func backoffOf(t *testing.T, database *store.Store, document string, at time.Time) (version, attempts int, wait time.Duration) {
	t.Helper()
	var seconds float64
	if err := database.Pool.QueryRow(context.Background(), `
		select version, attempts, extract(epoch from next_attempt_at - $2::timestamptz)::float8
		from reference_excerpt_backoff where artifact_id = $1::uuid
	`, document, at).Scan(&version, &attempts, &seconds); err != nil {
		t.Fatalf("read the backoff of %s: %v", document, err)
	}
	return version, attempts, time.Duration(seconds * float64(time.Second))
}

func TestADeferredDocumentWaitsOutAGrowingBackoffKeyedByItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocument(t, database, "design")
	at := time.Date(2026, 3, 2, 14, 0, 0, 0, time.UTC)
	const base, ceiling = time.Hour, 6 * time.Hour
	for attempt, want := range []time.Duration{base, 2 * base, 4 * base, ceiling} {
		if err := DeferExcerptsAt(ctx, database.Pool, document, 1, base, ceiling, &at); err != nil {
			t.Fatalf("defer %d: %v", attempt+1, err)
		}
		version, attempts, wait := backoffOf(t, database, document, at)
		if version != 1 || attempts != attempt+1 || wait < want || wait > want+want/5 {
			t.Fatalf("after failure %d: version %d, attempts %d, next in %v; want version 1, attempts %d, next in [%v, %v]",
				attempt+1, version, attempts, wait, attempt+1, want, want+want/5)
		}
		if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, &at); err != nil || len(drifted) != 0 {
			t.Fatalf("drift while deferred = %#v, %v; want none", drifted, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set attempts = 5000`); err != nil {
		t.Fatal(err)
	}
	if err := DeferExcerptsAt(ctx, database.Pool, document, 1, base, ceiling, &at); err != nil {
		t.Fatalf("defer after many failures: %v", err)
	}
	if _, attempts, wait := backoffOf(t, database, document, at); attempts != 5001 || wait < ceiling || wait > ceiling+ceiling/5 {
		t.Fatalf("after many failures: attempts %d, next in %v; want 5001 and the ceiling", attempts, wait)
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &at); err != nil || !owed || wait != due.Sub(at) {
		t.Fatalf("next retry from %v = %v (owed %t), %v; want owed, %v, the wait to the deferred document's %v",
			at, wait, owed, err, due.Sub(at), due)
	}

	if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set next_attempt_at = $1::timestamptz - interval '1 second'`, at); err != nil {
		t.Fatal(err)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, &at); err != nil || len(drifted) != 1 || drifted[0] != (ExcerptDrift{FromID: document, Version: 1, BackedOff: true}) {
		t.Fatalf("drift once due = %#v, %v; want the document, backed off", drifted, err)
	}

	if _, err := database.Pool.Exec(ctx, `update reference_excerpt_backoff set next_attempt_at = $1::timestamptz + interval '1 hour'`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'v2', '[]')`, document); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	if drifted, err := DriftedExcerptsAt(ctx, database.Pool, 20, &at); err != nil || len(drifted) != 1 || drifted[0] != (ExcerptDrift{FromID: document, Version: 2, BackedOff: true}) {
		t.Fatalf("drift after a new version = %#v, %v; want the document at version 2, its old row no hold", drifted, err)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &at); err != nil || owed || wait != 0 {
		t.Fatalf("next retry with only an older version's row = %v (owed %t), %v; want none", wait, owed, err)
	}
	if err := DeferExcerptsAt(ctx, database.Pool, document, 2, base, ceiling, &at); err != nil {
		t.Fatalf("defer version 2: %v", err)
	}
	if version, attempts, wait := backoffOf(t, database, document, at); version != 2 || attempts != 1 || wait < base || wait > base+base/5 {
		t.Fatalf("after version 2's first failure: version %d, attempts %d, next in %v; want version 2, attempts 1, the base", version, attempts, wait)
	}
	if err := ClearExcerptBackoff(ctx, database.Pool, document); err != nil {
		t.Fatalf("clear: %v", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from reference_excerpt_backoff`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("backoff rows after clearing = %d, %v; want none", rows, err)
	}
}

func TestTheNextRetryDropsTheBackoffOfADocumentThatOwesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	settled, owed := owedDocument(t, database, "settled"), owedDocument(t, database, "owed")
	for _, document := range []string{settled, owed} {
		if err := DeferExcerptsAt(ctx, database.Pool, document, 1, time.Hour, 6*time.Hour, nil); err != nil {
			t.Fatalf("defer %s: %v", document, err)
		}
	}
	if _, err := recordAllExcerpts(ctx, database.Pool, settled, 1, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, owed).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.Equal(due) {
		t.Fatalf("next retry = %v, %v; want the owed document's %v", next, err, due)
	}
	var left []string
	rows, err := database.Pool.Query(ctx, `select artifact_id::text from reference_excerpt_backoff`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	rows.Close()
	if len(left) != 1 || left[0] != owed {
		t.Fatalf("backoff rows left = %v; want only the owed document %s", left, owed)
	}
	if _, err := recordAllExcerpts(ctx, database.Pool, owed, 1, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.IsZero() {
		t.Fatalf("next retry with nothing owed = %v, %v; want none", next, err)
	}
}

func TestTheNextRetryCountsNoBackoffOfAnOlderVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocument(t, database, "design")
	if err := DeferExcerptsAt(ctx, database.Pool, document, 1, time.Hour, 6*time.Hour, nil); err != nil {
		t.Fatalf("defer version 1: %v", err)
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&due); err != nil {
		t.Fatalf("read the deferral's next attempt: %v", err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.Equal(due) {
		t.Fatalf("next retry with version 1's own backoff = %v, %v; want its %v", next, err, due)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'v2', '[]')`, document); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	if next, err := NextExcerptRetry(ctx, database.Pool); err != nil || !next.IsZero() {
		t.Fatalf("next retry with only an older version's row = %v, %v; want none", next, err)
	}
}

const (
	owedChannel  = "dispatch_excerpts_owed"
	probeChannel = "refs_excerpt_probe"
)

func TestAMentionLeftOwedAnExcerptNotifies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	for _, channel := range []string{owedChannel, probeChannel} {
		if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	waited := testwait.Context(t)
	next := func() string {
		t.Helper()
		notification, err := listener.WaitForNotification(waited)
		if err != nil {
			t.Fatalf("wait for the next notification: %v", err)
		}
		return notification.Channel
	}
	silent := func(name string, write func() error) {
		t.Helper()
		if err := write(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, probeChannel); err != nil {
			t.Fatalf("send the probe after %s: %v", name, err)
		}
		if channel := next(); channel != probeChannel {
			t.Fatalf("%s announced itself on %s; want nothing before the probe", name, channel)
		}
	}
	document := owedDocument(t, database, "design")
	record := func() error { _, err := recordAllExcerpts(ctx, database.Pool, document, 1, nil); return err }
	if channel := next(); channel != owedChannel {
		t.Fatalf("an inserted mention owed an excerpt announced itself on %s, want %s", channel, owedChannel)
	}
	silent("recording its excerpt", record)
	silent("a comment's mention", func() error {
		_, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', gen_random_uuid()::text, 'issue', 'CORE-1')`)
		return err
	})
	for name, clear := range map[string]func() error{
		"ClearExcerpts": func() error { return clearExcerptsOnPool(ctx, database.Pool, document) },
		"a direct update": func() error {
			_, err := database.Pool.Exec(ctx, `update refs set excerpt_version = null where from_id = $1`, document)
			return err
		},
	} {
		silent("recording its excerpt before "+name, record)
		if err := clear(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if channel := next(); channel != owedChannel {
			t.Fatalf("%s left a mention owed and announced itself on %s, want %s", name, channel, owedChannel)
		}
	}
}

func TestRecordExcerptsReportsTheMentionsWhoseExcerptMoved(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := replaceRefs(ctx, tx, "artifact", document, text.Refs(text.ExtractAt("see dispatch://CORE-1, later dispatch://CORE-2", text.NewOrigins("https://dispatch.example"))), nil, true); err != nil {
		t.Fatalf("index mentions: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	core1, core2 := Target{Kind: "issue", ID: "CORE-1"}, Target{Kind: "issue", ID: "CORE-2"}
	record := func(version int, excerpts map[Target]model.GraphExcerpt) []Target {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, 'a version', '[]')`, document, version); err != nil {
			t.Fatalf("write version %d: %v", version, err)
		}
		moved, err := recordAllExcerpts(ctx, database.Pool, document, version, excerpts)
		if err != nil {
			t.Fatalf("record version %d: %v", version, err)
		}
		return moved
	}
	first := map[Target]model.GraphExcerpt{
		core1: {BlockID: "b1", Text: "see dispatch://CORE-1"},
		core2: {BlockID: "b2", Text: "later dispatch://CORE-2"},
	}
	if moved := record(1, first); !slices.Equal(moved, []Target{core1, core2}) {
		t.Fatalf("moved by the first record = %#v, want both mentions", moved)
	}
	rewritten := map[Target]model.GraphExcerpt{
		core1: {BlockID: "b1", Text: "now see dispatch://CORE-1"},
		core2: first[core2],
	}
	if moved := record(2, rewritten); !slices.Equal(moved, []Target{core1}) {
		t.Fatalf("moved by a rewritten block = %#v, want CORE-1 alone", moved)
	}
	if moved := record(3, rewritten); len(moved) != 0 {
		t.Fatalf("moved by unchanged blocks = %#v, want none", moved)
	}
	reblocked := map[Target]model.GraphExcerpt{
		core1: rewritten[core1],
		core2: {BlockID: "b3", Text: first[core2].Text},
	}
	if moved := record(4, reblocked); !slices.Equal(moved, []Target{core2}) {
		t.Fatalf("moved by a mention's new block = %#v, want CORE-2 alone", moved)
	}
	rows := documentRows(t, database.Pool, document)
	if got, want := rows["CORE-1"].excerpt, stamped(2, rewritten[core1]); got != want {
		t.Errorf("after version 4 the mention of CORE-1 holds %+v; want version 2's cut, unchanged since, %+v", got, want)
	}
	if got, want := rows["CORE-2"].excerpt, stamped(4, reblocked[core2]); got != want {
		t.Errorf("after version 4 the mention of CORE-2 holds %+v; want version 4's new block, %+v", got, want)
	}
	requireFreshness(t, database.Pool, "version 4", document, 4)
}

func TestRecordExcerptsKeepsAnExcerptOfTheSameVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]'), ($1, 2, 'v2', '[]')
	`, document); err != nil {
		t.Fatalf("write the document's versions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text) values
			('artifact', $1, 'issue', 'CORE-1', null, null, null),
			('artifact', $1, 'issue', 'CORE-2', 1, 'b2', 'the cut of version 1'),
			('artifact', $1, 'issue', 'CORE-3', 2, 'b3', 'the cut version 2 stored'),
			('artifact', $1, 'issue', 'CORE-4', 1, 'b4', 'a cut version 2 keeps')
	`, document); err != nil {
		t.Fatalf("write the document's mentions: %v", err)
	}

	moved, err := recordAllExcerpts(ctx, tx, document, 2, map[Target]model.GraphExcerpt{
		{Kind: "issue", ID: "CORE-1"}: {BlockID: "b1", Text: "a new cut"},
		{Kind: "issue", ID: "CORE-2"}: {BlockID: "b2", Text: "a new cut"},
		{Kind: "issue", ID: "CORE-3"}: {BlockID: "b3", Text: "a new cut"},
		{Kind: "issue", ID: "CORE-4"}: {BlockID: "b4", Text: "a cut version 2 keeps"},
	})
	if err != nil {
		t.Fatalf("record version 2: %v", err)
	}

	if want := []Target{{Kind: "issue", ID: "CORE-1"}, {Kind: "issue", ID: "CORE-2"}}; !slices.Equal(moved, want) {
		t.Fatalf("moved = %#v, want the owed mention and the older one, %#v", moved, want)
	}
	rows, err := tx.Query(ctx, `
		select to_id || ' v' || excerpt_version || ' ' || excerpt_text from refs
		where from_kind = 'artifact' and from_id = $1 order by to_id
	`, document)
	if err != nil {
		t.Fatalf("read the excerpts: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the excerpts: %v", err)
	}
	if want := []string{"CORE-1 v2 a new cut", "CORE-2 v2 a new cut", "CORE-3 v2 the cut version 2 stored", "CORE-4 v1 a cut version 2 keeps"}; !slices.Equal(stored, want) {
		t.Fatalf("the excerpts are %q, want %q", stored, want)
	}
	requireFreshness(t, tx, "the record of version 2", document, 2)
}

func TestQueuedExcerptsKeepAnExcerptOfTheSameVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "design")
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'v1', '[]'), ($1, 2, 'v2', '[]')
	`, document); err != nil {
		t.Fatalf("write the document's versions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text) values
			('artifact', $1, 'issue', 'CORE-1', null, null, null),
			('artifact', $1, 'issue', 'CORE-2', 1, 'b2', 'the cut of version 1'),
			('artifact', $1, 'issue', 'CORE-3', 2, 'b3', 'the cut version 2 stored'),
			('artifact', $1, 'issue', 'CORE-4', 1, 'b4', 'a cut version 2 keeps')
	`, document); err != nil {
		t.Fatalf("write the document's mentions: %v", err)
	}
	held := []Target{{Kind: "issue", ID: "CORE-1"}, {Kind: "issue", ID: "CORE-2"}, {Kind: "issue", ID: "CORE-3"}, {Kind: "issue", ID: "CORE-4"}}
	excerpts := map[Target]model.GraphExcerpt{
		held[0]: {BlockID: "b1", Text: "a new cut"},
		held[1]: {BlockID: "b2", Text: "a new cut"},
		held[2]: {BlockID: "b3", Text: "a new cut"},
		held[3]: {BlockID: "b4", Text: "a cut version 2 keeps"},
	}

	moved, _, err := ExcerptsMoved(ctx, tx, document, 2, held, excerpts)
	if err != nil {
		t.Fatalf("work out what version 2 moves: %v", err)
	}
	if want := held[:2]; !slices.Equal(moved, want) {
		t.Fatalf("moved = %#v, want the owed mention and the older one, %#v", moved, want)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueRecordExcerpts(b, document, 2, excerpts)
		return nil
	}); err != nil {
		t.Fatalf("record version 2: %v", err)
	}
	rows, err := tx.Query(ctx, `
		select to_id || ' v' || excerpt_version || ' ' || excerpt_text from refs
		where from_kind = 'artifact' and from_id = $1 order by to_id
	`, document)
	if err != nil {
		t.Fatalf("read the excerpts: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the excerpts: %v", err)
	}
	if want := []string{"CORE-1 v2 a new cut", "CORE-2 v2 a new cut", "CORE-3 v2 the cut version 2 stored", "CORE-4 v1 a cut version 2 keeps"}; !slices.Equal(stored, want) {
		t.Fatalf("the excerpts are %q, want %q", stored, want)
	}
	requireFreshness(t, tx, "the queued record of version 2", document, 2)
}

func clearExcerptsOnPool(ctx context.Context, pool *store.Pool, fromID string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		ClearExcerpts(b, fromID)
		return nil
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Postgres joins by nested loops, which take minutes at this size, where its statistics do not know
// the source of the references.
func TestThousandsOfExcerptsAreRecordedInSeconds(t *testing.T) {
	t.Parallel()
	const references = 13107
	database := storetest.Open(t)
	ctx := context.Background()
	setup, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Rollback(ctx)
	createReferenceProject(t, setup, "CORE")
	document, _ := createReferenceArtifact(t, setup, "", "CORE", "design")
	if err := setup.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	excerpts := make(map[Target]model.GraphExcerpt, references)
	held := make([]Target, 0, references)
	for i := 1; i <= references; i++ {
		target := Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", i)}
		held = append(held, target)
		excerpts[target] = model.GraphExcerpt{BlockID: fmt.Sprintf("block-%d", i), Text: "The new text."}
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, c := range []struct {
			name         string
			storedText   string
			storedAt     int
			wantsUpdates int64
		}{
			{"each excerpt changed", "The old text.", 1, references},
			{"each excerpt stands already", "The new text.", 2, 0},
		} {
			for _, whole := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, whole record %t, %s", c.name, whole, mode), func(t *testing.T) {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					if _, err := tx.Exec(ctx, `
						insert into refs (from_kind, from_id, to_kind, to_id, created_at, excerpt_version, excerpt_block_id, excerpt_text)
						select 'artifact', $1::text, 'issue', 'CORE-' || i, now(), $2::int, 'block-' || i, $3::text
						from generate_series(1, $4::int) as i
					`, document, c.storedAt, c.storedText, references); err != nil {
						t.Fatalf("store the references: %v", err)
					}
					if _, err := tx.Exec(ctx, `select set_config('plan_cache_mode', $1, true), set_config('statement_timeout', '10s', true)`, mode); err != nil {
						t.Fatal(err)
					}
					_, record, err := ExcerptsMoved(ctx, tx, document, 2, held, excerpts)
					if err != nil {
						t.Fatalf("read which excerpts differ: %v", err)
					}
					if whole {
						record = record.Whole()
					}
					updates := writePhase(t, tx, "record the excerpts of version 2", record.Queue)
					if updates != c.wantsUpdates {
						t.Errorf("the record updated %d references, want %d", updates, c.wantsUpdates)
					}
					var right int
					if err := tx.QueryRow(ctx, `
						select count(*) from refs
						where from_kind = 'artifact' and from_id = $1 and excerpt_version = 2
						  and excerpt_text = 'The new text.' and excerpt_block_id = 'block-' || split_part(to_id, '-', 2)
					`, document).Scan(&right); err != nil {
						t.Fatal(err)
					}
					if right != references {
						t.Errorf("%d references hold their new excerpt, want %d", right, references)
					}
				})
			}
		}
	}
}
