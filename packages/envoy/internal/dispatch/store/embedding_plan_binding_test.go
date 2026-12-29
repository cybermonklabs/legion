package store

import (
	"context"
	"strings"
	"testing"
)

const beforeEmbeddingOmitsPlanBindings = 20261229015639

const (
	planBindingNeed  = "dispatch://OTHER-1/artifact/plan-md#b-build"
	planBindingIssue = "dispatch://OTHER-2"
)

const planBindingSpec = "# Plan\n\nThe delivery plan stays readable.\n\n" +
	":::plan_task{#assemble role=\"implementer\" needs=\"" + planBindingNeed + "\" issue=\"" + planBindingIssue + "\"}\n" +
	"Assemble the parts.\n:::\n"

const plainSpec = "# Notes\n\nA spec that names no task.\n"

func issueEmbeddingRow(t *testing.T, ctx context.Context, store *Store, key string) (text, hash string) {
	t.Helper()
	if err := store.Pool.QueryRow(ctx,
		`select text_snapshot, content_hash from embeddings where kind = 'issue' and id = $1`, key,
	).Scan(&text, &hash); err != nil {
		t.Fatalf("read the embeddings row of %s: %v", key, err)
	}
	return text, hash
}

func issueTextIsStale(t *testing.T, ctx context.Context, store *Store, key string) bool {
	t.Helper()
	var stale bool
	if err := store.Pool.QueryRow(ctx, `
		select e.content_hash <> encode(sha256(convert_to(
		         issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex')
		  from issues i join embeddings e on e.kind = 'issue' and e.id = i.key
		 where i.key = $1`, key).Scan(&stale); err != nil {
		t.Fatalf("compare the stored text of %s with the text its functions build: %v", key, err)
	}
	return stale
}

func TestAnIssuesEmbeddedTextOmitsItsPlanTasksBindingValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Assemble the release", planBindingSpec)

	text, _ := issueEmbeddingRow(t, ctx, store, key)
	for _, named := range []string{"OTHER-1", "OTHER-2"} {
		if strings.Contains(text, named) {
			t.Errorf("the issue embeds %s, an issue its reader may not see:\n%s", named, text)
		}
	}
	var cut string
	if err := store.Pool.QueryRow(ctx, `select search_without_plan_bindings($1)`, text).Scan(&cut); err != nil {
		t.Fatalf("cut the stored text: %v", err)
	}
	if cut != text {
		t.Errorf("the issue embeds a text the search cut still changes:\n stored %q\n cut    %q", text, cut)
	}
	if !strings.Contains(text, "Assemble the release") || !strings.Contains(text, "Assemble the parts.") ||
		!strings.Contains(text, ":::plan_task{#assemble") {
		t.Errorf("the cut took more than the binding values:\n%s", text)
	}
	if issueTextIsStale(t, ctx, store, key) {
		t.Error("the row the trigger wrote does not hold the text the issue's functions build")
	}
}

func TestTheMigrationLeavesAnIssueWithNoPlanTaskAsItStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeEmbeddingOmitsPlanBindings)
	seedCoreWithADefaultAssignee(t, store)
	plain := seedIssueWithSpec(t, ctx, store, 2, "Read the notes", plainSpec)
	bound := seedIssueWithSpec(t, ctx, store, 3, "Assemble the release", planBindingSpec)
	for _, key := range []string{plain, bound} {
		execFixture(t, ctx, store, "record the issue's inputs",
			`insert into embedding_issue_sources (key, source) values ($1, 'recorded under the old function')`, key)
	}
	plainText, plainHash := issueEmbeddingRow(t, ctx, store, plain)
	boundText, boundHash := issueEmbeddingRow(t, ctx, store, bound)
	if !strings.Contains(boundText, "OTHER-1") {
		t.Fatal("the release before the migration embedded no binding value: this test would prove nothing")
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("apply the migration: %v", err)
	}

	if text, hash := issueEmbeddingRow(t, ctx, store, plain); text != plainText || hash != plainHash {
		t.Errorf("the migration moved the row of an issue holding no plan task: %q/%s, want %q/%s",
			text, hash, plainText, plainHash)
	}
	if issueTextIsStale(t, ctx, store, plain) {
		t.Error("an issue holding no plan task is now stale, so it would be embedded again for nothing")
	}
	if text, hash := issueEmbeddingRow(t, ctx, store, bound); text != boundText || hash != boundHash {
		t.Errorf("the migration wrote the row of the bound issue itself: %q/%s, want the coverage pass to repair it", text, hash)
	}
	if !issueTextIsStale(t, ctx, store, bound) {
		t.Error("the bound issue's stored text is not stale after the migration, so no pass would embed it again")
	}
	var sources int
	if err := store.Pool.QueryRow(ctx, `select count(*) from embedding_issue_sources`).Scan(&sources); err != nil {
		t.Fatalf("read the recorded inputs: %v", err)
	}
	if sources != 0 {
		t.Errorf("embedding_issue_sources holds %d rows, want none: a source recorded under the old function reads an old vector as current", sources)
	}
}

func TestTheMigrationMarksTheDocumentsWhoseWindowsHoldAPlanBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeEmbeddingOmitsPlanBindings)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 4, "Assemble the release", planBindingSpec)
	var bound, plain string
	if err := store.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&bound); err != nil {
		t.Fatalf("read the issue's primary document: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'CORE', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`, key).Scan(&plain); err != nil {
		t.Fatalf("create the second document: %v", err)
	}
	for _, document := range []struct{ id, text string }{{bound, planBindingSpec}, {plain, plainSpec}} {
		execFixture(t, ctx, store, "record the document's windows", `
			insert into document_block_versions (artifact_id, version, windows_owed_at) values ($1::uuid, 1, null)
			on conflict (artifact_id) do update set version = 1, windows_owed_at = null`, document.id)
		execFixture(t, ctx, store, "write the document's window", `
			insert into embeddings (kind, id, text_snapshot, content_hash)
			values ('document_block', $1 || '#b1', $2, md5($1))`, document.id, document.text)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("apply the migration: %v", err)
	}

	owed := map[string]bool{}
	for _, document := range []string{bound, plain} {
		var marked bool
		if err := store.Pool.QueryRow(ctx,
			`select windows_owed_at is not null from document_block_versions where artifact_id = $1::uuid`, document,
		).Scan(&marked); err != nil {
			t.Fatalf("read the window marker of %s: %v", document, err)
		}
		owed[document] = marked
	}
	if !owed[bound] {
		t.Error("the document whose window holds a plan binding is not owed its windows, so the arm would never write them again")
	}
	if owed[plain] {
		t.Error("a document whose window holds no plan binding is owed its windows, so it would be windowed for nothing")
	}
}

func TestAnOlderServersWindowWriteEmbedsNoPlanBindingValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 5, "Assemble the release", plainSpec)
	var document string
	if err := store.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&document); err != nil {
		t.Fatalf("read the issue's primary document: %v", err)
	}

	for _, window := range []struct {
		kind, id  string
		keepsKeys bool
	}{
		{"document_block", document + "#b1", false},
		{"comment_block", key + "/00000000-0000-0000-0000-000000000001#b1", true},
	} {
		execFixture(t, ctx, store, "write the window as a server that cuts nothing does",
			`select embeddings_enqueue_window($1, $2, $3, array['b1'])`, window.kind, window.id, planBindingSpec)
		var text string
		var hashed bool
		if err := store.Pool.QueryRow(ctx, `
			select text_snapshot, content_hash = encode(sha256(convert_to(text_snapshot, 'UTF8')), 'hex')
			  from embeddings where kind = $1 and id = $2`, window.kind, window.id).Scan(&text, &hashed); err != nil {
			t.Fatalf("read the %s window: %v", window.kind, err)
		}
		for _, named := range []string{"OTHER-1", "OTHER-2"} {
			if got := strings.Contains(text, named); got != window.keepsKeys {
				t.Errorf("the %s window holds %s: %v, want %v:\n%s", window.kind, named, got, window.keepsKeys, text)
			}
		}
		if !hashed {
			t.Errorf("the %s window's content_hash is not the hash of its stored text", window.kind)
		}
		if !strings.Contains(text, "Assemble the parts.") || !strings.Contains(text, ":::plan_task{#assemble") {
			t.Errorf("the %s window lost more than the binding values:\n%s", window.kind, text)
		}
	}
}
