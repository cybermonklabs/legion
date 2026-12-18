package mergebotstore

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A queue read keeps every entry with no merge group in one group where the first of them stands
// (delivery's recordQueueRead), so with such entries on both sides of a merge group the order of
// the stored groups is not the queue's order. The suffix stays follow the entries' places.
func TestSnapshotSuffixStaysFollowTheQueuePlacesAcrossTheGroupWithNoMergeGroup(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := New(pool)
	type stay struct {
		number   int
		position int
	}
	for _, tc := range []struct {
		name    string
		repo    string
		groups  string // as recordQueueRead stores the read
		members []mergebot.Member
		want    []stay
	}{{
		// The queue: #1 with no merge group, #2 in g, #3 with no merge group. g's members are #1
		// and #2, and #3 stands behind them.
		name:    "the members' prefix",
		repo:    "acme/prefix",
		groups:  `[{"entries":[{"number":1,"head":"h1","position":1},{"number":3,"head":"h3","position":3}]},{"group_sha":"g","entries":[{"number":2,"head":"h2","position":2}]}]`,
		members: []mergebot.Member{{Number: 1, Head: "h1"}, {Number: 2, Head: "h2"}},
		want:    []stay{{3, 3}},
	}, {
		// The queue: #1 in g, #2 with no merge group, #3 in h, #4 with no merge group.
		name:    "the suffix's places",
		repo:    "acme/suffix",
		groups:  `[{"group_sha":"g","entries":[{"number":1,"head":"h1","position":1}]},{"entries":[{"number":2,"head":"h2","position":2},{"number":4,"head":"h4","position":4}]},{"group_sha":"h","entries":[{"number":3,"head":"h3","position":3}]}]`,
		members: []mergebot.Member{{Number: 1, Head: "h1"}},
		want:    []stay{{2, 2}, {3, 3}, {4, 4}},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := pool.Query(t.Context(), `insert into merge_bot_queue_reads(repo,read_at,groups)
 values($1,clock_timestamp(),$2::jsonb) returning read_at,groups`, tc.repo, tc.groups)
			reads, err := collectQueueReads(tc.repo, rows, err)
			if err != nil || len(reads) != 1 {
				t.Fatalf("queue read = %+v, %v", reads, err)
			}
			snapshot := reads[0]
			got, err := s.snapshotSuffixStays(t.Context(), tc.repo, tc.members, snapshot)
			if err != nil {
				t.Fatal(err)
			}
			same := len(got) == len(tc.want)
			for k := 0; same && k < len(got); k++ {
				same = got[k].Number == tc.want[k].number && got[k].Head == fmt.Sprintf("h%d", tc.want[k].number) &&
					got[k].Position == tc.want[k].position && got[k].StartedAt.Equal(snapshot.ReadAt)
			}
			if !same {
				t.Fatalf("suffix stays = %+v, want (number, position) %v in queue order, each started at %s", got, tc.want, snapshot.ReadAt)
			}
		})
	}
}

// The cost of an out-of-order walk: of two larger groups that both passed after #1, the one whose
// later members stand in the queue in its order is the stay, and the one in the other order is
// not. The queue is #1 in g, #2 with no merge group, #3 in h, #4 with no merge group.
func TestPassedStagingForStaysOnTheLargerGroupWhoseMembersStandInItsOrder(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := New(pool)
	const repo = "acme/widgets"
	member := func(n int) mergebot.Member { return mergebot.Member{Number: n, Head: fmt.Sprintf("h%d", n)} }
	passed := func(members ...mergebot.Member) uuid.UUID {
		staging := mergebot.Staging{Repo: repo, ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: members}
		if ok, err := s.StartStaging(t.Context(), staging); err != nil || !ok {
			t.Fatalf("start %+v = %t, %v", members, ok, err)
		}
		if ok, err := s.RecordStagingBuild(t.Context(), repo, staging.ID, "commit", "tree", []string{"commit"}); err != nil || !ok {
			t.Fatalf("build %+v = %t, %v", members, ok, err)
		}
		if ok, err := s.EndStaging(t.Context(), repo, staging.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); err != nil || !ok {
			t.Fatalf("end %+v = %t, %v", members, ok, err)
		}
		return staging.ID
	}
	inOrder := passed(member(1), member(3), member(4))
	outOfOrder := passed(member(1), member(4), member(3))
	var at time.Time
	if err := pool.QueryRow(t.Context(), `insert into merge_bot_queue_reads(repo,read_at,groups)
 values($1,clock_timestamp(),'[{"group_sha":"g","entries":[{"number":1,"head":"h1","position":1}]},{"entries":[{"number":2,"head":"h2","position":2},{"number":4,"head":"h4","position":4}]},{"group_sha":"h","entries":[{"number":3,"head":"h3","position":3}]}]') returning read_at`, repo).Scan(&at); err != nil {
		t.Fatal(err)
	}
	_, prefix, hasExact, hasPrefix, err := s.PassedStagingFor(t.Context(), repo, []mergebot.Member{member(1)}, at)
	if err != nil || hasExact || !hasPrefix || prefix.ID != inOrder {
		t.Fatalf("stay = %s (found %t, exact %t, %v), want %s, the group #1 #3 #4; %s is #1 #4 #3", prefix.ID, hasPrefix, hasExact, err, inOrder, outOfOrder)
	}
}
