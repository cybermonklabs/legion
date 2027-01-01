package refs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func makeLargeSpec(blocks ...string) string {
	const targetBytes = 45_793
	var b strings.Builder
	b.WriteString("# The rollout plan\n\n")
	for _, block := range blocks {
		b.WriteString(block)
		b.WriteString("\n\n")
	}
	for i := 0; b.Len() < targetBytes-200; i++ {
		fmt.Fprintf(&b, "Paragraph %d describes the rollout order, checks and ownership for this milestone.\n\n", i)
	}
	if fill := targetBytes - b.Len() - 1; fill > 0 {
		b.WriteString(strings.Repeat("x", fill))
	}
	b.WriteByte('\n')
	return b.String()
}

func TestAQuestionMapReadOfAnUnchangedVersionParsesNoMarkdown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	alice := model.Actor{Kind: "user", ID: "alice"}

	mustExec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	mustQueryID := func(sql string, args ...any) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatalf("query id %q: %v", sql, err)
		}
		return id
	}

	mustExec(`insert into projects (key, name, default_assignee) values ('CACHE', 'Cache project', 'alice')`)
	mustExec(`insert into issues (key, project_key, number, title, created_by, rank) values ('CACHE-1', 'CACHE', 1, 'Cache issue', '{"kind":"user","id":"alice"}', 'U')`)
	doc := mustQueryID(`
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CACHE-1', 'CACHE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`)
	otherDoc := mustQueryID(`
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CACHE-1', 'CACHE', 'other', 'other.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`)
	mustQueryID(`
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CACHE-1', '{"kind":"user","id":"alice"}', 'Q1?', 'q1', $1::uuid) returning id::text
	`, doc)
	q2 := mustQueryID(`
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CACHE-1', '{"kind":"user","id":"alice"}', 'Q2?', 'q2', $1::uuid) returning id::text
	`, doc)
	mustQueryID(`
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CACHE-1', '{"kind":"user","id":"alice"}', 'Q3?', 'q3', $1::uuid) returning id::text
	`, doc)

	block := func(id string) string { return ":::ask{#" + id + "}\nQuestion " + id + "?\n:::" }
	v1Text := makeLargeSpec(block("q1"), block("q2"))
	if len(v1Text) != 45_793 {
		t.Fatalf("control: v1Text is %d bytes, want 45793", len(v1Text))
	}
	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)`, doc, v1Text)

	cache := NewQuestionBlocksCache()
	sent := &storetest.SentStatements{}
	watched := storetest.SentStore(t, database, sent)

	mapConnection, err := watched.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the question-map connection: %v", err)
	}
	defer mapConnection.Release()

	readMap := func(c *QuestionBlocksCache, q store.Queryer, docID string) (QuestionMapMeta, int64, int64, []storetest.SentStatement) {
		t.Helper()
		beforeMD := c.MarkdownReads()
		beforeParse := c.BlockParses()
		beforeStmt := len(sent.Statements())
		meta, err := QuestionMap(ctx, q, alice, docID, c)
		if err != nil {
			t.Fatalf("QuestionMap(%s): %v", docID, err)
		}
		if blind := sent.Blind(); len(blind) != 0 {
			t.Fatalf("SentStatements blind: %v", blind)
		}
		var stmts []storetest.SentStatement
		for _, s := range sent.Statements()[beforeStmt:] {
			if s.SQL != storetest.PoolPing {
				stmts = append(stmts, s)
			}
		}
		return meta, int64(c.MarkdownReads() - beforeMD), int64(c.BlockParses() - beforeParse), stmts
	}

	assertMatchesCold := func(step string, got map[string]text.Ref) {
		t.Helper()
		cold := NewQuestionBlocksCache()
		coldMeta, err := QuestionMap(ctx, pool, alice, doc, cold)
		if err != nil {
			t.Fatalf("%s: cold read: %v", step, err)
		}
		if !reflect.DeepEqual(got, coldMeta.Questions) {
			t.Fatalf("%s: warm map %#v != cold map %#v", step, got, coldMeta.Questions)
		}
	}

	readStamp := func(docID string, num int) int64 {
		t.Helper()
		var stamp int64
		if err := pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_version_revisions where artifact_id = $1::uuid and number = $2`, docID, num).Scan(&stamp); err != nil {
			t.Fatalf("read stamp: %v", err)
		}
		return stamp
	}

	m1, md1, p1, stmts1 := readMap(cache, mapConnection, doc)
	if md1 != 1 || p1 != 1 {
		t.Fatalf("first read: markdown=%d parses=%d, want 1, 1", md1, p1)
	}
	if len(stmts1) != 1 {
		t.Fatalf("first read: %d statements, want 1", len(stmts1))
	}
	if stmts1[0].ResultBytes < 45_793 {
		t.Fatalf("first read: 1 statement of %d bytes, want >= 45793 bytes", stmts1[0].ResultBytes)
	}
	assertMatchesCold("v1 first read", m1.Questions)

	rec := &statementRecorder{Queryer: mapConnection}
	m2, md2, p2, stmts2 := readMap(cache, rec, doc)
	if md2 != 0 || p2 != 0 {
		t.Fatalf("second read at v1: markdown=%d parses=%d, want 0, 0", md2, p2)
	}
	if len(stmts2) != 1 {
		t.Fatalf("second read at v1: %d statements, want 1", len(stmts2))
	}
	if stmts2[0].ResultBytes >= 1024 {
		t.Fatalf("second read at v1: 1 statement of %d bytes, want under 1 KiB", stmts2[0].ResultBytes)
	}
	if !reflect.DeepEqual(m2.Questions, m1.Questions) {
		t.Fatalf("second read map %#v != first %#v", m2.Questions, m1.Questions)
	}
	wantStamp1 := readStamp(doc, 1)
	if len(rec.statements) != 1 {
		t.Fatalf("second read recorded %d statements, want 1", len(rec.statements))
	}
	if args := rec.statements[0].args; len(args) < 3 {
		t.Fatalf("second read's map statement bound %d arguments (%#v), want the document, the cached numbers and their stamps", len(args), args)
	}
	boundNums, okNums := rec.statements[0].args[1].([]int32)
	boundStamps, okStamps := rec.statements[0].args[2].([]int64)
	if !okNums || !okStamps || !slices.Equal(boundNums, []int32{1}) || !slices.Equal(boundStamps, []int64{wantStamp1}) {
		t.Fatalf("second read bound cached versions (%#v, %#v), want ([1], [%d])", rec.statements[0].args[1], rec.statements[0].args[2], wantStamp1)
	}
	mapConnection.Release()

	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 2, $2)`, doc, block("q1"))
	mV2, mdV2, pV2, _ := readMap(cache, watched.Pool, doc)
	if mdV2 != 1 || pV2 != 1 {
		t.Fatalf("insert v2 read 1: markdown=%d parses=%d, want 1, 1", mdV2, pV2)
	}
	assertMatchesCold("insert v2", mV2.Questions)
	_, mdV2b, pV2b, _ := readMap(cache, watched.Pool, doc)
	if mdV2b != 0 || pV2b != 0 {
		t.Fatalf("insert v2 read 2: markdown=%d parses=%d, want 0, 0", mdV2b, pV2b)
	}

	mustExec(`delete from artifact_versions where artifact_id = $1::uuid and number = 2`, doc)
	mBack1, mdBack1, pBack1, _ := readMap(cache, watched.Pool, doc)
	if mdBack1 != 0 || pBack1 != 0 {
		t.Fatalf("delete v2, back to v1: markdown=%d parses=%d, want 0, 0", mdBack1, pBack1)
	}
	assertMatchesCold("delete v2 back to v1", mBack1.Questions)

	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 2, $2)`, doc, block("q3"))
	mReuse2, mdReuse2, pReuse2, _ := readMap(cache, watched.Pool, doc)
	if mdReuse2 != 1 || pReuse2 != 1 {
		t.Fatalf("reuse v2 read 1: markdown=%d parses=%d, want 1, 1", mdReuse2, pReuse2)
	}
	assertMatchesCold("reuse v2", mReuse2.Questions)
	_, mdReuse2b, pReuse2b, _ := readMap(cache, watched.Pool, doc)
	if mdReuse2b != 0 || pReuse2b != 0 {
		t.Fatalf("reuse v2 read 2: markdown=%d parses=%d, want 0, 0", mdReuse2b, pReuse2b)
	}
	mustExec(`delete from artifact_versions where artifact_id = $1::uuid and number = 2`, doc)
	mBack1Again, mdBack1Again, pBack1Again, _ := readMap(cache, watched.Pool, doc)
	if mdBack1Again != 0 || pBack1Again != 0 {
		t.Fatalf("delete reused v2, back to v1: markdown=%d parses=%d, want 0, 0", mdBack1Again, pBack1Again)
	}
	assertMatchesCold("delete reused v2 back to v1", mBack1Again.Questions)

	mustExec(`update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, doc, block("q1")+"\n\n"+block("q2")+"\n\n"+block("q3"))
	mPlus, mdPlus, pPlus, _ := readMap(cache, watched.Pool, doc)
	if mdPlus != 1 || pPlus != 1 {
		t.Fatalf("raw markdown +1 block read 1: markdown=%d parses=%d, want 1, 1", mdPlus, pPlus)
	}
	assertMatchesCold("raw markdown +1", mPlus.Questions)
	_, mdPlus2, pPlus2, _ := readMap(cache, watched.Pool, doc)
	if mdPlus2 != 0 || pPlus2 != 0 {
		t.Fatalf("raw markdown +1 block read 2: markdown=%d parses=%d, want 0, 0", mdPlus2, pPlus2)
	}

	mustExec(`update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, doc, block("q1")+"\n\n"+block("q2"))
	mMinus, mdMinus, pMinus, _ := readMap(cache, watched.Pool, doc)
	if mdMinus != 1 || pMinus != 1 {
		t.Fatalf("raw markdown -1 block read 1: markdown=%d parses=%d, want 1, 1", mdMinus, pMinus)
	}
	assertMatchesCold("raw markdown -1", mMinus.Questions)
	_, mdMinus2, pMinus2, _ := readMap(cache, watched.Pool, doc)
	if mdMinus2 != 0 || pMinus2 != 0 {
		t.Fatalf("raw markdown -1 block read 2: markdown=%d parses=%d, want 0, 0", mdMinus2, pMinus2)
	}

	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 2, $2)`, doc, block("q3"))
	if _, md, p, _ := readMap(cache, watched.Pool, doc); md != 1 || p != 1 {
		t.Fatalf("warm v2 before swap: markdown=%d parses=%d, want 1, 1", md, p)
	}
	mustExec(`update artifact_versions set number = 99 where artifact_id = $1::uuid and number = 1`, doc)
	mustExec(`update artifact_versions set number = 1 where artifact_id = $1::uuid and number = 2`, doc)
	mustExec(`update artifact_versions set number = 2 where artifact_id = $1::uuid and number = 99`, doc)
	mSwap, mdSwap, pSwap, _ := readMap(cache, watched.Pool, doc)
	if mdSwap != 1 || pSwap != 1 {
		t.Fatalf("after swap read 1: markdown=%d parses=%d, want 1, 1", mdSwap, pSwap)
	}
	assertMatchesCold("after swap (v2 now has q1,q2)", mSwap.Questions)
	if _, md, p, _ := readMap(cache, watched.Pool, doc); md != 0 || p != 0 {
		t.Fatalf("after swap read 2: markdown=%d parses=%d, want 0, 0", md, p)
	}

	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)`, otherDoc, block("q2")+"\n\n"+block("q3"))
	if _, md, p, _ := readMap(cache, watched.Pool, otherDoc); md != 1 || p != 1 {
		t.Fatalf("warm otherDoc v1: markdown=%d parses=%d, want 1, 1", md, p)
	}
	mustExec(`update artifact_versions set artifact_id = $1::uuid, number = 3 where artifact_id = $2::uuid and number = 1`, doc, otherDoc)
	mMoved, mdMoved, pMoved, _ := readMap(cache, watched.Pool, doc)
	if mdMoved != 1 || pMoved != 1 {
		t.Fatalf("moved version read 1: markdown=%d parses=%d, want 1, 1", mdMoved, pMoved)
	}
	assertMatchesCold("moved version", mMoved.Questions)
	if _, md, p, _ := readMap(cache, watched.Pool, doc); md != 0 || p != 0 {
		t.Fatalf("moved version read 2: markdown=%d parses=%d, want 0, 0", md, p)
	}

	mustExec(`update artifact_versions set summary = 'changed' where artifact_id = $1::uuid and number = 3`, doc)
	if _, md, p, _ := readMap(cache, watched.Pool, doc); md != 0 || p != 0 {
		t.Fatalf("summary update: markdown=%d parses=%d, want 0, 0", md, p)
	}
	mustExec(`update artifact_versions set accepted_from = '00000000-0000-4000-8000-0000000000ab'::uuid where artifact_id = $1::uuid and number = 3`, doc)
	if _, md, p, _ := readMap(cache, watched.Pool, doc); md != 0 || p != 0 {
		t.Fatalf("accepted_from update: markdown=%d parses=%d, want 0, 0", md, p)
	}

	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 4, null)`, doc)
	if _, md, p, _ := readMap(cache, watched.Pool, doc); md != 0 || p != 0 {
		t.Fatalf("null markdown upload: markdown=%d parses=%d, want 0, 0", md, p)
	}

	beforeDocRev := mMoved.DocumentRev
	mustExec(`select by_hand.settle($1::uuid, 'answered', '{"text":"Monday"}')`, q2)
	mAns, mdAns, pAns, _ := readMap(cache, watched.Pool, doc)
	if mdAns != 0 || pAns != 0 {
		t.Fatalf("answer block ask: markdown=%d parses=%d, want 0, 0", mdAns, pAns)
	}
	if mAns.DocumentRev <= beforeDocRev {
		t.Fatalf("answer block ask did not move DocumentRev: before=%d after=%d", beforeDocRev, mAns.DocumentRev)
	}

	txOld, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin older snapshot: %v", err)
	}
	defer func() { _ = txOld.Rollback(ctx) }()
	var snapCheck int
	if err := txOld.QueryRow(ctx, `select 1`).Scan(&snapCheck); err != nil {
		t.Fatalf("pin snapshot: %v", err)
	}
	mustExec(`update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 3`, doc, block("q1"))
	mNewer, mdNewer, pNewer, _ := readMap(cache, pool, doc)
	if mdNewer != 1 || pNewer != 1 || len(mNewer.Questions) != 1 {
		t.Fatalf("newer snapshot read: md=%d p=%d questions=%#v", mdNewer, pNewer, mNewer.Questions)
	}
	mOlder, mdOlder, pOlder, _ := readMap(cache, txOld, doc)
	if mdOlder != 1 || pOlder != 1 || len(mOlder.Questions) != 2 {
		t.Fatalf("older snapshot read: md=%d p=%d questions=%#v; want 1, 1 and 2 questions", mdOlder, pOlder, mOlder.Questions)
	}
	_ = txOld.Rollback(ctx)
	mAfterOld, mdAfterOld, pAfterOld, _ := readMap(cache, pool, doc)
	if mdAfterOld != 0 || pAfterOld != 0 || !reflect.DeepEqual(mAfterOld.Questions, mNewer.Questions) {
		t.Fatalf("after older snapshot read: md=%d p=%d questions=%#v; want 0, 0 and %#v", mdAfterOld, pAfterOld, mAfterOld.Questions, mNewer.Questions)
	}

	cache2 := NewQuestionBlocksCache()
	mC2, mdC2, pC2, _ := readMap(cache2, pool, doc)
	if mdC2 != 1 || pC2 != 1 {
		t.Fatalf("second cache read 1: markdown=%d parses=%d, want 1, 1", mdC2, pC2)
	}
	assertMatchesCold("second cache", mC2.Questions)
	if _, md, p, _ := readMap(cache2, pool, doc); md != 0 || p != 0 {
		t.Fatalf("second cache read 2: markdown=%d parses=%d, want 0, 0", md, p)
	}

	entriesBeforeQueued, _ := cache.Stats()
	queued := queuedDocument{id: doc, markdown: block("q2") + "\n\n" + block("q3")}
	beforeMDQ := cache.MarkdownReads()
	beforeParseQ := cache.BlockParses()
	mQueued, err := QuestionMap(WithPending(ctx, queued), pool, alice, doc, cache)
	if err != nil {
		t.Fatalf("queued read: %v", err)
	}
	if cache.MarkdownReads()-beforeMDQ != 0 || cache.BlockParses()-beforeParseQ != 1 {
		t.Fatalf("queued read counters: markdown=%d parses=%d, want 0, 1", cache.MarkdownReads()-beforeMDQ, cache.BlockParses()-beforeParseQ)
	}
	if len(mQueued.Questions) != 2 {
		t.Fatalf("queued read questions = %#v, want q2 and q3", mQueued.Questions)
	}
	entriesAfterQueued, _ := cache.Stats()
	if entriesAfterQueued != entriesBeforeQueued {
		t.Fatalf("queued read changed cache entries from %d to %d", entriesBeforeQueued, entriesAfterQueued)
	}
	if mStored, md, p, _ := readMap(cache, pool, doc); md != 0 || p != 0 || len(mStored.Questions) != 1 {
		t.Fatalf("after queued read: md=%d p=%d questions=%#v; want 0, 0 and stored q1 alone", md, p, mStored.Questions)
	}

	dropDoc := mustQueryID(`
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CACHE-1', 'CACHE', 'ephemeral', 'ephemeral.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`)
	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, 'v1')`, dropDoc)
	_, _, _, _ = readMap(cache, pool, dropDoc)
	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 2, 'v2')`, dropDoc)
	_, _, _, _ = readMap(cache, pool, dropDoc)
	entriesBeforeDrop, _ := cache.Stats()
	mustExec(`delete from artifact_versions where artifact_id = $1::uuid`, dropDoc)
	mustExec(`delete from artifacts where id = $1::uuid`, dropDoc)
	mGone, _, _, _ := readMap(cache, pool, dropDoc)
	if mGone.Stored || mGone.Visible {
		t.Fatalf("removed document reported Stored=%v Visible=%v, want false, false", mGone.Stored, mGone.Visible)
	}
	entriesAfterDrop, _ := cache.Stats()
	if entriesBeforeDrop-entriesAfterDrop != 2 {
		t.Fatalf("document removal dropped %d entries (%d -> %d), want 2", entriesBeforeDrop-entriesAfterDrop, entriesBeforeDrop, entriesAfterDrop)
	}

	const otherDocs = 10_000
	var bulkIDs []string
	if err := storetest.WithoutStatementTimeout(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			with ins as (
				insert into artifacts (project_key, slug, name, kind, created_by)
				select 'CACHE', 'bulk-' || g, 'bulk-' || g || '.md', 'doc', '{"kind":"user","id":"alice"}'
				from generate_series(1, $1) g
				returning id
			), vers as (
				insert into artifact_versions (artifact_id, number, markdown)
				select id, 1, '# Bulk' from ins
				returning artifact_id
			)
			select artifact_id::text from vers
		`, otherDocs)
		if err != nil {
			return err
		}
		bulkIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatalf("seed %d other documents: %v", otherDocs, err)
	}
	if len(bulkIDs) != otherDocs {
		t.Fatalf("seeded %d bulk docs, want %d", len(bulkIDs), otherDocs)
	}
	for _, id := range bulkIDs {
		if _, err := QuestionMap(ctx, pool, alice, id, cache); err != nil {
			t.Fatalf("read bulk map %s: %v", id, err)
		}
	}
	entriesAfterBulk, bytesAfterBulk := cache.Stats()
	if entriesAfterBulk < otherDocs || bytesAfterBulk <= 0 {
		t.Fatalf("cache stats after %d bulk docs = (%d entries, %d bytes), want >= %d entries and > 0 bytes",
			otherDocs, entriesAfterBulk, bytesAfterBulk, otherDocs)
	}
	if _, md, p, _ := readMap(cache, watched.Pool, doc); md != 0 || p != 0 {
		t.Fatalf("after %d other documents' maps, read of first document moved markdown=%d parses=%d, want 0, 0 (no eviction)",
			otherDocs, md, p)
	}
}

func TestACachedVersionsQuestionBlocksHoldNoByteOfItsMarkdown(t *testing.T) {
	t.Parallel()
	markdown := makeLargeSpec(
		":::ask{#q1}\nWhich region goes first?\n:::",
		`:::ask{#q2 copied_from="00000000-0000-4000-8000-0000000000c1"}`+"\nWhich owner holds the rollout?\n:::",
	)
	start := uintptr(unsafe.Pointer(unsafe.StringData(markdown)))
	end := start + uintptr(len(markdown))
	inside := func(value string) bool {
		if value == "" {
			return false
		}
		at := uintptr(unsafe.Pointer(unsafe.StringData(value)))
		return at >= start && at < end
	}

	parsed := pmdoc.QuestionBlocks(markdown)
	if len(parsed) != 2 || parsed[0].ID != "q1" || parsed[1].ID != "q2" || parsed[1].CopiedFrom == "" {
		t.Fatalf("control: the markdown parses to %#v, want q1 and q2 copying an ask", parsed)
	}
	shared := false
	for _, block := range parsed {
		shared = shared || inside(block.ID) || inside(block.CopiedFrom)
	}
	if !shared {
		t.Fatalf("control: no string the parse answered slices the markdown, so this test could see no sharing: %#v", parsed)
	}

	cache := NewQuestionBlocksCache()
	answered, err := cache.versionBlocks("doc", 1, 1, &markdown, true, nil, 0)
	if err != nil {
		t.Fatalf("read the version's blocks: %v", err)
	}
	if !reflect.DeepEqual(answered, parsed) {
		t.Fatalf("the read answered %#v, want the parse's %#v", answered, parsed)
	}
	_, _, held, _ := cache.snapshot("doc", pmdoc.ServedSchema())
	kept, ok := held[1]
	if !ok || kept.stamp != 1 {
		t.Fatalf("the cache holds %#v for the version, want its blocks at stamp 1", held)
	}
	if !reflect.DeepEqual(kept.blocks, parsed) {
		t.Fatalf("the cache keeps %#v, want the parse's %#v", kept.blocks, parsed)
	}
	for _, block := range kept.blocks {
		for _, value := range []string{block.ID, block.CopiedFrom} {
			if inside(value) {
				t.Errorf("the cache keeps %q of block %s inside the markdown it was parsed from", value, block.ID)
			}
		}
	}
}

// A question-map read that began before Clear (the forget hook's) keeps none of the blocks it
// parses after it: after a restore, the same version and stamp of a document can come again with
// other markdown. A queued read begins when QueueQuestionMap makes its statement, and it parses the
// markdown when its batch is sent. A read begun after Clear keeps its blocks, which shows that the
// first read had blocks to keep.
func TestAQuestionMapReadBegunBeforeClearKeepsNoBlocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CLEAR', 'Clear project', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('CLEAR-1', 'CLEAR', 1, 'Clear issue', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("exec %q: %v", statement, err)
		}
	}
	var doc string
	if err := pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CLEAR-1', 'CLEAR', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&doc); err != nil {
		t.Fatalf("insert the document: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)`,
		doc, ":::ask{#q1}\nWhich region goes first?\n:::\n"); err != nil {
		t.Fatalf("insert version 1: %v", err)
	}

	cache := NewQuestionBlocksCache()
	read := func(clearBetween bool) (parsed uint64) {
		t.Helper()
		var meta QuestionMapMeta
		batch := &pgx.Batch{}
		QueueQuestionMap(ctx, batch, alice, doc, cache, &meta)
		if clearBetween {
			cache.Clear()
		}
		before := cache.MarkdownReads()
		if err := pool.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatalf("send the question-map read: %v", err)
		}
		if !meta.Stored || !meta.Visible {
			t.Fatalf("control: the read saw the document as stored %t, visible %t, want both", meta.Stored, meta.Visible)
		}
		return cache.MarkdownReads() - before
	}
	if parsed := read(true); parsed != 1 {
		t.Fatalf("control: the read begun before Clear parsed %d markdown texts of version 1, want 1", parsed)
	}
	if entries, _ := cache.Stats(); entries != 0 {
		t.Errorf("after Clear, the read begun before it kept %d versions' blocks, want 0", entries)
	}
	read(false)
	if entries, _ := cache.Stats(); entries != 1 {
		t.Errorf("control: a read begun after Clear kept %d versions' blocks, want 1", entries)
	}
}

func TestTheQuestionBlocksCacheDropsTheVersionReadLongestAgo(t *testing.T) {
	t.Parallel()
	markdown := ":::ask{#q1}\nWhich region goes first?\n:::\n"
	read := func(cache *QuestionBlocksCache, doc string, number int32) (parsed uint64) {
		t.Helper()
		before := cache.BlockParses()
		_, _, held, generation := cache.snapshot(doc, pmdoc.ServedSchema())
		text := &markdown
		if _, ok := held[number]; ok {
			text = nil
		}
		if blocks, err := cache.versionBlocks(doc, number, 1, text, true, held, generation); err != nil || len(blocks) != 1 {
			t.Fatalf("read version %d of %s: %d blocks (%v), want 1", number, doc, len(blocks), err)
		}
		return cache.BlockParses() - before
	}
	cache := NewQuestionBlocksCache()
	read(cache, "often", 1)
	_, one := cache.Stats()
	cache.bound = 10 * one
	for number := range int32(500) {
		read(cache, "edited", number)
		read(cache, fmt.Sprintf("document %d", number), 1)
		if parsed := read(cache, "often", 1); parsed != 0 {
			t.Fatalf("after %d other versions, the version read after each of them was parsed again", 2*number+2)
		}
		if entries, bytes := cache.Stats(); bytes > cache.bound || int64(entries)*one != bytes {
			t.Fatalf("after %d versions the cache holds %d versions and %d bytes, want at most %d bytes", 2*number+3, entries, bytes, cache.bound)
		}
	}
	if entries, _ := cache.Stats(); entries != 10 {
		t.Errorf("the cache holds %d versions, want the 10 that fit", entries)
	}
	if len(cache.docs) != 7 || len(cache.docs["edited"]) != 4 {
		t.Errorf("the cache holds %d documents and %d versions of the edited one, want 7 and 4", len(cache.docs), len(cache.docs["edited"]))
	}
	if parsed := read(cache, "edited", 0); parsed != 1 {
		t.Errorf("a version dropped long ago was parsed %d times, want once", parsed)
	}
}
