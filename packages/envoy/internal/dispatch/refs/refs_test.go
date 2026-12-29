package refs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	storetest.SetDefaultDecorators(asof.Decorate)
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
		insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4)
	`, fromKind, fromID, toKind, toID); err != nil {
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

	body := "see dispatch://CORE/artifact/design-notes and dispatch://OPS-2/artifact/spec and https://example.com"
	if _, err := replaceRefs(ctx, tx, "comment", "c1", text.Extract(body, text.NewOrigins("https://dispatch.example")), nil, true); err != nil {
		t.Fatalf("replace references: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit references: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `
		select to_kind, to_id from refs where from_kind = 'comment' and from_id = 'c1' order by to_id
	`)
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
	if _, err := replaceRefs(ctx, tx, "comment", "c1", text.Extract("", text.NewOrigins("https://dispatch.example")), nil, true); err != nil {
		t.Fatalf("clear references: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit cleared references: %v", err)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from refs where from_kind = 'comment' and from_id = 'c1'`).Scan(&count); err != nil {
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
			if _, err := replaceRefs(ctx, tx, "comment", "00000000-0000-4000-8000-000000000000", text.Extract(markdown, text.NewOrigins(server)), nil, true); err != nil {
				t.Fatalf("write the reference at the bound from a comment: %v", err)
			}
			createReferenceProject(t, tx, "ACME")
			citer, _ := createReferenceArtifact(t, tx, "", "ACME", "citer")
			citingBlock := random(t, text.MaxBlockIDBytes)
			blocks := []model.ArtifactBlock{{ID: citingBlock, Type: "paragraph", From: 0, To: len(markdown)}}
			if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, citer, 1, time.Now(), markdown, blocks, located, nil, text.Origins{}, TypedFacts{}); err != nil {
				t.Fatalf("write the reference at the bound from a block of %d bytes: %v", text.MaxBlockIDBytes, err)
			}
			var fromComment, fromBlock int
			if err := tx.QueryRow(ctx, `select length(to_id) from refs where to_kind = 'block'`).Scan(&fromComment); err != nil || fromComment != text.MaxTargetBytes {
				t.Fatalf("refs.to_id is %d bytes (%v), want %d", fromComment, err, text.MaxTargetBytes)
			}
			if err := tx.QueryRow(ctx, `select length(to_id) from block_refs where block_id = $1 and to_kind = 'block'`, citingBlock).Scan(&fromBlock); err != nil || fromBlock != text.MaxTargetBytes {
				t.Fatalf("block_refs.to_id is %d bytes (%v), want %d", fromBlock, err, text.MaxTargetBytes)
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
	if _, err := replaceRefs(ctx, tx, "artifact", citer, text.Extract(markdown, text.NewOrigins(server)), nil, true); err != nil {
		t.Fatalf("write the references at the bound from a document: %v", err)
	}
	citingBlock := random(t, text.MaxBlockIDBytes)
	blocks := []model.ArtifactBlock{{ID: citingBlock, Type: "paragraph", From: 0, To: len(markdown)}}
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, citer, 1, time.Now(), markdown, blocks, located, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("write the references at the bound from a block of %d bytes: %v", text.MaxBlockIDBytes, err)
	}
	for _, table := range []string{"refs", "block_refs"} {
		var count, shortest, longest int
		if err := tx.QueryRow(ctx, `select count(*), coalesce(min(length(to_id)), 0), coalesce(max(length(to_id)), 0) from `+table).Scan(&count, &shortest, &longest); err != nil {
			t.Fatal(err)
		}
		if count != len(references) || shortest != text.MaxTargetBytes || longest != text.MaxTargetBytes {
			t.Fatalf("%s holds %d edges of %d to %d bytes, want %d of %d", table, count, shortest, longest, len(references), text.MaxTargetBytes)
		}
	}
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
			if _, err := replaceRefs(ctx, tx, "comment", from, text.Extract("See "+test.reference+".", text.NewOrigins(server)), nil, true); err != nil {
				t.Fatalf("write the reference: %v", err)
			}
			var stored []string
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(to_kind || ' ' || to_id), '{}') from refs where from_kind = 'comment' and from_id = $1`, from).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if want := test.kind + " " + test.node; len(stored) != 1 || stored[0] != want {
				t.Fatalf("refs stores %q, want only %q", stored, want)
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
		select to_kind, to_id, kind, source_seq, created_at from refs
		where from_kind = $1 and from_id = $2 order by to_kind, to_id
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

func replaceAndStamp(t *testing.T, database *store.Store, fromKind, fromID, body string, eventID int64, insertedAt *time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := replaceRefs(ctx, tx, fromKind, fromID, text.Extract(body, text.NewOrigins("https://dispatch.example")), insertedAt, true); err != nil {
		t.Fatalf("replace references: %v", err)
	}
	if err := Stamp(ctx, tx, fromKind, fromID, eventID); err != nil {
		t.Fatalf("stamp references: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func TestReplaceReconcilesAndStampPreservesSurvivingProvenance(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	replaceAndStamp(t, database, "comment", "c1", "see dispatch://CORE-1 and dispatch://CORE-1/ask/keep and dispatch://CORE-1/ask/keep", 7, nil)
	first := readProvenance(t, database, "comment", "c1")
	if len(first) != 2 {
		t.Fatalf("first write stored %#v; want two deduplicated edges", first)
	}
	for _, row := range first {
		if row.Kind != "mentions" || row.SourceSeq == nil || *row.SourceSeq != 7 {
			t.Fatalf("first write provenance = %#v; want mentions stamped with event 7", row)
		}
	}
	survivor := first[0]
	if survivor.ToKind != "ask" || survivor.ToID != "keep" {
		t.Fatalf("first rows = %#v; want ask/keep sorted first", first)
	}

	at := survivor.CreatedAt.Add(time.Second)
	replaceAndStamp(t, database, "comment", "c1", "now dispatch://CORE-1/ask/keep and dispatch://OPS-2/spec", 9, &at)
	second := readProvenance(t, database, "comment", "c1")
	if len(second) != 2 {
		t.Fatalf("second write stored %#v; want the survivor and the new edge", second)
	}
	kept, added := second[1], second[0]
	if kept.ToKind != "ask" || kept.ToID != "keep" || !kept.CreatedAt.Equal(survivor.CreatedAt) || kept.SourceSeq == nil || *kept.SourceSeq != 7 {
		t.Fatalf("surviving edge = %#v; want created_at %v and source_seq 7 preserved", kept, survivor.CreatedAt)
	}
	if added.ToKind != "artifact" || added.ToID != "OPS-2/spec" || added.SourceSeq == nil || *added.SourceSeq != 9 || !added.CreatedAt.Equal(at) {
		t.Fatalf("new edge = %#v; want artifact OPS-2/spec stamped with event 9 and created at %v, after the survivor's %v", added, at, survivor.CreatedAt)
	}
}

func TestReplaceCreatesANewEdgeAtItsWritesNowWhenGivenNoMoment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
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
		if _, err := replaceRefs(ctx, tx, "comment", "c1", text.Extract(body, text.NewOrigins("https://dispatch.example")), nil, true); err != nil {
			t.Fatalf("replace references: %v", err)
		}
		if err := Stamp(ctx, tx, "comment", "c1", eventID); err != nil {
			t.Fatalf("stamp references: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return now
	}
	firstNow := write("see dispatch://CORE-1/ask/keep", 7)
	first := readProvenance(t, database, "comment", "c1")
	if len(first) != 1 || first[0].ToKind != "ask" || first[0].ToID != "keep" || !first[0].CreatedAt.Equal(firstNow) {
		t.Fatalf("first write stored %#v; want ask/keep created at the write's now() %v", first, firstNow)
	}
	secondNow := write("now dispatch://CORE-1/ask/keep and dispatch://OPS-2/spec", 9)
	second := readProvenance(t, database, "comment", "c1")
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
	insertReference(t, tx, "comment", "c1", "future", "x#y")
	insertReference(t, tx, "comment", "c1", "issue", "CORE-9")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}

	replaceAndStamp(t, database, "comment", "c1", "now see dispatch://CORE-1", 3, nil)
	var targets []string
	for _, row := range readProvenance(t, database, "comment", "c1") {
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
	insertReference(t, tx, "future", "x#y", "issue", "CORE-1")
	insertReference(t, tx, "comment", commentID, "future", "x#y")
	insertReference(t, tx, "future", "x#y", "issue", "OPS-1")

	incoming, err := Edges(ctx, tx, model.ServerReader, Query{Direction: "in", Kind: "issue", ID: "CORE-1", Kinds: []string{"mentions"}})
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

	changes, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, []Target{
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
		{Kind: "artifact", ID: runbookID, Ref: "dispatch://CORE/artifact/runbook", Project: new("CORE")},
		{Kind: "issue", ID: "CORE-1", Project: new("CORE")},
		{Kind: "artifact", ID: specID, Ref: "dispatch://CORE-1/spec", Project: new("CORE")},
		{Kind: "artifact", ID: shotID, Ref: "dispatch://agent/session-1/artifact/shot-png", Project: new("")},
		{Kind: "block", ID: specKey + "#ship_it", ArtifactID: &specID, Ref: "dispatch://CORE-1/spec#b-ship%5Fit", Project: new("CORE")},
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
		named, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, documents[:count])
		if err != nil {
			t.Fatalf("resolve %d documents: %v", count, err)
		}
		if named.Truncated() || len(named.Targets) != count {
			t.Fatalf("%d documents named %d (truncated kinds %v), want every one", count, len(named.Targets), named.TruncatedKinds)
		}
	}
	pastCap, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, append(documents[:CountedChangeLimit+1:CountedChangeLimit+1],
		Target{Kind: "issue", ID: "CORE-1"}, Target{Kind: "block", ID: specKey + "#ship_it"}))
	if err != nil {
		t.Fatalf("resolve targets past the cap: %v", err)
	}
	wantPastCap := model.ReferenceChanges{
		Targets: []model.ChangedReference{
			{Kind: "issue", ID: "CORE-1", Project: new("CORE")},
			{Kind: "block", ID: specKey + "#ship_it", ArtifactID: &specID, Ref: "dispatch://CORE-1/spec#b-ship%5Fit", Project: new("CORE")},
		},
		TruncatedKinds: []string{"artifact"}, TruncatedProjects: map[string]map[string]int{"artifact": {"CORE": CountedChangeLimit + 1}},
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
	askID, commentID, messageID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	insertItemWithID(t, tx, ItemAsk, askID, "CORE-1")
	insertItemWithID(t, tx, ItemComment, commentID, "CORE-1")
	insertItemWithID(t, tx, ItemMessage, messageID, "CORE-1")

	issueKey := "CORE-1"
	issue := model.ChangedReference{Kind: "issue", ID: issueKey, Project: new("CORE")}
	ask := model.ChangedReference{Kind: "ask", ID: askID, IssueKey: &issueKey, Project: new("CORE")}
	blockOf := func(kind ItemKind, id string) Target {
		return Target{Kind: kind.BlockKind(), ID: itemBlockNodeID(kind, id, "b1")}
	}
	for _, test := range []struct {
		name   string
		target Target
		want   []model.ChangedReference
	}{
		{"a document of the issue", Target{Kind: "artifact", ID: specKey}, []model.ChangedReference{
			{Kind: "artifact", ID: specID, Ref: "dispatch://CORE-1/spec", Project: new("CORE")}, issue,
		}},
		{"a block of that document", Target{Kind: "block", ID: specKey + "#b1"}, []model.ChangedReference{
			{Kind: "block", ID: specKey + "#b1", ArtifactID: &specID, Ref: BlockRef("dispatch://CORE-1/spec", "b1"), Project: new("CORE")}, issue,
		}},
		{"an ask of the issue", Target{Kind: "ask", ID: askID}, []model.ChangedReference{ask, issue}},
		{"a part of that ask", blockOf(ItemAsk, askID), []model.ChangedReference{ask, issue}},
		{"a comment of the issue", Target{Kind: "comment", ID: commentID}, []model.ChangedReference{issue}},
		{"a block of that comment", blockOf(ItemComment, commentID), []model.ChangedReference{issue}},
		{"a message of the issue", Target{Kind: "message", ID: messageID}, []model.ChangedReference{issue}},
		{"a block of that message", blockOf(ItemMessage, messageID), []model.ChangedReference{issue}},
		{"a document of a project, which no issue holds", Target{Kind: "artifact", ID: runbookKey}, []model.ChangedReference{
			{Kind: "artifact", ID: runbookID, Ref: "dispatch://CORE/artifact/runbook", Project: new("CORE")},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			changes, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, []Target{test.target})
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
		changes, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, targets)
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

func TestCountedChangesRecordsADocumentAsksPlacement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "questions")
	ask := uuid.NewString()
	if _, err := tx.Exec(ctx, `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Public?')`, ask, document); err != nil {
		t.Fatal(err)
	}
	changes, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, []Target{{Kind: "ask", ID: ask}})
	if err != nil {
		t.Fatal(err)
	}
	want := []model.ChangedReference{{Kind: "ask", ID: ask, ArtifactID: &document, Project: new("CORE")}}
	if !reflect.DeepEqual(changes.Targets, want) {
		t.Fatalf("document ask changes = %#v, want %#v", changes.Targets, want)
	}
}

// The rows of the release before this one have no keys until the fill reaches them, and the events that cite them stay.
func TestCountedChangesOfUnfilledRowsNameTheProjectThatTheirKeysWould(t *testing.T) {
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
	spec, specKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	runbook, runbookKey := createReferenceArtifact(t, tx, "", "CORE", "runbook")
	var file, fileKey string
	if err := tx.QueryRow(ctx, `insert into artifacts (session_id, slug, name, kind, created_by)
		values ('session-1', 'shot-png', 'shot.png', 'image', '{"kind":"session","id":"session-1"}')
		returning id::text, ref_key`).Scan(&file, &fileKey); err != nil {
		t.Fatal(err)
	}
	onIssue, onDocument := uuid.NewString(), uuid.NewString()
	insertItemWithID(t, tx, ItemAsk, onIssue, "CORE-1")
	if _, err := tx.Exec(ctx, `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Public?')`, onDocument, runbook); err != nil {
		t.Fatal(err)
	}
	targets := []Target{
		{Kind: "artifact", ID: specKey}, {Kind: "block", ID: specKey + "#b1"}, {Kind: "artifact", ID: runbookKey},
		{Kind: "artifact", ID: fileKey}, {Kind: "ask", ID: onIssue}, {Kind: "ask", ID: onDocument},
	}
	filled, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, targets)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`update asks set project_key = null`,
		`update artifacts set subject_project = null, owner = null, parties = null`,
		`set local session_replication_role = origin`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	unfilled, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, targets)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unfilled, filled) {
		t.Errorf("the changes without keys = %#v, want those with keys, %#v", unfilled, filled)
	}
	named := map[string]string{}
	for _, reference := range unfilled.Targets {
		if reference.Project == nil {
			t.Fatalf("%s %s records no project", reference.Kind, reference.ID)
		}
		named[reference.ID] = *reference.Project
	}
	// The file of a conversation is the control: it belongs to no project, with keys or without.
	if want := map[string]string{
		spec: "CORE", specKey + "#b1": "CORE", runbook: "CORE", file: "", onIssue: "CORE", onDocument: "CORE", "CORE-1": "CORE",
	}; !maps.Equal(named, want) {
		t.Errorf("the projects named without keys = %v, want %v", named, want)
	}
}

// TestMergedChangesCountAProjectsItemOnce: two parts of one write name the same items. Their counts are of the items, not
// of the names, or a full member would be told of a cut that the items they see do not make.
func TestMergedChangesCountAProjectsItemOnce(t *testing.T) {
	t.Parallel()
	issues := func(project string, from, to int) []model.ChangedReference {
		var named []model.ChangedReference
		for number := from; number <= to; number++ {
			named = append(named, model.ChangedReference{Kind: "issue", ID: project + "-" + strconv.Itoa(number), Project: &project})
		}
		return named
	}
	cut := func(projects map[string]int) model.ReferenceChanges {
		return model.ReferenceChanges{TruncatedKinds: []string{"issue"}, TruncatedProjects: map[string]map[string]int{"issue": projects}}
	}
	for name, test := range map[string]struct {
		first, second model.ReferenceChanges
		want          map[string]int
	}{
		"two lists that pass the cap together": {
			model.ReferenceChanges{Targets: slices.Concat(issues("OPEN", 1, 60), issues("SHUT", 1, 10))},
			model.ReferenceChanges{Targets: slices.Concat(issues("OPEN", 1, 60), issues("SHUT", 11, 41))},
			map[string]int{"OPEN": 60, "SHUT": 41},
		},
		"two cut kinds":         {cut(map[string]int{"OPEN": 101}), cut(map[string]int{"OPEN": 120, "SHUT": 3}), map[string]int{"OPEN": 120, "SHUT": 3}},
		"a cut kind and a list": {cut(map[string]int{"OPEN": 101}), model.ReferenceChanges{Targets: issues("OPEN", 1, 60)}, map[string]int{"OPEN": 101}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if merged := MergeChanges(test.first, test.second); !merged.Truncated() || !reflect.DeepEqual(merged.TruncatedProjects["issue"], test.want) {
				t.Errorf("the merged event keeps the kinds %v and the counts %v, want the kind issue and %v", merged.TruncatedKinds, merged.TruncatedProjects, test.want)
			}
		})
	}
}

// TestPastTheCapOnlyWhatEveryWriterSeesIsCounted: a text names as many issues of one project as an event lists, and one
// of another, which only alice sees once it is private. While both are public the event names the kind alone, whoever
// wrote it, also a person that Dispatch keeps no record of.
func TestPastTheCapOnlyWhatEveryWriterSeesIsCounted(t *testing.T) {
	t.Parallel()
	type counted struct {
		Targets, Beside int
		Cut             bool
	}
	server, alice, bob, stranger := []model.Actor(nil), model.BrowserActor("alice"), model.BrowserActor("bob"), model.BrowserActor("stranger")
	kindAlone := counted{Cut: true}
	kindAndPublic, listed := counted{Beside: CountedChangeLimit, Cut: true}, counted{Targets: CountedChangeLimit, Beside: 1}
	for _, test := range []struct {
		visibility string
		want       []counted
		writers    [][]model.Actor
	}{
		{"public", []counted{kindAlone, kindAlone, kindAlone, kindAlone}, [][]model.Actor{server, {alice}, {alice, bob}, {stranger}}},
		{"private", []counted{kindAndPublic, kindAndPublic, listed, listed}, [][]model.Actor{server, {alice}, {bob}, {alice, bob}}},
	} {
		t.Run(test.visibility, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tx, err := storetest.Open(t).Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			for _, statement := range []string{
				`insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full')
					on conflict (email) do update set member_kind = excluded.member_kind`,
				`insert into projects (key, name, default_assignee, visibility) values
					('OPEN', 'Open', 'alice', 'public'), ('SHUT', 'Shut', 'alice', '` + test.visibility + `')`,
				`insert into project_access (project_key, principal_kind, principal, added_by)
					values ('SHUT', 'person', 'alice', '{"kind":"user","id":"alice"}')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
					select p || '-' || n, p, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
					from unnest(array['OPEN', 'SHUT']) p cross join generate_series(1, 100) n`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			targets := []Target{{Kind: "issue", ID: "SHUT-1"}}
			for number := range CountedChangeLimit {
				targets = append(targets, Target{Kind: "issue", ID: "OPEN-" + strconv.Itoa(number+1)})
			}
			for index, writers := range test.writers {
				changes, err := CountedChanges(WithWriters(ctx, writers), tx, store.OwnerWritesTextReferences, targets)
				if err != nil {
					t.Fatal(err)
				}
				if got := (counted{len(changes.Targets), len(changes.Beside), changes.Truncated()}); got != test.want[index] {
					t.Errorf("written by %+v: %+v, want %+v", writers, got, test.want[index])
				}
				if public := changes.TruncatedProjects != nil; public != (test.visibility == "public") {
					t.Errorf("written by %+v, SHUT %s: the event keeps the counts %v, want them only where more public issues than the cap are named",
						writers, test.visibility, changes.TruncatedProjects)
				}
				if merged := MergeChanges(changes, changes); !reflect.DeepEqual(merged, changes) {
					t.Errorf("written by %+v: the changes merged with themselves are %+v, want %+v", writers, merged, changes)
				}
			}
		})
	}
}

func TestCountedChangesRecordsTheProjectOfADocumentsAsk(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	document, _ := createReferenceArtifact(t, tx, "", "CORE", "questions")
	ask := uuid.NewString()
	if _, err := tx.Exec(ctx, `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Public?')`, ask, document); err != nil {
		t.Fatal(err)
	}
	changes, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, []Target{{Kind: "ask", ID: ask}})
	if err != nil {
		t.Fatal(err)
	}
	want := []model.ChangedReference{{Kind: "ask", ID: ask, ArtifactID: &document, Project: new("CORE")}}
	if !reflect.DeepEqual(changes.Targets, want) {
		t.Fatalf("document ask changes = %#v, want %#v", changes.Targets, want)
	}
}

// TestCountedChangesRecordsTheProjectOfARowWithoutKeys: an event keeps for good what it is written with, so a target
// that the key fill has not reached is stored with the project of its issue or document, never with an empty one.
func TestCountedChangesRecordsTheProjectOfARowWithoutKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	spec, specKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	runbook, runbookKey := createReferenceArtifact(t, tx, "", "CORE", "runbook")
	onIssue, onDocument := uuid.NewString(), uuid.NewString()
	issueKey := "CORE-1"
	if _, err := tx.Exec(ctx, `insert into asks (id, issue_key, artifact_id, author, question)
		values ($1::uuid, $3, null, '{"kind":"user","id":"alice"}', 'On the issue?'),
		       ($2::uuid, null, $4::uuid, '{"kind":"user","id":"alice"}', 'On the runbook?')`, onIssue, onDocument, issueKey, runbook); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`update asks set project_key = null`,
		`update artifacts set subject_project = null`,
		`set local session_replication_role = origin`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var keyless int
	if err := tx.QueryRow(ctx, `select (select count(*) from asks where coalesce(project_key, '') = '')
		+ (select count(*) from artifacts where coalesce(subject_project, '') = '')`).Scan(&keyless); err != nil || keyless != 4 {
		t.Fatalf("the stored key alone gives %d of the 4 targets an empty project (%v), so this test proves nothing", keyless, err)
	}
	changes, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, []Target{
		{Kind: "ask", ID: onIssue}, {Kind: "ask", ID: onDocument}, {Kind: "artifact", ID: specKey}, {Kind: "artifact", ID: runbookKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]string{}
	for _, target := range changes.Targets {
		if target.Project != nil {
			named[target.ID] = *target.Project
		}
	}
	for name, id := range map[string]string{
		"the question on the issue": onIssue, "the question on the document": onDocument, "the issue's spec": spec, "the project's document": runbook,
	} {
		if named[id] != "CORE" {
			t.Errorf("%s is stored with the project %q, want CORE", name, named[id])
		}
	}
}

// citingTexts is a document and a comment whose paragraphs each cite one issue.
type citingTexts struct {
	tx                pgx.Tx
	document, comment string
}

const documentLinks, documentReferences, commentLinks, commentReferences = "the document's links", "the document's references", "the comment's links", "the comment's references"

func createCitedIssues(t *testing.T, tx pgx.Tx, count int) {
	t.Helper()
	createReferenceProject(t, tx, "CORE")
	if _, err := tx.Exec(context.Background(), `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue', '{"kind":"user","id":"alice"}', lpad(n::text, 6, '0') from generate_series(1, $1::int) n`, count); err != nil {
		t.Fatalf("create %d issues: %v", count, err)
	}
}

func createCitingTexts(t *testing.T, tx pgx.Tx, issue string) citingTexts {
	t.Helper()
	document, _ := createReferenceArtifact(t, tx, issue, "CORE", "notes")
	return citingTexts{tx: tx, document: document, comment: createReferenceComment(t, tx, issue)}
}

// save writes a version of both texts, whose paragraph b<n> cites the issue of the nth number, and hands each of its
// four writes to write by name.
func (c citingTexts) save(t *testing.T, version int, issues []int, write func(name string, queue func() error)) {
	t.Helper()
	ctx, origins := context.Background(), text.NewOrigins("https://dispatch.example")
	parts := []part{{"last", "paragraph", "Nothing is cited here."}}
	for index, issue := range issues {
		parts = append(parts, part{"b" + strconv.Itoa(index+1), "paragraph", "Here dispatch://CORE-" + strconv.Itoa(issue) + " is cited."})
	}
	body, blocks := documentOf(parts)
	located := text.ExtractAt(body, origins)
	write(documentLinks, func() error {
		_, _, stated, err := IndexBlocks(ctx, c.tx, versions.HeadForm, c.document, version, time.Now(), body, blocks, located, nil, origins, TypedFacts{})
		if err != nil {
			return err
		}
		return graphstore.Caused(ctx, c.tx, stated, graphstore.NoEvent)
	})
	write(documentReferences, func() error {
		replacement, err := PlanReplace(ctx, c.tx, "artifact", c.document, text.Refs(located), nil)
		if err != nil {
			return err
		}
		return store.RunWrite(ctx, c.tx, func(b *store.WriteBatch) error {
			replacement.QueueWithExcerpts(b, version, map[Target]model.GraphExcerpt{{Kind: "issue", ID: "CORE-1"}: {BlockID: "b1", Text: "Here."}})
			return nil
		})
	})
	write(commentLinks, func() error {
		_, err := IndexItem(ctx, c.tx, ItemComment, c.comment, body, origins, time.Now(), located, nil)
		return err
	})
	write(commentReferences, func() error {
		_, err := replaceRefs(ctx, c.tx, "comment", c.comment, text.Refs(located), nil, true)
		return err
	})
}

func (c citingTexts) standing(t *testing.T) []string {
	t.Helper()
	rows, err := c.tx.Query(context.Background(), `
		select concat_ws(' ', 'document', block_id, kind, to_kind, to_id, to_types::text) from block_refs where artifact_id = $1::uuid
		union all select concat_ws(' ', 'comment', block_id, kind, to_kind, to_id) from comment_block_refs where comment_id = $2::uuid
		union all select concat_ws(' ', from_kind, kind, to_kind, to_id, excerpt_block_id, excerpt_text) from refs where from_id in ($1::uuid::text, $2::uuid::text)
		order by 1`, c.document, c.comment)
	if err != nil {
		t.Fatal(err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

func written(t *testing.T) func(string, func() error) {
	return func(name string, queue func() error) {
		t.Helper()
		if err := queue(); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func numbersTo(count int) []int {
	numbers := make([]int, count)
	for index := range numbers {
		numbers[index] = index + 1
	}
	return numbers
}

// interceptedBatches hands each batch to before and then sends it.
type interceptedBatches struct {
	pgx.Tx
	before func(*pgx.Batch)
}

func (t interceptedBatches) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.before(b)
	return t.Tx.SendBatch(ctx, b)
}

var standingLinksLeftOut = regexp.MustCompile(`(?s)where \([^\n]*\) not in \(\s*select standing\b.*?\)\s*on conflict`)

func TestAnEditProposesOnlyTheLinksItWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const cited = 40
	edit := func(before func(*pgx.Batch)) (proposed map[string]map[string]int, standing []string) {
		t.Helper()
		begun, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer begun.Rollback(ctx)
		tx := interceptedBatches{begun, before}
		exec := func(statement string) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		createCitedIssues(t, tx, cited+1)
		texts := createCitingTexts(t, tx, "CORE-1")
		texts.save(t, 1, numbersTo(cited), written(t))
		exec(`update block_refs set to_types = array['risk'] where block_id = 'b3'`)
		exec(`create temp table proposed (relation text)`)
		exec(`create function public.count_proposed() returns trigger language plpgsql as
			$$ begin insert into pg_temp.proposed values (tg_table_name); return new; end $$`)
		for _, table := range []string{"block_refs", "refs", "comment_block_refs", "document_blocks", "document_block_texts",
			"comment_blocks", "comment_block_texts", "graph_nodes", "graph_tuples"} {
			exec(`create trigger a_count_proposed before insert on ` + table + ` for each row execute function public.count_proposed()`)
		}

		proposed = map[string]map[string]int{}
		moved := numbersTo(cited)
		moved[6] = cited + 1
		texts.save(t, 2, moved, func(name string, queue func() error) {
			t.Helper()
			exec(`delete from pg_temp.proposed`)
			written(t)(name, queue)
			rows, err := tx.Query(ctx, `select relation, count(*)::int from pg_temp.proposed group by relation`)
			if err != nil {
				t.Fatal(err)
			}
			counts := map[string]int{}
			var relation string
			var count int
			if _, err := pgx.ForEachRow(rows, []any{&relation, &count}, func() error {
				counts[relation] = count
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			proposed[name] = counts
		})
		return proposed, texts.standing(t)
	}

	proposed, standing := edit(func(*pgx.Batch) {})
	every, standingAfterEvery := edit(func(b *pgx.Batch) {
		for _, queued := range b.QueuedQueries {
			queued.SQL = standingLinksLeftOut.ReplaceAllString(queued.SQL, "on conflict")
		}
	})
	t.Logf("rows proposed by an edit of one of %d links: %v; with every link proposed: %v", cited, proposed, every)
	for name, want := range map[string]struct {
		table string
		rows  int
	}{
		documentLinks:      {"block_refs", 2},
		documentReferences: {"refs", 1},
		commentLinks:       {"comment_block_refs", 1},
		commentReferences:  {"refs", 1},
	} {
		if got := proposed[name][want.table]; got != want.rows {
			t.Errorf("%s: the edit proposed %d rows to %s, want %d", name, got, want.table, want.rows)
		}
		for table, rows := range proposed[name] {
			if rows >= cited {
				t.Errorf("%s: the edit proposed %d rows to %s, which grows with the text", name, rows, table)
			}
		}
		if got := every[name][want.table]; got != cited {
			t.Errorf("%s: with every link proposed, %s got %d rows, want %d, so the count proves nothing", name, want.table, got, cited)
		}
	}
	if len(standing) != 4*cited || !slices.Contains(standing, "document b7 mentions issue CORE-41") || !slices.Contains(standing, "document b3 mentions issue CORE-3") {
		t.Errorf("the edit left %d links, want %d with b7's new target and b3 without its old types: %q", len(standing), 4*cited, standing)
	}
	if !slices.Equal(standing, standingAfterEvery) {
		t.Errorf("the edit left\n%q\nand with every link proposed\n%q", standing, standingAfterEvery)
	}
}

func TestATextThatDropsItsLinksHoldsNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createCitedIssues(t, tx, 3)
	texts, others := createCitingTexts(t, tx, "CORE-1"), createCitingTexts(t, tx, "CORE-2")
	others.save(t, 1, numbersTo(3), written(t))
	kept := others.standing(t)
	for version, links := range []int{3, 1, 0} {
		texts.save(t, version+1, numbersTo(links), written(t))
		if standing := texts.standing(t); len(standing) != 4*links {
			t.Errorf("the texts cite %d issues and hold %d links, want %d: %q", links, len(standing), 4*links, standing)
		}
	}
	if standing := others.standing(t); len(kept) != 12 || !slices.Equal(standing, kept) {
		t.Errorf("the other texts hold %q, want their 12 links of before: %q", standing, kept)
	}
}

// rowsReadBySeventhRun is the number of rows that the plan nodes of statement's seventh run on tx's connection read. By
// then Postgres has chosen between the generic plan of a prepared statement and a plan for its arguments.
func rowsReadBySeventhRun(t *testing.T, tx pgx.Tx, statement string, args []any) (read float64) {
	t.Helper()
	ctx := context.Background()
	const name = "seventh_run"
	prepared, err := tx.Conn().Prepare(ctx, name, statement)
	if err != nil {
		t.Fatalf("prepare %s: %v", statement, err)
	}
	defer func() { _ = tx.Conn().Deallocate(ctx, name) }()
	literals := make([]string, len(args))
	for index, argument := range args {
		encoded, err := tx.Conn().TypeMap().Encode(prepared.ParamOIDs[index], pgx.TextFormatCode, argument, []byte{})
		if err != nil {
			t.Fatalf("write argument %d (%T) as a literal: %v", index+1, argument, err)
		}
		if literals[index] = "null"; encoded != nil {
			literals[index] = store.QuoteLiteral(string(encoded))
		}
	}
	var raw []byte
	for range 7 {
		run, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := run.QueryRow(ctx, "explain (analyze, format json) execute "+name+"("+strings.Join(literals, ", ")+")").Scan(&raw); err != nil {
			t.Fatalf("run %s: %v", statement, err)
		}
		if err := run.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
		read += node.Loops * (node.Rows + node.RowsRemovedByFilter)
	}
	return read
}

func TestTheSeventhEditOnAConnectionComparesNoPairs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	begun, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer begun.Rollback(ctx)
	const cited, bound = 1000, 20 * 1000
	const documentDelete, documentInsert = documentLinks + ": delete from block_refs", documentLinks + ": insert into block_refs"
	const commentDelete, referencesDelete = commentLinks + ": delete from comment_block_refs", commentReferences + ": delete from refs"
	pairs := map[string]func(statement string) string{
		documentDelete: func(string) string {
			return `delete from block_refs r where r.artifact_id = $1 and not exists (
				select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
				where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)
				and ($6::text[] is null or (r.kind = any($6::text[]) and r.block_id = any($7::text[])))`
		},
		documentInsert: func(statement string) string {
			return standingLinksLeftOut.ReplaceAllLiteralString(statement, `where not exists (
				select 1 from (select * from block_refs where artifact_id = $1::uuid offset 0) held
				where held.block_id = p.block_id and held.kind = p.kind and held.to_kind = p.to_kind and held.to_id = p.to_id
				and held.to_types is not distinct from string_to_array(p.to_types, ' '))
				on conflict`)
		},
		commentDelete: func(string) string {
			return `delete from comment_block_refs r where r.comment_id = $1::uuid and not exists (
				select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
				where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)`
		},
		referencesDelete: func(string) string {
			return `delete from refs where from_kind = $1 and from_id = $2 and to_kind = any($5) and not exists (
				select 1 from unnest($3::text[], $4::text[]) as target(kind, id) where target.kind = refs.to_kind and target.id = refs.to_id)`
		},
	}

	linkWrite := regexp.MustCompile(`^\s*(delete from|insert into) (block_refs|comment_block_refs|refs)\b`)
	saving, judged := "", map[string]bool{}
	tx := interceptedBatches{begun, func(b *pgx.Batch) {
		for _, queued := range b.QueuedQueries {
			write := linkWrite.FindStringSubmatch(queued.SQL)
			if saving == "" || write == nil {
				continue
			}
			name := saving + ": " + write[1] + " " + write[2]
			judged[name] = true
			read := rowsReadBySeventhRun(t, begun, queued.SQL, queued.Arguments)
			if read > bound {
				t.Errorf("%s reads %.0f rows for %d links on its seventh run, want at most %d", name, read, cited, bound)
			}
			if control := pairs[name]; control != nil {
				everyPair := rowsReadBySeventhRun(t, begun, control(queued.SQL), queued.Arguments)
				t.Logf("%s reads %.0f rows on its seventh run, and %.0f as a not exists", name, read, everyPair)
				if everyPair <= bound {
					t.Errorf("%s as a not exists reads %.0f rows, within the bound of %d, so the bound proves nothing", name, everyPair, bound)
				}
			}
		}
	}}
	createCitedIssues(t, tx, cited+1)
	texts := createCitingTexts(t, tx, "CORE-1")
	texts.save(t, 1, numbersTo(cited), written(t))
	// Most texts hold one link, which is what a generic plan expects of the text it reads.
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
			select gen_random_uuid(), 'b1', 'other/' || n, 'issue', 'CORE-' || n, 1 from generate_series(1, 20000) n`,
		`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
			select gen_random_uuid(), 'b1', 'other/' || n, 'issue', 'CORE-' || n from generate_series(1, 20000) n`,
		`insert into refs (from_kind, from_id, to_kind, to_id)
			select 'comment', gen_random_uuid()::text, 'issue', 'CORE-' || n from generate_series(1, 20000) n`,
		`set local session_replication_role = origin`,
		`analyze block_refs`, `analyze comment_block_refs`, `analyze refs`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	moved := numbersTo(cited)
	moved[6] = cited + 1
	texts.save(t, 2, moved, func(name string, queue func() error) {
		t.Helper()
		saving = name
		written(t)(name, queue)
	})
	if len(judged) != 8 {
		t.Errorf("the edit sent the link writes %v, want a delete and an insert of each of the four", slices.Sorted(maps.Keys(judged)))
	}
	for name := range pairs {
		if !judged[name] {
			t.Errorf("the edit did not send %s", name)
		}
	}
}
