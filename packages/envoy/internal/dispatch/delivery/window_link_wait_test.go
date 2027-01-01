//go:build testhooks

package delivery

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEventRechecksAttributionAfterWaitingForTheHeadLock(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx, pool := t.Context(), r.pool
	seedWindowRepository(t, ctx, pool)
	seedLinkIssues(t, ctx, pool, 3)
	seedReadHead(t, ctx, pool, "acme/widgets", 20, "open", "LINK-3")
	fake.mu.Lock()
	fake.rest[20] = linkTestPull(20, "LINK-3: the work")
	fake.mu.Unlock()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	t.Cleanup(release)
	if _, err := holder.Exec(ctx, `select from pull_request_heads where repo = 'acme/widgets' and number = 20 for no key update`); err != nil {
		t.Fatal(err)
	}
	intake := newIntake(tuningFor(t), nil, pool, nil, r.github, events.NewBroker(), nil, r.attributor)
	done := make(chan error, 1)
	go func() {
		_, err := intake.recordPullRequestHead(ctx, withTestIDs(map[string]string{
			"kind": "pr", "action": "edited", "repo": "acme/widgets", "number": "20",
			"title": "LINK-3: the work", "body": "", "head_ref": "branch-20",
			"head_repo": "acme/widgets", "head_sha": "head-20", "base_ref": "main",
			"state": "open", "merged": "false", "url": "https://github.com/acme/widgets/pull/20",
			"updated_at": "2026-03-01T00:00:00Z",
		}, "acme/widgets", 20), 20)
		done <- err
	}()
	if ended, early := storetest.AwaitWriterInMemory(t, &store.Store{Pool: pool}, "the event", done); early {
		t.Fatalf("the event ended (%v) while another transaction held its head's row", ended)
	}
	link, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, link)
	const url = "https://github.com/acme/widgets/pull/20"
	if _, err := link.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ('LINK-1', $1, 'url')`, url); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, link, func(b *store.WriteBatch) error {
		r.attributor.QueueLinkedReads(b, []string{url})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := link.Commit(ctx); err != nil {
		t.Fatalf("commit the link while the event is waiting for the head lock: %v", err)
	}
	generation := func() int64 {
		t.Helper()
		var got int64
		if err := pool.QueryRow(ctx, `select generation from pull_request_link_reads where repo = 'acme/widgets' and number = 20`).Scan(&got); err != nil {
			t.Fatalf("read #20's pending link generation: %v", err)
		}
		return got
	}
	linked := generation()
	release()
	if err := testwait.Receive(t, "the event after the head lock is released", done); err != nil {
		t.Fatalf("the event: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-3, unread" {
		t.Fatalf("#20 after the event waited across a link commit = %s, want LINK-3, unread", got)
	}
	if got := generation(); got < linked {
		t.Fatalf("the event replaced the link generation %d with older generation %d", linked, got)
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("the exact linked refresh: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", 20)); got != "LINK-1, read" {
		t.Fatalf("#20 after its linked refresh = %s, want LINK-1, read", got)
	}
	if linkReadOwed(t, ctx, pool, "acme/widgets", 20) {
		t.Fatal("#20's answered link read is still owed")
	}
	if got := windowRESTReads(fake); len(got) != 1 || got["acme/widgets#20"] != 1 {
		t.Fatalf("REST reads = %v, want only #20 once", got)
	}
}
