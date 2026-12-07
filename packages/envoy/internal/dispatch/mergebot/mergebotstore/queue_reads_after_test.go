package mergebotstore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// QueueReadsAfter answers a repository's queue reads that began after the moment it is given,
// oldest first, at most the limit, each decoded as DayQueueReads decodes it, so the merge bot walks
// the queue from the read it walked last: the read at that moment itself, a read before it,
// another repository's and the reads past the limit are not read. A read with no repository
// filter, a bound that takes the moment itself, no limit, or newest first, fails.
func TestQueueReadsAfterAnswersTheReadsAfterAMomentOldestFirstWithinTheLimit(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	repo := "cybermonklabs/legion"
	after := day.Add(8 * time.Hour)
	insertQueueRead(t, ctx, pool, repo, after.Add(-time.Microsecond), `[]`)
	insertQueueRead(t, ctx, pool, repo, after, `[]`)
	insertQueueRead(t, ctx, pool, repo, after.Add(2*time.Minute), `[{"group_sha": "group-8", "entries": [{"number": 8, "head": "head-8", "position": 1}]}]`)
	insertQueueRead(t, ctx, pool, repo, after.Add(time.Microsecond), `[{"entries": [{"number": 9, "head": "head-9", "position": 1}]}]`)
	insertQueueRead(t, ctx, pool, repo, after.Add(time.Hour), `[]`)
	insertQueueRead(t, ctx, pool, "cybermonklabs/other", after.Add(time.Minute), `[]`)

	want := []mergebot.QueueRead{
		{Repo: repo, ReadAt: after.Add(time.Microsecond), Groups: []mergebot.QueueGroup{
			{Entries: []mergebot.QueueEntry{{Number: 9, Head: "head-9", Position: 1}}},
		}},
		{Repo: repo, ReadAt: after.Add(2 * time.Minute), Groups: []mergebot.QueueGroup{
			{GroupSHA: "group-8", Entries: []mergebot.QueueEntry{{Number: 8, Head: "head-8", Position: 1}}},
		}},
	}
	got, err := s.QueueReadsAfter(ctx, repo, after, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("QueueReadsAfter(%s, 2) = %+v; want %+v", after, got, want)
	}
	for k := range want {
		if !got[k].ReadAt.Equal(want[k].ReadAt) {
			t.Fatalf("QueueReadsAfter(%s, 2)[%d] began at %s; want %s", after, k, got[k].ReadAt, want[k].ReadAt)
		}
		read, expected := got[k], want[k]
		read.ReadAt, expected.ReadAt = time.Time{}, time.Time{}
		if !reflect.DeepEqual(read, expected) {
			t.Fatalf("QueueReadsAfter(%s, 2)[%d] = %+v; want %+v", after, k, read, expected)
		}
	}
	if got, err := s.QueueReadsAfter(ctx, repo, after.Add(time.Hour), 10); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("QueueReadsAfter past the last read = %#v, %v; want an empty list", got, err)
	}
}
