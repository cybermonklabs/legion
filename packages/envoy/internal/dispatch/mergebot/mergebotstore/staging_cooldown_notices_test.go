package mergebotstore_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func insertEnding(t *testing.T, p *store.Pool, repo, members, verdict string, count int, ago time.Duration) time.Time {
	t.Helper()
	var at time.Time
	if err := p.QueryRow(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,cooldown_count,ended_at)
		values($1,gen_random_uuid(),gen_random_uuid(),'base',$2::jsonb,'[]',$3,$4,now()-$5::bigint*interval '1 microsecond') returning ended_at`,
		repo, members, verdict, count, ago.Microseconds()).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestEachMembersCooldownCountsItsOwnEndingsInAnyGroup(t *testing.T) {
	t.Parallel()
	t.Run("level_follows_the_member", func(t *testing.T) {
		t.Parallel()
		s, p := openStore(t)
		insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"},{"number":2,"head":"two"}]`, "cancelled_three_times", 1, 3*time.Hour)
		insertEnding(t, p, "acme/other", `[{"number":3,"head":"three"}]`, "cancelled_three_times", 1, 2*time.Hour)
		insertEnding(t, p, "acme/widgets", `[{"number":3,"head":"old-three"}]`, "stalled", 1, 2*time.Hour)
		last := insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"},{"number":3,"head":"three"}]`, "cancelled_three_times", 1, time.Minute)
		members := []mergebot.Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two"}, {Number: 3, Head: "three"}}
		holds, err := mergebot.ReadStagingHolds(t.Context(), s, "acme/widgets", members)
		if err != nil {
			t.Fatal(err)
		}
		got := map[int]time.Time{}
		for _, h := range holds {
			if h.OneMember {
				got[h.Members[0].Number] = h.Cooldown.Until
			}
		}
		if want1, want3 := last.Add(time.Hour), last.Add(30*time.Minute); len(got) != 2 || !got[1].Equal(want1) || !got[3].Equal(want3) {
			t.Fatalf("member cooldowns = %v; want #1 until %v (its second such ending), #3 until %v (its first at this head in this repository), #2 none", got, want1, want3)
		}
	})
	t.Run("another_ending_resets_the_member", func(t *testing.T) {
		t.Parallel()
		s, p := openStore(t)
		insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"}]`, "cancelled_three_times", 1, 3*time.Hour)
		insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"},{"number":5,"head":"five"}]`, "passed", 0, 2*time.Hour)
		insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"}]`, "cancelled_three_times", 2, 31*time.Minute)
		members := []mergebot.Member{{Number: 1, Head: "one"}}
		holds, err := mergebot.ReadStagingHolds(t.Context(), s, "acme/widgets", members)
		if eligible := mergebot.EligibleAfterStagingHolds(members, "base", holds); err != nil || len(eligible) != 1 {
			t.Fatalf("#1 is held 31 minutes after its first such ending since a pass: holds %+v, %v", holds, err)
		}
	})
}

// Rules 1 and 2: a wait belongs to a pull request at one head, and a new head ends the row. #1 ends
// stalled at head one, ends stalled at head two, and comes back to head one and ends stalled
// again: the last wait is the first of a row, 30 minutes, not two hours or one. The control, with
// no staging at head two, is an hour: the second ending in a row.
func TestAHeadThatComesBackStartsANewRowOfWaits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		between bool
		want    time.Duration
	}{
		{"control_the_same_head_twice", false, time.Hour},
		{"another_head_between", true, 30 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, p := openStore(t)
			insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"}]`, "stalled", 1, 2*time.Hour)
			if c.between {
				insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"two"},{"number":2,"head":"other"}]`, "stalled", 1, 90*time.Minute)
			}
			last := insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"}]`, "stalled", 1, time.Minute)
			waits, err := s.StagingMemberCooldowns(t.Context(), "acme/widgets", []mergebot.Member{{Number: 1, Head: "one"}})
			if w := waits[1]; err != nil || !w.Active || !w.Until.Equal(last.Add(c.want)) {
				t.Fatalf("#1's wait at head one = %+v %v; want until %v, %v after its last ending", waits, err, last.Add(c.want), c.want)
			}
		})
	}
}

// cooldown_count decides no wait of this build. The release before reads it while this release
// rolls out, so this build still writes it: the number of such endings in a row of the staging's
// exact members, at most 4. It counts the endings, whatever count each stored: a build that no
// longer writes the column leaves 0 there.
func TestTheCooldownCountWrittenForTheReleaseBeforeCountsTheEndings(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		stored []int
		want   int
	}{
		{"control_counts_as_written", []int{1, 2}, 3},
		{"counts_left_at_0", []int{0, 0}, 3},
		{"counts_left_at_0_capped", []int{0, 0, 0, 0}, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, p, st := pushStaging(t)
			keys := make([]string, len(st.Members))
			for i, m := range st.Members {
				keys[i] = fmt.Sprintf(`{"number":%d,"head":%q}`, m.Number, m.Head)
			}
			members := "[" + strings.Join(keys, ",") + "]"
			for i, count := range c.stored {
				verdict := []string{"stalled", "cancelled_three_times"}[i%2]
				insertEnding(t, p, st.Repo, members, verdict, count, time.Duration(len(c.stored)-i)*time.Hour)
			}
			snapshot, _, active, err := s.InFlightStaging(t.Context(), st.Repo)
			if err != nil || !active {
				t.Fatal(active, err)
			}
			if ok, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, snapshot.Progress(), "worker unavailable", mergebot.ModeStage, nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			var count int
			if err := p.QueryRow(t.Context(), `select cooldown_count from merge_bot_stagings where repo=$1 and id=$2`, st.Repo, st.ID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != c.want {
				t.Fatalf("after %d such endings of the same members that stored %v, the ending wrote cooldown_count %d; want %d", len(c.stored), c.stored, count, c.want)
			}
		})
	}
}

func TestInfrastructureNoticesGiveEachMemberItsOwnDeadline(t *testing.T) {
	t.Parallel()
	for _, verdict := range []mergebot.StagingVerdict{mergebot.StagingStalled, mergebot.StagingCancelledThrice} {
		t.Run(string(verdict), func(t *testing.T) {
			t.Parallel()
			s, p, st := pushStaging(t)
			first := st.Members[0]
			insertEnding(t, p, st.Repo, fmt.Sprintf(`[{"number":%d,"head":%q}]`, first.Number, first.Head), "cancelled_three_times", 1, time.Hour)
			if verdict == mergebot.StagingStalled {
				snapshot, _, active, err := s.InFlightStaging(t.Context(), st.Repo)
				if err != nil || !active {
					t.Fatal(active, err)
				}
				if ok, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, snapshot.Progress(), "worker unavailable", mergebot.ModeLand, nil); err != nil || !ok {
					t.Fatal(ok, err)
				}
			} else {
				var left []mergebot.StagingLeft
				for _, m := range st.Members {
					left = append(left, mergebot.StagingLeft{Number: m.Number, Head: m.Head, Reason: mergebot.LeftCancelledThrice, Run: 101, Test: "shard"})
				}
				if ok, err := s.EndStaging(t.Context(), st.Repo, st.ID, 1, 101, verdict, left, nil, mergebot.ModeLand); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			ended, ok, err := s.Staging(t.Context(), st.Repo, st.ID)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			want := map[int]time.Time{first.Number: ended.EndedAt.Add(time.Hour), st.Members[1].Number: ended.EndedAt.Add(30 * time.Minute)}
			notices, err := s.UntoldLeft(t.Context(), st.Repo, 10)
			if err != nil || len(notices) != len(want) {
				t.Fatalf("pending infrastructure notices = %+v %v", notices, err)
			}
			for _, notice := range notices {
				if !notice.RetryAfter.Equal(want[notice.Number]) {
					t.Fatalf("#%d's notice gives %v; want %v, from its own run of such endings that ends at %v", notice.Number, notice.RetryAfter, want[notice.Number], ended.EndedAt)
				}
			}
		})
	}
}

func TestInfrastructureNoticesUseTheRecordedRetryDeadline(t *testing.T) {
	t.Parallel()
	for _, verdict := range []mergebot.StagingVerdict{mergebot.StagingStalled, mergebot.StagingCancelledThrice} {
		t.Run(string(verdict), func(t *testing.T) {
			s, p, st := pushStaging(t)
			if verdict == mergebot.StagingStalled {
				snapshot, _, active, err := s.InFlightStaging(t.Context(), st.Repo)
				if err != nil || !active {
					t.Fatal(active, err)
				}
				if ok, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, snapshot.Progress(), "worker unavailable", mergebot.ModeLand, nil); err != nil || !ok {
					t.Fatal(ok, err)
				}
			} else {
				var left []mergebot.StagingLeft
				for _, m := range st.Members {
					left = append(left, mergebot.StagingLeft{Number: m.Number, Head: m.Head, Reason: mergebot.LeftCancelledThrice, Run: 101, Test: "shard"})
				}
				if ok, err := s.EndStaging(t.Context(), st.Repo, st.ID, 1, 101, verdict, left, nil, mergebot.ModeLand); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			var endedMode string
			if err := p.QueryRow(t.Context(), `select ended_mode from merge_bot_stagings where repo=$1 and id=$2`, st.Repo, st.ID).Scan(&endedMode); err != nil || endedMode != mergebot.ModeLand {
				t.Fatalf("infrastructure ending mode = %q, %v", endedMode, err)
			}
			ended, ok, err := s.Staging(t.Context(), st.Repo, st.ID)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			notices, err := s.UntoldLeft(t.Context(), st.Repo, 10)
			if err != nil || len(notices) != len(st.Members) {
				t.Fatalf("pending infrastructure notices = %+v %v", notices, err)
			}
			for _, notice := range notices {
				if !notice.RetryAfter.Equal(ended.EndedAt.Add(30 * time.Minute)) {
					t.Fatalf("notice deadline did not come from its ending: %+v, end %v", notice, ended.EndedAt)
				}
			}
		})
	}
}

// Each unit has its own two calls. One refusal of a stack and one of its lower layer alone are no second
// refusal, and start no wait of that layer.
func TestARefusalOfAStackAndOneOfItsLowerLayerStartNoWait(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	members := []mergebot.Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two"}}
	ended := insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"},{"number":2,"head":"two"}]`, "passed", 0, time.Minute)
	refuse := func(layers string) map[int]mergebot.StagingCooldown {
		t.Helper()
		if _, err := p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,layers,refused_kind,refused_reason)
			select repo,id,'failure_posted',$2::jsonb,'github_refused','HTTP 405' from merge_bot_stagings where ended_at=$1`, ended, layers); err != nil {
			t.Fatal(err)
		}
		waits, err := s.StagingMemberCooldowns(t.Context(), "acme/widgets", members)
		if err != nil {
			t.Fatal(err)
		}
		return waits
	}
	refuse(`[{"number":1,"head":"one"},{"number":2,"head":"two"}]`)
	if waits := refuse(`[{"number":1,"head":"one"}]`); len(waits) != 0 {
		t.Fatalf("after one refusal of each unit the waits are %+v, want none", waits)
	}
	if waits := refuse(`[{"number":1,"head":"one"}]`); len(waits) != 1 || !waits[1].Active {
		t.Fatalf("control: after two refusals of #1 alone the waits are %+v, want one of #1", waits)
	}
}

// A member that GitHub refused twice waits at that head, also where the others of its staging merged:
// 30 minutes, then an hour after the next such staging. One refusal starts no wait, and a staging that
// ended with none ends the row.
func TestAMemberThatGitHubRefusedTwiceWaitsWhereTheOthersMerged(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	members := []mergebot.Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two"}}
	for i, row := range []struct {
		refusals int
		wait     time.Duration
	}{{1, 0}, {2, 30 * time.Minute}, {2, time.Hour}, {0, 0}} {
		ended := insertEnding(t, p, "acme/widgets", `[{"number":1,"head":"one"},{"number":2,"head":"two"}]`, "passed", 0, time.Duration(4-i)*time.Minute)
		for range row.refusals {
			if _, err := p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,layers,refused_kind,refused_reason)
				select repo,id,'failure_posted','[{"number":2,"head":"two"}]','github_refused','HTTP 405' from merge_bot_stagings where ended_at=$1`, ended); err != nil {
				t.Fatal(err)
			}
		}
		waits, err := s.StagingMemberCooldowns(t.Context(), "acme/widgets", members)
		if err != nil {
			t.Fatal(err)
		}
		want := map[int]mergebot.StagingCooldown{}
		if row.wait > 0 {
			want[2] = mergebot.StagingCooldown{Until: ended.Add(row.wait), Active: true}
		}
		if len(waits) != len(want) || !waits[2].Until.Equal(want[2].Until) || waits[2].Active != want[2].Active {
			t.Fatalf("after staging %d, with %d refusals of #2, the waits are %+v; want %+v", i+1, row.refusals, waits, want)
		}
	}
}
