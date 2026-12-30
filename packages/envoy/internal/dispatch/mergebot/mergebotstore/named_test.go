package mergebotstore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestADepartureKeepsThePullRequestsThatItsTestNames writes a departure in each way there is, with names that are not
// known, with none and with some, and reads them back for the comment and for the staging's day.
func TestADepartureKeepsThePullRequestsThatItsTestNames(t *testing.T) {
	t.Parallel()
	want := map[int][]int{1: nil, 2: {}, 3: {41, 7}}
	for _, writer := range []struct {
		name  string
		write func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging)
	}{
		{"at the staging's end", func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			var left []mergebot.StagingLeft
			for number, named := range want {
				left = append(left, mergebot.StagingLeft{Number: number, Head: "head", Reason: mergebot.LeftNotReady, Named: named})
			}
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingNotReady, left, nil, mergebot.ModeLand); err != nil || !ok {
				t.Fatalf("EndStaging = %t, %v", ok, err)
			}
		}},
		{"by a landing", func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			for number, named := range want {
				if err := s.RecordLandingDeparture(t.Context(), mergebot.StagingLeft{Repo: g.Repo, Staging: g.ID, Number: number, Head: "head", Reason: mergebot.LeftNotReady, Named: named}); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"with a half of its split", func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) {
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{1, 2, 3}, {4}}, mergebot.ModeLand); err != nil || !ok {
				t.Fatalf("EndStaging = %t, %v", ok, err)
			}
			var drops []mergebot.StagingDrop
			for number, named := range want {
				drops = append(drops, mergebot.StagingDrop{Member: mergebot.Member{Number: number, Head: "head"}, Named: named})
			}
			if ok, err := s.ConsumeStagingHalf(t.Context(), g.Repo, g.ID, []int{1, 2, 3}, drops); err != nil || !ok {
				t.Fatalf("ConsumeStagingHalf = %t, %v", ok, err)
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			s, p, g := stagingFixture(t)
			var started time.Time
			if err := p.QueryRow(t.Context(), `select started_at from merge_bot_stagings where repo=$1 and id=$2`, g.Repo, g.ID).Scan(&started); err != nil {
				t.Fatal(err)
			}
			writer.write(t, s, g)
			untold, err := s.UntoldLeft(t.Context(), g.Repo, 10)
			if err != nil {
				t.Fatal(err)
			}
			day, err := s.DayStagingLeft(t.Context(), g.Repo, started)
			if err != nil {
				t.Fatal(err)
			}
			told, shown := map[int][]int{}, map[int][]int{}
			for _, left := range untold {
				told[left.Number] = left.Named
			}
			for _, left := range day {
				shown[left.Number] = left.Named
			}
			if !reflect.DeepEqual(told, want) || !reflect.DeepEqual(shown, want) {
				t.Errorf("the comment's read names %#v and the day's %#v, want %#v", told, shown, want)
			}
		})
	}
}

func TestTheNoticeOfAnUnknownUnitNamesItsOtherMembers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		end             func(t *testing.T, s *mergebotstore.Store, p *store.Pool, g mergebot.Staging) (bool, error)
		pair, singleton map[int][]int
	}{
		{"for a reason in the bot's own words", func(t *testing.T, s *mergebotstore.Store, _ *store.Pool, g mergebot.Staging) (bool, error) {
			return s.EndUnknownStaging(t.Context(), g.Repo, g.ID, 1, 101, "the changes of member #1 are truncated", true, mergebot.ModeLand)
		}, map[int][]int{1: {2}, 2: {1}}, map[int][]int{1: {}}},
		{"for a reason that copies the name of a job", func(t *testing.T, s *mergebotstore.Store, _ *store.Pool, g mergebot.Staging) (bool, error) {
			return s.EndUnknownStaging(t.Context(), g.Repo, g.ID, 1, 101, `job "Retest PR #42" exceeded its execution time limit`, false, mergebot.ModeLand)
		}, map[int][]int{1: nil, 2: nil}, map[int][]int{1: nil}},
		{"for a reason that an older build stored", func(t *testing.T, _ *mergebotstore.Store, p *store.Pool, g mergebot.Staging) (bool, error) {
			tag, err := p.Exec(t.Context(), `update merge_bot_stagings set verdict='unknown',unknown_reason='job "Retest PR #42" exceeded its execution time limit',hold_count=1,ended_at=now()
				where repo=$1 and id=$2`, g.Repo, g.ID)
			return tag.RowsAffected() == 1, err
		}, map[int][]int{1: nil, 2: nil}, map[int][]int{1: nil}},
		{"for a stall", func(t *testing.T, s *mergebotstore.Store, _ *store.Pool, g mergebot.Staging) (bool, error) {
			running, _, _, err := s.InFlightStaging(t.Context(), g.Repo)
			if err != nil {
				return false, err
			}
			return s.EndStalledStaging(t.Context(), g.Repo, g.ID, running.Progress(), "the staging push did not finish within its 30-minute send budget", true, mergebot.ModeLand)
		}, map[int][]int{1: {2}, 2: {1}}, map[int][]int{1: {}}},
		{"for a stall that an older build stored", func(t *testing.T, _ *mergebotstore.Store, p *store.Pool, g mergebot.Staging) (bool, error) {
			tag, err := p.Exec(t.Context(), `update merge_bot_stagings set verdict='stalled',unknown_reason='GitHub refused the push: see #42',cooldown_count=1,ended_at=now()
				where repo=$1 and id=$2`, g.Repo, g.ID)
			return tag.RowsAffected() == 1, err
		}, map[int][]int{1: nil, 2: nil}, map[int][]int{1: nil}},
	} {
		for size, want := range map[string]map[int][]int{"pair": row.pair, "singleton": row.singleton} {
			t.Run(row.name+"/"+size, func(t *testing.T) {
				t.Parallel()
				s, p, g := pushStaging(t)
				if size == "singleton" {
					if _, err := p.Exec(t.Context(), `update merge_bot_stagings set members=members-1 where repo=$1 and id=$2`, g.Repo, g.ID); err != nil {
						t.Fatal(err)
					}
				}
				if ok, err := row.end(t, s, p, g); err != nil || !ok {
					t.Fatalf("the unit's end = %t, %v", ok, err)
				}
				untold, err := s.UntoldLeft(t.Context(), g.Repo, 10)
				if err != nil {
					t.Fatal(err)
				}
				named := map[int][]int{}
				for _, left := range untold {
					named[left.Number] = left.Named
				}
				if !reflect.DeepEqual(named, want) {
					t.Errorf("the notices name %#v, want %#v", named, want)
				}
			})
		}
	}
}

func TestAGroupKeepsWhatItsVerdictsName(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	g := group(t, pool, "acme/widgets", day)
	g.Verdicts = []mergebot.WindowVerdict{
		{Number: 1, Head: "head-1", Line: "#1 is not judged."},
		{Number: 2, Head: "head-2", Line: "#2 is free.", Named: []int{}},
		{Number: 3, Head: "head-3", Line: "#3 waits for #2.", Named: []int{2}},
	}
	record(t, s, g)
	got, found, err := s.LastGroup(t.Context(), g.Repo)
	if err != nil || !found || !reflect.DeepEqual(got.Verdicts, g.Verdicts) {
		t.Fatalf("LastGroup = %#v, %t, %v; want the verdicts %#v", got.Verdicts, found, err, g.Verdicts)
	}
	for i := range got.Verdicts {
		got.Verdicts[i].Named = nil
	}
	for i := range got.LeftOut {
		got.LeftOut[i].NamesKnown = false
	}
	if !mergebot.SameGroup(got, g) {
		t.Error("a group recorded without what its texts name differs from the same group with it, want no new record")
	}
}
