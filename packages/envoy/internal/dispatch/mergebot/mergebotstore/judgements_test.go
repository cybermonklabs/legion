package mergebotstore_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestNewerUnchangedJudgementRefusesAStaleChangedGroup(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	first := group(t, pool, "acme/widgets", day)
	first.Judgement = 1
	record(t, s, first)
	unchanged := first
	unchanged.ID = newID(t)
	unchanged.Judgement = 2
	unchanged.PassAt = day.Add(-time.Hour)
	if inserted, err := s.RecordGroup(t.Context(), unchanged); err != nil || inserted {
		t.Fatalf("unchanged newer judgement inserted=%t error=%v", inserted, err)
	}
	stale := first
	stale.ID = newID(t)
	stale.PassAt = day.Add(time.Hour)
	stale.BaseSHA = "stale changed base"
	if inserted, err := s.RecordGroup(t.Context(), stale); err != nil || inserted {
		t.Fatalf("stale judgement overwrote unchanged newer judgement: inserted=%t error=%v", inserted, err)
	}
	if latest, err := s.LatestJudgement(t.Context(), first.Repo); err != nil || latest != 2 {
		t.Fatalf("latest judgement=%d error=%v", latest, err)
	}
	current := unchanged
	current.ID = newID(t)
	current.BaseSHA = "current changed base"
	if inserted, err := s.RecordGroup(t.Context(), current); err != nil || !inserted {
		t.Fatalf("current judgement recheck inserted=%t error=%v", inserted, err)
	}
	got, held, err := s.LastGroup(t.Context(), first.Repo)
	if err != nil || !held || got.Judgement != 2 || got.BaseSHA != current.BaseSHA {
		t.Fatalf("clock-skewed latest group=%+v held=%t error=%v", got, held, err)
	}
}

func TestStagingWindowInputPrefersPendingThenCompleted(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "" {
		t.Fatalf("an unread window invented an input: %q %v", input, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_window_passes(repo,completed,pending) values($1,'old-input','new-input')`, repo); err != nil {
		t.Fatal(err)
	}
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "new-input" {
		t.Fatalf("pending input did not supersede completed input: %q %v", input, err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_window_passes set completed='new-input',pending='' where repo=$1`, repo); err != nil {
		t.Fatal(err)
	}
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "new-input" {
		t.Fatalf("completed input disappeared after publication: %q %v", input, err)
	}
}

type countedStatements struct{ n atomic.Int64 }

type countedStatement struct{}

func (c *countedStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedStatement{}) != nil {
		c.n.Add(1)
	}
	return ctx
}

func (*countedStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The landing guard reads the CI record of every member it holds before each merge, so the
// statements of that read do not grow with the heads it reads, and each head keeps the digest it
// has when read alone.
func TestCIRecordRevisionsReadEveryHeadInTheSameStatements(t *testing.T) {
	t.Parallel()
	counted := &countedStatements{}
	pool := storetest.Traced(t, storetest.Open(t).Pool, counted, nil)
	s := mergebotstore.New(pool)
	const repo = "acme/widgets"
	heads := []string{"head-1", "head-2", "head-3", "head-4", "head-5", "head-6"}
	if _, err := pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		select 'Acme/Widgets', n, 'head-' || n, 'branch-' || n, 'main', 'open', now() from generate_series(1, 6) n
		union all select 'acme/fork', 7, 'head-6', 'branch-7', 'main', 'open', now()`); err != nil {
		t.Fatal(err)
	}
	read := func(heads []string) (map[string]string, int64) {
		t.Helper()
		before := counted.n.Load()
		revisions, err := s.CIRecordRevisions(context.WithValue(t.Context(), countedStatement{}, true), repo, heads)
		if err != nil || len(revisions) != len(heads) {
			t.Fatalf("revisions of %v = %v, %v; want one for each head", heads, revisions, err)
		}
		return revisions, counted.n.Load() - before
	}
	read(heads)
	_, one := read(heads[:1])
	all, six := read(heads)
	if one == 0 || six != one {
		t.Fatalf("one head took %d statements and %d heads took %d; want the same statements for any number of heads", one, len(heads), six)
	}
	for _, head := range heads {
		if alone, _ := read([]string{head}); alone[head] != all[head] {
			t.Fatalf("%s reads %s alone and %s among %v; want the same digest", head, alone[head], all[head], heads)
		}
	}
	if _, err := pool.Exec(t.Context(), `update pull_request_heads set state='closed' where number=3`); err != nil {
		t.Fatal(err)
	}
	changed, _ := read(heads)
	for _, head := range heads {
		if (changed[head] != all[head]) != (head == "head-3") {
			t.Fatalf("after #3 closed, digests %v; before %v; want only head-3's changed", changed, all)
		}
	}
}
