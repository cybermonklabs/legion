package refs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

func createReferenceProject(t *testing.T, tx pgx.Tx, key string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ($1, $2, 'alice')`, key, key+" project"); err != nil {
		t.Fatalf("create project %q: %v", key, err)
	}
}

func createReferenceIssue(t *testing.T, tx pgx.Tx, key, project string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'Reference issue', '{"kind":"user","id":"alice"}', 'U')
	`, key, project); err != nil {
		t.Fatalf("create issue %q: %v", key, err)
	}
}

func createReferenceArtifact(t *testing.T, tx pgx.Tx, issueKey, project, slug string) (string, string) {
	t.Helper()
	var id, refKey string
	var err error
	if issueKey == "" {
		err = tx.QueryRow(context.Background(), `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ($1, $2, $3, 'doc', '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, project, slug, slug).Scan(&id, &refKey)
	} else {
		err = tx.QueryRow(context.Background(), `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, $3, $4, 'doc', true, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, issueKey, project, slug, slug).Scan(&id, &refKey)
	}
	if err != nil {
		t.Fatalf("create artifact %q: %v", slug, err)
	}
	return id, refKey
}

func createReferenceComment(t *testing.T, tx pgx.Tx, issueKey string) string {
	t.Helper()
	var id string
	if err := tx.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', 'reference')
		returning id::text
	`, issueKey).Scan(&id); err != nil {
		t.Fatalf("create reference comment: %v", err)
	}
	return id
}

func insertReference(t *testing.T, tx pgx.Tx, fromKind, fromID, toKind, toID string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		values ($1, $2::uuid, '', 'mentions', $3, $4, now())
	`, fromKind, fromID, graphstore.StoredLinkKind(toKind), toID); err != nil {
		t.Fatalf("insert reference %s/%s -> %s/%s: %v", fromKind, fromID, toKind, toID, err)
	}
}

func TestReplaceWritesRefKeysAndSkipsExternalURLs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin replace transaction: %v", err)
	}
	defer tx.Rollback(ctx)

	const comment = "00000000-0000-4000-8000-0000000000c1"
	body := "see dispatch://CORE/artifact/design-notes and dispatch://OPS-2/artifact/spec and https://example.com"
	if _, err := replaceRefs(ctx, tx, "comment", comment, text.Refs(text.ExtractAt(body, text.NewOrigins("https://dispatch.example"))), nil, true); err != nil {
		t.Fatalf("replace references: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit references: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `
		select to_kind, to_id from text_links where from_kind = 'comment' and from_id = $1::uuid order by to_id
	`, comment)
	if err != nil {
		t.Fatalf("read replacement references: %v", err)
	}
	defer rows.Close()
	var got []struct {
		Kind string
		ID   string
	}
	for rows.Next() {
		var row struct {
			Kind string
			ID   string
		}
		if err := rows.Scan(&row.Kind, &row.ID); err != nil {
			t.Fatalf("scan replacement reference: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate replacement references: %v", err)
	}
	want := []struct {
		Kind string
		ID   string
	}{
		{Kind: "artifact", ID: "CORE/design-notes"},
		{Kind: "artifact", ID: "OPS-2/spec"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stored references = %#v; want %#v", got, want)
	}

	tx, err = database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin clear transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := replaceRefs(ctx, tx, "comment", comment, text.Refs(text.ExtractAt("", text.NewOrigins("https://dispatch.example"))), nil, true); err != nil {
		t.Fatalf("clear references: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit cleared references: %v", err)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from text_links where from_kind = 'comment' and from_id = $1::uuid`, comment).Scan(&count); err != nil {
		t.Fatalf("count cleared references: %v", err)
	}
	if count != 0 {
		t.Fatalf("references after clear = %d; want 0", count)
	}
}

func TestABlockTargetAtTheGrammarsBoundIsStoredWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	random := func(t *testing.T, length int) string {
		t.Helper()
		bytes := make([]byte, (length+1)/2)
		if _, err := rand.Read(bytes); err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(bytes)[:length]
	}
	for _, owner := range []string{"CORE-1", "CORE"} {
		t.Run(owner, func(t *testing.T) {
			const server = "https://dispatch.example"
			markdown := "See dispatch://" + owner + "/artifact/" + random(t, text.MaxTargetBytes-len(owner+"/#x")) + "#b-x.\n"
			located := text.ExtractAt(markdown, text.NewOrigins(server))
			if len(located) != 1 || located[0].Kind != "block" {
				t.Fatalf("the reference at the bound parsed as %#v, want one block", located)
			}
			if id := text.TargetID(located[0].Ref); len(id) != text.MaxTargetBytes {
				t.Fatalf("TargetID is %d bytes, want the bound %d", len(id), text.MaxTargetBytes)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := replaceRefs(ctx, tx, "comment", "00000000-0000-4000-8000-000000000000", text.Refs(text.ExtractAt(markdown, text.NewOrigins(server))), nil, true); err != nil {
				t.Fatalf("write the reference at the bound from a comment: %v", err)
			}
			createReferenceProject(t, tx, "ACME")
			citer, _ := createReferenceArtifact(t, tx, "", "ACME", "citer")
			citingBlock := random(t, text.MaxBlockIDBytes)
			blocks := []pmdoc.BlockOffset{{ID: citingBlock, Type: "paragraph", From: 0, To: len(markdown)}}
			if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, citer, 1, time.Now(), markdown, blocks, located, nil, text.Origins{}, TypedFacts{}); err != nil {
				t.Fatalf("write the reference at the bound from a block of %d bytes: %v", text.MaxBlockIDBytes, err)
			}
			var fromComment, fromBlock int
			if err := tx.QueryRow(ctx, `select length(to_id) from text_links where from_kind = 'comment' and to_kind = 'block'`).Scan(&fromComment); err != nil || fromComment != text.MaxTargetBytes {
				t.Fatalf("to_id of the comment's link is %d bytes (%v), want %d", fromComment, err, text.MaxTargetBytes)
			}
			if err := tx.QueryRow(ctx, `select length(to_id) from text_links where from_kind = 'artifact' and block_id = $1 and to_kind = 'block'`, citingBlock).Scan(&fromBlock); err != nil || fromBlock != text.MaxTargetBytes {
				t.Fatalf("to_id of the block's link is %d bytes (%v), want %d", fromBlock, err, text.MaxTargetBytes)
			}
		})
	}
}

func TestEveryTargetAtTheGrammarsBoundIsStoredWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	random := func(t *testing.T, length int) string {
		t.Helper()
		bytes := make([]byte, (length+1)/2)
		if _, err := rand.Read(bytes); err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(bytes)[:length]
	}
	digits := func(t *testing.T, length int) string {
		t.Helper()
		bytes := make([]byte, length)
		if _, err := rand.Read(bytes); err != nil {
			t.Fatal(err)
		}
		for index := range bytes {
			bytes[index] = '0' + bytes[index]%10
		}
		return string(bytes)
	}
	const server = "https://dispatch.example"
	references := []string{
		"dispatch://CORE-1" + digits(t, text.MaxTargetBytes-len("CORE-1")),
		"dispatch://CORE-1/artifact/" + random(t, text.MaxTargetBytes-len("CORE-1/")),
		"dispatch://CORE/artifact/" + random(t, text.MaxTargetBytes-len("CORE/")),
		"dispatch://agent/" + random(t, text.MaxTargetBytes-len("agent//x")) + "/artifact/x",
		"dispatch://CORE-1/ask/" + random(t, text.MaxTargetBytes),
		"dispatch://CORE-1/comment/" + random(t, text.MaxTargetBytes),
		"dispatch://CORE-1/message/" + random(t, text.MaxTargetBytes),
		"dispatch://CORE/artifact/plan-md/comment/" + random(t, text.MaxTargetBytes),
		"dispatch://CORE/component/" + random(t, text.MaxTargetBytes-len("CORE/")),
	}
	markdown := ""
	for _, reference := range references {
		markdown += "See " + reference + ".\n"
	}
	located := text.ExtractAt(markdown, text.NewOrigins(server))
	if len(located) != len(references) {
		t.Fatalf("%d references at the bound parsed as %d", len(references), len(located))
	}
	for _, item := range located {
		if id := text.TargetID(item.Ref); len(id) != text.MaxTargetBytes {
			t.Fatalf("TargetID of a %s is %d bytes, want the bound %d", item.Kind, len(id), text.MaxTargetBytes)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	citer, _ := createReferenceArtifact(t, tx, "", "ACME", "citer")
	requireStored := func(what, blockID string) {
		t.Helper()
		var count, shortest, longest int
		if err := tx.QueryRow(ctx, `
			select count(*), coalesce(min(length(to_id)), 0), coalesce(max(length(to_id)), 0) from text_links where block_id = $1
		`, blockID).Scan(&count, &shortest, &longest); err != nil {
			t.Fatal(err)
		}
		if count != len(references) || shortest != text.MaxTargetBytes || longest != text.MaxTargetBytes {
			t.Fatalf("text_links holds %d links of %s of %d to %d bytes, want %d of %d", count, what, shortest, longest, len(references), text.MaxTargetBytes)
		}
	}
	if _, err := replaceRefs(ctx, tx, "artifact", citer, text.Refs(text.ExtractAt(markdown, text.NewOrigins(server))), nil, true); err != nil {
		t.Fatalf("write the references at the bound from a document: %v", err)
	}
	requireStored("the whole text", "")
	citingBlock := random(t, text.MaxBlockIDBytes)
	blocks := []pmdoc.BlockOffset{{ID: citingBlock, Type: "paragraph", From: 0, To: len(markdown)}}
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, citer, 1, time.Now(), markdown, blocks, located, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("write the references at the bound from a block of %d bytes: %v", text.MaxBlockIDBytes, err)
	}
	requireStored("the block", citingBlock)
}

func TestEveryTargetIDIsTheNodeIDTheGraphStores(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	refKey := func(owner, values string, args ...any) string {
		t.Helper()
		var key string
		if err := tx.QueryRow(ctx, `insert into artifacts (`+owner+`, slug, name, kind, is_primary, created_by) values (`+values+`, 'doc', $3, '{"kind":"user","id":"alice"}') returning ref_key`, args...).Scan(&key); err != nil {
			t.Fatalf("create artifact %v: %v", args, err)
		}
		return key
	}
	spec := refKey("issue_key, project_key", "$1, 'CORE', $2, $2", "CORE-1", "spec", true)
	notes := refKey("issue_key, project_key", "$1, 'CORE', $2, $2", "CORE-1", "notes-md", false)
	handbook := refKey("project_key", "$1, $2, $2", "CORE", "handbook-md", false)
	shot := refKey("session_id", "$1, $2, $2", "01a1058e-f14f-7684-87eb-3dc885955551", "shot-png", false)
	if spec != "CORE-1/spec" || notes != "CORE-1/notes-md" || handbook != "CORE/handbook-md" || shot != "agent/01a1058e-f14f-7684-87eb-3dc885955551/shot-png" {
		t.Fatalf("the documents' ref_keys are %q, %q, %q and %q", spec, notes, handbook, shot)
	}
	const server, from = "https://dispatch.example", "00000000-0000-4000-8000-000000000000"
	for _, test := range []struct{ reference, kind, node string }{
		{"dispatch://CORE-1", "issue", "CORE-1"},
		{"dispatch://CORE-1/", "issue", "CORE-1"},
		{"dispatch://CORE-1/plan", "issue", "CORE-1"},
		{"https://dispatch.example/issues/CORE-1/conversation", "issue", "CORE-1"},
		{"https://dispatch.example/issues/CORE-1/artifact/notes-md?v=2", "artifact", notes},
		{"dispatch://CORE-1/spec", "artifact", spec},
		{"dispatch://CORE-1/artifact/notes-md@v2", "artifact", notes},
		{"dispatch://CORE/artifact/handbook-md", "artifact", handbook},
		{"dispatch://agent/01a1058e-f14f-7684-87eb-3dc885955551/artifact/shot-png@v3", "artifact", shot},
		{"dispatch://CORE-1/spec#b-ship%5Fit@v3", "block", spec + "#ship_it"},
		{"dispatch://CORE-1/artifact/notes-md#b-x", "block", notes + "#x"},
		{"https://dispatch.example/projects/CORE/documents/handbook-md#b-d%C3%A9", "block", handbook + "#dé"},
		{"dispatch://CORE/component/api", "component", "CORE/api"},
		{"dispatch://CORE-1/ask/a1", "ask", "a1"},
		{"dispatch://CORE/artifact/handbook-md/ask/a2", "ask", "a2"},
		{"dispatch://CORE-1/comment/c%3B1", "comment", "c;1"},
		{"https://dispatch.example/issues/CORE-1/spec?comment=c2", "comment", "c2"},
		{"dispatch://CORE-1/message/m1", "message", "m1"},
		{"dispatch://CORE-1/comment/c1#b-b2@v1", "comment_block", "comment/c1#b2"},
		{"dispatch://CORE/artifact/handbook-md/comment/c2#b-b%31", "comment_block", "comment/c2#b1"},
		{"https://dispatch.example/issues/CORE-1/messages/m1#b-b2", "message_block", "message/m1#b2"},
	} {
		t.Run(test.reference, func(t *testing.T) {
			ref, ok := text.ParseRef(test.reference, text.NewOrigins(server))
			target, _ := TargetOf(ref)
			if !ok || target.Kind != test.kind || target.ID != test.node {
				t.Fatalf("%s parsed as %#v (%t), whose target is %#v; want a %s at %q", test.reference, ref, ok, target, test.kind, test.node)
			}
			if _, err := replaceRefs(ctx, tx, "comment", from, text.Refs(text.ExtractAt("See "+test.reference+".", text.NewOrigins(server))), nil, true); err != nil {
				t.Fatalf("write the reference: %v", err)
			}
			var stored []string
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(to_kind || ' ' || to_id), '{}') from text_links where from_kind = 'comment' and from_id = $1::uuid`, from).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			want := test.kind + " " + test.node
			if test.kind == ItemComment.BlockKind() {
				want = "block " + test.node
			}
			if len(stored) != 1 || stored[0] != want {
				t.Fatalf("text_links stores %q, want only %q", stored, want)
			}
		})
	}
}

type provenanceRow struct {
	ToKind    string
	ToID      string
	Kind      string
	SourceSeq *int64
	CreatedAt time.Time
}

func readProvenance(t *testing.T, database *store.Store, fromKind, fromID string) []provenanceRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_kind, to_id, kind, source_seq, created_at from text_links
		where from_kind = $1 and from_id = $2::uuid order by to_kind, to_id
	`, fromKind, fromID)
	if err != nil {
		t.Fatalf("read provenance: %v", err)
	}
	defer rows.Close()
	var got []provenanceRow
	for rows.Next() {
		var row provenanceRow
		if err := rows.Scan(&row.ToKind, &row.ToID, &row.Kind, &row.SourceSeq, &row.CreatedAt); err != nil {
			t.Fatalf("scan provenance: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate provenance: %v", err)
	}
	return got
}

func Stamp(ctx context.Context, tx pgx.Tx, fromKind, fromID string, eventID int64) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
			queueStamp(b, fromKind, fromID, strconv.FormatInt(eventID, 10))
		})
		return nil
	})
}

func replaceRefs(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time, whole bool) ([]Target, error) {
	replacement, err := PlanReplace(ctx, tx, fromKind, fromID, found, insertedAt)
	if err != nil {
		return nil, err
	}
	if whole {
		replacement = replacement.SettlingForms()
	}
	if err := writeReplacement(ctx, tx, replacement); err != nil {
		return nil, err
	}
	return replacement.Changed(), nil
}

func replaceAndStamp(t *testing.T, database *store.Store, fromKind, fromID, body string, eventID int64, insertedAt *time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into events (id, seq, type, actor, payload, notify) overriding system value
		values ($1::bigint, $1::bigint, 'comment.edited', '{"kind":"user","id":"alice"}', '{}', false)`, eventID); err != nil {
		t.Fatalf("write the event of the references: %v", err)
	}
	if _, err := replaceRefs(ctx, tx, fromKind, fromID, text.Refs(text.ExtractAt(body, text.NewOrigins("https://dispatch.example"))), insertedAt, true); err != nil {
		t.Fatalf("replace references: %v", err)
	}
	if err := Stamp(ctx, tx, fromKind, fromID, eventID); err != nil {
		t.Fatalf("stamp references: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func recordReferenceEvents(t *testing.T, database *store.Store) (first, second int64) {
	t.Helper()
	for seq, id := range []*int64{&first, &second} {
		if err := database.Pool.QueryRow(context.Background(), `
			insert into events (seq, type, actor, payload, notify)
			values ($1, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false)
			returning id
		`, seq+1).Scan(id); err != nil {
			t.Fatalf("record event %d: %v", seq+1, err)
		}
	}
	return first, second
}

func TestReplaceReconcilesAndStampPreservesSurvivingProvenance(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const comment = "00000000-0000-4000-8000-0000000000c1"
	firstEvent, secondEvent := recordReferenceEvents(t, database)
	replaceAndStamp(t, database, "comment", comment, "see dispatch://CORE-1 and dispatch://CORE-1/ask/keep and dispatch://CORE-1/ask/keep", firstEvent, nil)
	first := readProvenance(t, database, "comment", comment)
	if len(first) != 2 {
		t.Fatalf("first write stored %#v; want two deduplicated edges", first)
	}
	for _, row := range first {
		if row.Kind != "mentions" || row.SourceSeq == nil || *row.SourceSeq != firstEvent {
			t.Fatalf("first write provenance = %#v; want mentions stamped with event %d", row, firstEvent)
		}
	}
	survivor := first[0]
	if survivor.ToKind != "ask" || survivor.ToID != "keep" {
		t.Fatalf("first rows = %#v; want ask/keep sorted first", first)
	}

	at := survivor.CreatedAt.Add(time.Second)
	replaceAndStamp(t, database, "comment", comment, "now dispatch://CORE-1/ask/keep and dispatch://OPS-2/spec", secondEvent, &at)
	second := readProvenance(t, database, "comment", comment)
	if len(second) != 2 {
		t.Fatalf("second write stored %#v; want the survivor and the new edge", second)
	}
	kept, added := second[1], second[0]
	if kept.ToKind != "ask" || kept.ToID != "keep" || !kept.CreatedAt.Equal(survivor.CreatedAt) || kept.SourceSeq == nil || *kept.SourceSeq != firstEvent {
		t.Fatalf("surviving edge = %#v; want created_at %v and source_seq %d preserved", kept, survivor.CreatedAt, firstEvent)
	}
	if added.ToKind != "artifact" || added.ToID != "OPS-2/spec" || added.SourceSeq == nil || *added.SourceSeq != secondEvent || !added.CreatedAt.Equal(at) {
		t.Fatalf("new edge = %#v; want artifact OPS-2/spec stamped with event %d and created at %v, after the survivor's %v", added, secondEvent, at, survivor.CreatedAt)
	}
}

func TestReplaceCreatesANewEdgeAtItsWritesNowWhenGivenNoMoment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const comment = "00000000-0000-4000-8000-0000000000c1"
	firstEvent, secondEvent := recordReferenceEvents(t, database)
	write := func(body string, eventID int64) time.Time {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		var now time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
			t.Fatalf("read the write's now(): %v", err)
		}
		if _, err := replaceRefs(ctx, tx, "comment", comment, text.Refs(text.ExtractAt(body, text.NewOrigins("https://dispatch.example"))), nil, true); err != nil {
			t.Fatalf("replace references: %v", err)
		}
		if err := Stamp(ctx, tx, "comment", comment, eventID); err != nil {
			t.Fatalf("stamp references: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return now
	}
	firstNow := write("see dispatch://CORE-1/ask/keep", firstEvent)
	first := readProvenance(t, database, "comment", comment)
	if len(first) != 1 || first[0].ToKind != "ask" || first[0].ToID != "keep" || !first[0].CreatedAt.Equal(firstNow) {
		t.Fatalf("first write stored %#v; want ask/keep created at the write's now() %v", first, firstNow)
	}
	secondNow := write("now dispatch://CORE-1/ask/keep and dispatch://OPS-2/spec", secondEvent)
	second := readProvenance(t, database, "comment", comment)
	if len(second) != 2 {
		t.Fatalf("second write stored %#v; want the survivor and the new edge", second)
	}
	kept, added := second[1], second[0]
	if kept.ToKind != "ask" || kept.ToID != "keep" || !kept.CreatedAt.Equal(firstNow) {
		t.Fatalf("surviving edge = %#v; want ask/keep still created at the first write's now() %v", kept, firstNow)
	}
	if added.ToKind != "artifact" || added.ToID != "OPS-2/spec" || !added.CreatedAt.Equal(secondNow) {
		t.Fatalf("new edge = %#v; want artifact OPS-2/spec created at the second write's now() %v", added, secondNow)
	}
}

func TestReplaceKeepsAnEdgeOfANodeKindThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	const comment = "00000000-0000-4000-8000-0000000000c1"
	insertReference(t, tx, "comment", comment, "future", "x#y")
	insertReference(t, tx, "comment", comment, "issue", "CORE-9")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}

	event, _ := recordReferenceEvents(t, database)
	replaceAndStamp(t, database, "comment", comment, "now see dispatch://CORE-1", event, nil)
	var targets []string
	for _, row := range readProvenance(t, database, "comment", comment) {
		targets = append(targets, row.ToKind+"/"+row.ToID)
	}
	if want := []string{"future/x#y", "issue/CORE-1"}; !reflect.DeepEqual(targets, want) {
		t.Fatalf("edges after the rewrite = %v; want %v", targets, want)
	}
}

func TestReferencedByIncludesArtifactSources(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	d1ID, d1RefKey := createReferenceArtifact(t, tx, "", "CORE", "d1")
	_, d2RefKey := createReferenceArtifact(t, tx, "", "CORE", "d2")
	commentID := createReferenceComment(t, tx, "CORE-1")
	insertReference(t, tx, "artifact", d1ID, "artifact", d2RefKey)
	insertReference(t, tx, "comment", commentID, "artifact", d2RefKey)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}

	got, err := ReferencedBy(ctx, database.Pool, model.ServerReader, d2RefKey, text.Origins{})
	if err != nil {
		t.Fatalf("read artifact sources: %v", err)
	}
	issueKey := "CORE-1"
	want := []model.ReferencedBy{
		{Kind: "artifact", ID: d1ID, Project: "CORE", Excerpt: "d1", RefKey: d1RefKey},
		{Kind: "comment", ID: commentID, IssueKey: &issueKey, Project: "CORE", Excerpt: "reference"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("referenced by = %#v; want %#v", got, want)
	}
}

func TestReferencedByListsAnAskCitingFromItsParts(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ctx := context.Background()
	_, refKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	ask := insertAsk(t, tx, "CORE-1", "Which transport?",
		model.AskOption{Label: "REST", Description: "as dispatch://" + refKey + " reads it"},
		model.AskOption{Label: "gRPC"})
	writeAskAnswer(t, tx, &ask, "bob", []string{"gRPC"}, "Ship it, as dispatch://"+refKey+" says.")
	indexAskPartsAt(t, tx, ask, 1)

	got, err := ReferencedBy(ctx, tx, model.ServerReader, refKey, text.Origins{})
	if err != nil {
		t.Fatalf("read the citers of %s: %v", refKey, err)
	}
	issueKey := "CORE-1"
	want := []model.ReferencedBy{{Kind: "ask", ID: ask.ID, IssueKey: &issueKey, Project: "CORE", Excerpt: "Which transport?"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("referenced by = %#v; want %#v", got, want)
	}
}

func TestGraphReadsSkipANodeKindThisBuildCannotAddress(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceProject(t, tx, "OPS")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	createReferenceIssue(t, tx, "OPS-1", "OPS")
	commentID := createReferenceComment(t, tx, "CORE-1")
	insertReference(t, tx, "comment", commentID, "issue", "CORE-1")
	insertReference(t, tx, "comment", commentID, "future", "x#y")
	execAll(t, tx, nil, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('future', 'x#y', 'future', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
	`, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'future', 'x#y', 'changed_by_run', 'issue', key, now(), '{"kind":"user","id":"alice"}', 0, true from issues
	`)
	var ties int
	if err := tx.QueryRow(ctx, `select count(*) from graph_ties where from_kind = 'future' and to_kind = 'issue'`).Scan(&ties); err != nil || ties != 2 {
		t.Fatalf("graph_ties answers %d edges of the unknown kind (%v), want one into each issue", ties, err)
	}

	incoming, err := Edges(ctx, tx, model.ServerReader, Query{Direction: "in", Kind: "issue", ID: "CORE-1"})
	if err != nil {
		t.Errorf("read CORE-1 backlinks: %v", err)
	} else if len(incoming) != 1 || incoming[0].Kind != "mentions" || incoming[0].Direction != "in" || incoming[0].Node.Kind != "comment" || incoming[0].Node.ID != commentID {
		t.Errorf("CORE-1 backlinks = %#v; want only the mention from comment %q", incoming, commentID)
	}

	outgoing, err := Edges(ctx, tx, model.ServerReader, Query{Direction: "out", Kind: "comment", ID: commentID})
	if err != nil {
		t.Errorf("read comment links: %v", err)
	} else if len(outgoing) != 1 || outgoing[0].Kind != "mentions" || outgoing[0].Direction != "out" || outgoing[0].Node.Kind != "issue" || outgoing[0].Node.ID != "CORE-1" {
		t.Errorf("comment links = %#v; want only the mention of CORE-1", outgoing)
	}

	unknownOnly, err := Edges(ctx, tx, model.ServerReader, Query{Direction: "in", Kind: "issue", ID: "OPS-1"})
	if err != nil {
		t.Errorf("read OPS-1 backlinks: %v", err)
	} else if unknownOnly == nil || len(unknownOnly) != 0 {
		t.Errorf("OPS-1 backlinks = %#v; want an empty list", unknownOnly)
	}

	counts, err := BacklinkCounts(ctx, tx, model.Actor{}, "issue", []string{"CORE-1", "OPS-1"}, nil)
	if err != nil {
		t.Errorf("count issue backlinks: %v", err)
	} else if want := map[string]int{"CORE-1": 1}; !reflect.DeepEqual(counts, want) {
		t.Errorf("issue backlink counts = %v; want %v", counts, want)
	}
	askCounts, err := BacklinkCounts(ctx, tx, model.Actor{}, "issue", []string{"CORE-1", "OPS-1"}, AskBacklinkExclusions)
	if err != nil {
		t.Errorf("count issue backlinks with the ask exclusions: %v", err)
	} else if want := map[string]int{"CORE-1": 1}; !reflect.DeepEqual(askCounts, want) {
		t.Errorf("issue backlink counts with the ask exclusions = %v; want %v", askCounts, want)
	}
	excluded, err := BacklinkCounts(ctx, tx, model.Actor{}, "issue", []string{"CORE-1", "OPS-1"}, []string{"mentions"})
	if err != nil {
		t.Errorf("count issue backlinks excluding mentions: %v", err)
	} else if len(excluded) != 0 {
		t.Errorf("issue backlink counts excluding mentions = %v; want none", excluded)
	}
}

func TestCountedChangesNamesCitedDocumentsWithinTheCap(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	runbookID, runbookKey := createReferenceArtifact(t, tx, "", "CORE", "runbook")
	specID, specKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	var shotID, shotKey string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('session-1', 'shot-png', 'shot.png', 'image', '{"kind":"session","id":"session-1"}')
		returning id::text, ref_key
	`).Scan(&shotID, &shotKey); err != nil {
		t.Fatalf("create agent artifact: %v", err)
	}

	changes, err := CountedChanges(ctx, tx, []Target{
		{Kind: "artifact", ID: runbookKey},
		{Kind: "issue", ID: "CORE-1"},
		{Kind: "artifact", ID: specKey},
		{Kind: "artifact", ID: "CORE/missing"},
		{Kind: "artifact", ID: shotKey},
		{Kind: "artifact", ID: runbookKey},
		{Kind: "block", ID: specKey + "#ship_it"},
		{Kind: "block", ID: "CORE/missing#intro"},
		{Kind: "block", ID: specKey + "#ship_it"},
	})
	if err != nil {
		t.Fatalf("resolve changed targets: %v", err)
	}
	want := model.ReferenceChanges{Targets: []model.ChangedReference{
		{Kind: "artifact", ID: runbookID, Ref: "dispatch://CORE/artifact/runbook"},
		{Kind: "issue", ID: "CORE-1"},
		{Kind: "artifact", ID: specID, Ref: "dispatch://CORE-1/spec"},
		{Kind: "artifact", ID: shotID, Ref: "dispatch://agent/session-1/artifact/shot-png"},
		{Kind: "block", ID: specKey + "#ship_it", ArtifactID: &specID, Ref: "dispatch://CORE-1/spec#b-ship%5Fit"},
	}}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("changed targets = %#v, want %#v", changes, want)
	}

	documents := make([]Target, 0, CountedChangeLimit+1)
	for index := range CountedChangeLimit + 1 {
		_, key := createReferenceArtifact(t, tx, "", "CORE", "doc-"+strconv.Itoa(index))
		documents = append(documents, Target{Kind: "artifact", ID: key})
	}
	for _, count := range []int{25, CountedChangeLimit} {
		named, err := CountedChanges(ctx, tx, documents[:count])
		if err != nil {
			t.Fatalf("resolve %d documents: %v", count, err)
		}
		if named.Truncated() || len(named.Targets) != count {
			t.Fatalf("%d documents named %d (truncated kinds %v), want every one", count, len(named.Targets), named.TruncatedKinds)
		}
	}
	pastCap, err := CountedChanges(ctx, tx, append(documents[:CountedChangeLimit+1:CountedChangeLimit+1],
		Target{Kind: "issue", ID: "CORE-1"}, Target{Kind: "block", ID: specKey + "#ship_it"}))
	if err != nil {
		t.Fatalf("resolve targets past the cap: %v", err)
	}
	wantPastCap := model.ReferenceChanges{
		Targets: []model.ChangedReference{
			{Kind: "issue", ID: "CORE-1"},
			{Kind: "block", ID: specKey + "#ship_it", ArtifactID: &specID, Ref: "dispatch://CORE-1/spec#b-ship%5Fit"},
		},
		TruncatedKinds: []string{"artifact"},
	}
	if !reflect.DeepEqual(pastCap, wantPastCap) {
		t.Fatalf("%d documents, an issue and a block = %#v, want %#v", CountedChangeLimit+1, pastCap, wantPastCap)
	}
	if payload := model.NewReferenceChangesPayload(pastCap); !payload.ReferencesChangedTruncated {
		t.Fatalf("payload past the cap = %#v, want the truncated flag set", payload)
	}
}

func TestCountedChangesNameTheIssueOfAChangedContentTarget(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	specID, specKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	runbookID, runbookKey := createReferenceArtifact(t, tx, "", "CORE", "runbook")
	askID, commentID, messageID, runbookAskID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	insertItemWithID(t, tx, ItemAsk, askID, "CORE-1")
	if _, err := tx.Exec(ctx, `
		insert into asks (id, artifact_id, author, question) values ($1, $2, '{"kind":"user","id":"alice"}', 'Which runbook?')
	`, runbookAskID, runbookID); err != nil {
		t.Fatalf("ask on the runbook: %v", err)
	}
	insertItemWithID(t, tx, ItemComment, commentID, "CORE-1")
	insertItemWithID(t, tx, ItemMessage, messageID, "CORE-1")

	issueKey := "CORE-1"
	issue := model.ChangedReference{Kind: "issue", ID: issueKey}
	ask := model.ChangedReference{Kind: "ask", ID: askID, IssueKey: &issueKey}
	blockOf := func(kind ItemKind, id string) Target {
		return Target{Kind: kind.BlockKind(), ID: itemBlockNodeID(kind, id, "b1")}
	}
	for _, test := range []struct {
		name   string
		target Target
		want   []model.ChangedReference
	}{
		{"a document of the issue", Target{Kind: "artifact", ID: specKey}, []model.ChangedReference{
			{Kind: "artifact", ID: specID, Ref: "dispatch://CORE-1/spec"}, issue,
		}},
		{"a block of that document", Target{Kind: "block", ID: specKey + "#b1"}, []model.ChangedReference{
			{Kind: "block", ID: specKey + "#b1", ArtifactID: &specID, Ref: BlockRef("dispatch://CORE-1/spec", "b1")}, issue,
		}},
		{"an ask of the issue", Target{Kind: "ask", ID: askID}, []model.ChangedReference{ask, issue}},
		{"a part of that ask", blockOf(ItemAsk, askID), []model.ChangedReference{ask, issue}},
		{"a comment of the issue", Target{Kind: "comment", ID: commentID}, []model.ChangedReference{issue}},
		{"a block of that comment", blockOf(ItemComment, commentID), []model.ChangedReference{issue}},
		{"a message of the issue", Target{Kind: "message", ID: messageID}, []model.ChangedReference{issue}},
		{"a block of that message", blockOf(ItemMessage, messageID), []model.ChangedReference{issue}},
		{"a document of a project, which no issue holds", Target{Kind: "artifact", ID: runbookKey}, []model.ChangedReference{
			{Kind: "artifact", ID: runbookID, Ref: "dispatch://CORE/artifact/runbook"},
		}},
		{"an ask on that document", Target{Kind: "ask", ID: runbookAskID}, []model.ChangedReference{
			{Kind: "ask", ID: runbookAskID, ArtifactID: &runbookID, Project: new("CORE")},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			changes, err := CountedChanges(ctx, tx, []Target{test.target})
			if err != nil {
				t.Fatalf("name what a change of %s %s moved: %v", test.target.Kind, test.target.ID, err)
			}
			if !reflect.DeepEqual(changes.Targets, test.want) || len(changes.TruncatedKinds) > 0 {
				t.Errorf("a change of %s %s names %q (truncated kinds %v); want %q",
					test.target.Kind, test.target.ID, changedLines(changes.Targets), changes.TruncatedKinds, changedLines(test.want))
			}
		})
	}

	t.Run("the content of more issues than CountedChangeLimit", func(t *testing.T) {
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
			from generate_series(2, $1::int + 2) n
		`, CountedChangeLimit); err != nil {
			t.Fatalf("create %d issues: %v", CountedChangeLimit+1, err)
		}
		rows, err := tx.Query(ctx, `
			insert into comments (issue_key, author, body)
			select 'CORE-' || n, '{"kind":"user","id":"alice"}', 'reference'
			from generate_series(2, $1::int + 2) n
			returning id::text
		`, CountedChangeLimit)
		if err != nil {
			t.Fatalf("comment on %d issues: %v", CountedChangeLimit+1, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the comments' ids: %v", err)
		}
		targets := make([]Target, len(ids))
		for index, id := range ids {
			targets[index] = Target{Kind: "comment", ID: id}
		}
		if len(targets) != CountedChangeLimit+1 {
			t.Fatalf("wrote %d comments; want one on each of %d issues", len(targets), CountedChangeLimit+1)
		}
		changes, err := CountedChanges(ctx, tx, targets)
		if err != nil {
			t.Fatalf("name what a change of %d comments moved: %v", len(targets), err)
		}
		if len(changes.Targets) > 0 || !slices.Equal(changes.TruncatedKinds, []string{"issue"}) {
			t.Errorf("a change of a comment of each of %d issues names %q (truncated kinds %v); want no target, and the kind issue truncated",
				len(targets), changedLines(changes.Targets), changes.TruncatedKinds)
		}
	})
}

func changedLines(references []model.ChangedReference) []string {
	lines := make([]string, len(references))
	for index, reference := range references {
		line := reference.Kind + " " + reference.ID
		if reference.IssueKey != nil {
			line += " issue " + *reference.IssueKey
		}
		if reference.ArtifactID != nil {
			line += " document " + *reference.ArtifactID
		}
		if reference.Ref != "" {
			line += " ref " + reference.Ref
		}
		if reference.Project != nil {
			line += " project " + *reference.Project
		}
		lines[index] = line
	}
	return lines
}

func TestMergeChangesNamesEachTargetOnceWithinTheCap(t *testing.T) {
	t.Parallel()
	issue := func(key string) model.ChangedReference { return model.ChangedReference{Kind: "issue", ID: key} }
	ask := model.ChangedReference{Kind: "ask", ID: "ask-1"}
	merged := MergeChanges(
		model.ReferenceChanges{Targets: []model.ChangedReference{issue("CORE-1"), ask}, TruncatedKinds: []string{"artifact"}},
		model.ReferenceChanges{Targets: []model.ChangedReference{
			issue("CORE-2"), issue("CORE-1"), {Kind: "artifact", ID: "doc"},
		}},
	)
	want := model.ReferenceChanges{
		Targets:        []model.ChangedReference{issue("CORE-1"), ask, issue("CORE-2")},
		TruncatedKinds: []string{"artifact"},
	}
	if !reflect.DeepEqual(merged, want) {
		t.Fatalf("merged = %#v, want %#v", merged, want)
	}
	if empty := MergeChanges(model.ReferenceChanges{}, model.ReferenceChanges{}); !reflect.DeepEqual(empty, model.ReferenceChanges{}) {
		t.Fatalf("two empty parts merged = %#v, want nothing named", empty)
	}

	first, second := model.ReferenceChanges{}, model.ReferenceChanges{Targets: []model.ChangedReference{ask}}
	for index := range CountedChangeLimit + 1 {
		part := &first
		if index%2 == 1 {
			part = &second
		}
		part.Targets = append(part.Targets, issue("CORE-"+strconv.Itoa(index+10)))
	}
	if pastCap := MergeChanges(first, second); !reflect.DeepEqual(pastCap, model.ReferenceChanges{
		Targets: []model.ChangedReference{ask}, TruncatedKinds: []string{"issue"},
	}) {
		t.Fatalf("%d issues over two parts merged = %#v, want the issue kind truncated and the ask named", CountedChangeLimit+1, pastCap)
	}
}
