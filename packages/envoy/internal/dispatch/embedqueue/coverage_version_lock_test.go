package embedqueue

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A holds the issue row before its first triggering write, while B inserts a primary-document
// version and queues behind A.
// A's title update must finish without waiting for embedding or coverage state B already holds.
// The vector is of the final title and spec, so the coverage row is current only after both writes.
// The issue's row holds a vector, so A's title update and B's version each leave it as it was and
// owe the issue the final text (embeddings_issue_owed, migrations 20261209213003 and
// 20261221032447), which the queue then writes.
func TestPrimaryVersionInsertAndIssueUpdateUseOneLockOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const project, key = "VLOCK", "VLOCK-1"
	const title, spec = "The title A writes", "## Summary\n\nThe version B inserts."
	seedIssue(t, database, project, key, " ")
	document := seedSpec(t, database.Pool, project, key, "\t")
	updateRow(t, database.Pool, "issue", key,
		`embedding = $3::vector, model = $4, embedded_at = now(),
		 embedded_hash = encode(sha256(convert_to(issue_embedding_text($5, $6), 'UTF8')), 'hex')`,
		embed.Literal(oneVector()), configuredIdentity, title, spec)
	fillCounts(t, database)
	seeded, _ := issueRow(t, database, key)
	requireMainsAnswer(t, database, "before the writes")

	// Keep PostgreSQL's detail and SQL context whichever transaction it chooses as the victim.
	requireWrite := func(what string, err error) {
		t.Helper()
		if err != nil {
			var server *pgconn.PgError
			errors.As(err, &server)
			t.Fatalf("%s: %v\nPostgreSQL error: %#v", what, err, server)
		}
	}
	a, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin A: %v", err)
	}
	defer func() { _ = a.Rollback(ctx) }()
	b, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin B: %v", err)
	}
	defer func() { _ = b.Rollback(ctx) }()
	var aPID, bPID uint32
	if err := a.QueryRow(ctx, `select pg_backend_pid() from issues where key = $1 for no key update`, key).Scan(&aPID); err != nil {
		t.Fatalf("hold the issue row without firing its triggers: %v", err)
	}
	if err := b.QueryRow(ctx, `select pg_backend_pid()`).Scan(&bPID); err != nil {
		t.Fatalf("read B's backend: %v", err)
	}
	t.Logf("A holds issue %s on backend %d; B inserts its primary-document version on backend %d", key, aPID, bPID)

	insertCtx, cancelInsert := context.WithCancel(ctx)
	inserted := make(chan error, 1)
	defer func() {
		// Release the holder before joining B, and never roll B back while its Exec is running.
		_ = a.Rollback(ctx)
		cancelInsert()
		testwait.Receive(t, "B's version insert to finish during cleanup", inserted)
	}()
	go func() {
		defer close(inserted)
		_, err := b.Exec(insertCtx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, $2, '[]')`, document, spec)
		inserted <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, a, bPID, inserted); early {
		requireWrite("B's version insert ended before it queued behind A", err)
		t.Fatal("B's version insert finished without waiting on A's issue row")
	}

	_, err = a.Exec(ctx, `update issues set title = $2 where key = $1`, key, title)
	requireWrite("A's title update while B is queued", err)
	requireWrite("commit A", a.Commit(ctx))
	requireWrite("B's version insert after A committed", testwait.Receive(t, "B's version insert to end once A committed", inserted))
	requireWrite("commit B", b.Commit(ctx))

	var number int
	var markdown string
	if err := database.Pool.QueryRow(ctx, `
		select number, markdown from artifact_versions
		where artifact_id = $1 order by number desc limit 1`, document).Scan(&number, &markdown); err != nil {
		t.Fatalf("read the persisted latest version: %v", err)
	}
	if number != 2 || markdown != spec {
		t.Fatalf("latest version is %d with markdown %q, want version 2 with %q", number, markdown, spec)
	}
	storetest.WriteOwedIssueSearch(t, database)
	var storedTitle string
	var searchCurrent bool
	if err := database.Pool.QueryRow(ctx, `
		select title, search = issue_search_vector(key, title, $2)
		from issues where key = $1`, key, spec).Scan(&storedTitle, &searchCurrent); err != nil {
		t.Fatalf("read the issue's title and search vector: %v", err)
	}
	if storedTitle != title || !searchCurrent {
		t.Fatalf("issue holds title %q with current search %t, want %q and the final spec's vector", storedTitle, searchCurrent, title)
	}
	if text, _ := issueRow(t, database, key); text != seeded || !issueOwed(t, database, key) {
		t.Fatalf("issue's embedding row holds %q and the issue is owed %t, want the row as seeded, %q, and the issue owed the final text",
			text, issueOwed(t, database, key), seeded)
	}
	if stale := staleIssues(t, database.Pool); len(stale) != 0 {
		t.Fatalf("coverage inputs are stale for %v, want none after both writes", stale)
	}
	// The issue is owed, which main's statements cannot tell, so the report is compared with them once
	// the queue has written; here the state row must match the vector of the text both writes make.
	var matched bool
	if err := database.Pool.QueryRow(ctx, `select matched from search_coverage_issues where key = $1`, key).Scan(&matched); err != nil || !matched {
		t.Fatalf("after A and B committed the issue's state row matches its vector %t (%v); want it computed from both writes", matched, err)
	}

	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	wantText := title + "\n\n" + spec
	if text, pending := issueRow(t, database, key); text != wantText || pending || issueOwed(t, database, key) {
		t.Fatalf("once the queue ran the issue's row holds %q (pending %t) and the issue is owed %t, want %q current and nothing owed",
			text, pending, issueOwed(t, database, key), wantText)
	}
	_, counts := requireMainsAnswer(t, database, "once the queue wrote the final text")
	if issue := counts["issue"]; issue.items != 1 || issue.current != 1 || issue.failed != 0 || issue.oldest != nil {
		t.Errorf("once the queue wrote the final text the issue coverage is %s, want one current issue with no failure or lacking age", issue)
	}
	if versions := counts["document_version"].items; versions != 2 {
		t.Errorf("coverage counts %d document versions, want the original and B's insert", versions)
	}
}
