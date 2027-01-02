package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func deliveredLinksLeft(t *testing.T, s *Store) int {
	t.Helper()
	var left int
	if err := s.Pool.QueryRow(context.Background(), `select count(*) from graph_tuples where kind = 'delivered_to'`).Scan(&left); err != nil {
		t.Fatalf("count the links of deliveries: %v", err)
	}
	return left
}

func TestEachLinkOfADeliveryGoesAndEveryOtherTupleStays(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	execFixture(t, ctx, s, "links to sessions and roles, one of each with more than a batch, beside other tuples", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'comment', 'comment-' || n, link.kind, link.to_kind, link.to_id || case when n % 10 = 0 then 'b' else 'a' end, now(), '{"kind":"system","id":"test"}', 0
		from generate_series(1, 1500) n,
		     (values ('delivered_to', 'session', 'ses_'), ('delivered_to', 'role', 'role-'), ('followed_by', 'session', 'ses_'),
		             ('mentions', 'role', 'role-'), ('authored_by', 'person', 'alice-')) link(kind, to_kind, to_id)`)
	others := func() (read string) {
		t.Helper()
		if err := s.Pool.QueryRow(ctx, `select count(*) || ' ' || md5(string_agg(t::text, ',' order by seq)) from graph_tuples t where kind <> 'delivered_to'`).Scan(&read); err != nil {
			t.Fatalf("read the other tuples: %v", err)
		}
		return read
	}
	before := others()

	for _, want := range []int64{3000, 0} {
		removed, err := RemoveDeliveredLinks(ctx, s.Pool)
		if err != nil {
			t.Fatalf("RemoveDeliveredLinks: %v", err)
		}
		if left := deliveredLinksLeft(t, s); removed != want || left != 0 {
			t.Errorf("the run removed %d links and left %d, want %d and none", removed, left, want)
		}
	}
	if after := others(); after != before {
		t.Errorf("after the removal the other tuples read %s, want %s as before", after, before)
	}
}

// A move of a comment writes the keys of each tuple from it. Such a write can hold one link of a batch and then ask for
// another one, so a batch that waited for it would end one of the two in a deadlock.
func TestTheRemovalOfTheLinksWaitsForNoWriteAndHoldsNoneUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	execFixture(t, ctx, s, "three links to one session", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'comment', 'comment-' || n, 'delivered_to', 'session', 'ses_a', now(), '{"kind":"system","id":"test"}', 0 from generate_series(1, 3) n`)
	const touch = `update graph_tuples set project_key = project_key where kind = 'delivered_to'`
	write, _ := beginSave(t, s, "a write that holds the second link", touch+` and from_id = 'comment-2'`)

	type run struct {
		removed int64
		err     error
	}
	ended := make(chan run, 1)
	go func() {
		removed, err := RemoveDeliveredLinks(ctx, s.Pool)
		ended <- run{removed, err}
	}()
	testwait.Until(t, "the two links that no write holds to go", func() (int, bool) {
		left := deliveredLinksLeft(t, s)
		return left, left == 1
	})
	select {
	case early := <-ended:
		t.Fatalf("the run ended (%+v) while a write held a link", early)
	default:
	}
	if tag, err := write.Exec(ctx, touch); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("the write's next statement over the links changed %d rows (error %v), want the one that it holds", tag.RowsAffected(), err)
	}
	if err := write.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	if got := testwait.Receive(t, "the run to end", ended); got.err != nil || got.removed != 3 {
		t.Errorf("the run removed %d links (error %v), want all three", got.removed, got.err)
	}
	if left := deliveredLinksLeft(t, s); left != 0 {
		t.Errorf("%d links are left, want none", left)
	}
}
