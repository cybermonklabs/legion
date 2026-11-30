package delivery

import (
	"context"
	"testing"
	"time"
)

// TestTheTrailerKeysOfAStoredRowNeedNoReadOfGitHub: a release that stored the attribution inputs
// of a pull request's row read the trailer keys of a row stored before them never, so that row
// stayed credited by the issue its body only mentions while its results row, read from GitHub
// again, was credited by its trailer: two rows of one pull request disagreeing for good, which
// main's #6058 repairs with a backfill that reads each such row from GitHub once more.
//
// This build stores no key on either row. The keys are the reading's answer over the texts
// (attribution_keys), and a texts row whose stored keys are another reading's is read through the
// reading that runs now at every read (attributedTerms' batch). So a row stored before the trailer
// keys existed is credited by its trailer at the next read of the statement, with no read of
// GitHub at all, and the pass writes that answer to both its stored rows (SyncAttributions).
func TestTheTrailerKeysOfAStoredRowNeedNoReadOfGitHub(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 501
	pull := firstSourcePull{
		title: "feat: the work", body: "Keeps the " + issues.bystander + " rows.\n\nDispatch: " + issues.own,
		branch: "topic", commits: []string{"Do the work"}, merged: true,
	}
	fake := newFakeGitHub(t)
	reads := serveFirstSourcePull(t, fake, number, &pull)
	if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, nil)

	// The row as a release of the reading before the trailer keys stored it: its texts on that
	// reading, with the keys that reading gave, which name the issue the body mentions and no
	// trailer at all. The write is made with the trigger off, since the trigger computes the keys
	// of every write.
	stale, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the write of the stale keys: %v", err)
	}
	defer func() { _ = stale.Rollback(context.Background()) }()
	if _, err := stale.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("turn the trigger off: %v", err)
	}
	if _, err := stale.Exec(ctx, `
		update pull_request_texts set reading = 'the reading before the trailer keys',
			title_keys = array[$2, $3], cited_issues = '{}', branch_keys = '{}', commit_keys = '{}',
			body_trailer_keys = '{}', commit_trailer_keys = '{}'
		where repo = 'acme/gadgets' and number = $1`, number, issues.bystander, issues.own); err != nil {
		t.Fatalf("store #%d's texts as a row of the reading before the trailer keys: %v", number, err)
	}
	if err := stale.Commit(ctx); err != nil {
		t.Fatalf("commit the write of the stale keys: %v", err)
	}
	if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
		t.Fatalf("write the issue of every stored pull request: %v", err)
	}

	head := creditedTo(readHead(t, unrenamed(), ctx, pool, "acme/gadgets", number).IssueKey)
	timeline := timelineIssueOf(t, ctx, pool, "acme/gadgets", number)
	if head != issues.own || timeline != issues.own {
		t.Fatalf("a row of the reading before the trailer keys is credited to %q on its results row and %q on its timeline row, want both %s, the issue its trailer names",
			head, timeline, issues.own)
	}
	if read := reads.Load(); read != 0 {
		t.Fatalf("the statement's answer cost %d read(s) of #%d's commits after its texts were stored, want none: the keys are read from the texts", read, number)
	}
	// The control: the same stale keys on the reading that runs now are the answer, so the
	// statement credits the issue the body only mentions and this test can fail. The write is
	// made with the trigger off, since the trigger computes the keys of every write.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the control's write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("turn the trigger off for the control's write: %v", err)
	}
	if _, err := tx.Exec(ctx, `update pull_request_texts set reading = `+readingSchema(t, ctx, pool)+`.attribution_reading()
		where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		t.Fatalf("put #%d's stale keys on the reading that runs now: %v", number, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the control's write: %v", err)
	}
	if answer := answerOf(t, unrenamed(), ctx, pool, "acme/gadgets", number); answer != issues.bystander+" from title_body" {
		t.Fatalf("the control: with the stale keys on the reading that runs now #%d answers %q, want %q, so a statement that read the stored keys would fail the test above",
			number, answer, issues.bystander+" from title_body")
	}
}
