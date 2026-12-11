package mergebot_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/ordertest"
)

func TestReauditThreeWayRankOrder(t *testing.T) {
	t.Parallel()
	p, q, r := readyPull(1, 1), readyPull(2, 1), readyPull(3, 1)
	p.Rank.Project, p.Rank.BoardRank = "ONE", "z"
	q.Rank.Project, q.Rank.BoardRank = "TWO", "m"
	r.Rank.Project, r.Rank.BoardRank = "ONE", "a"
	in := botInput([]mergewindow.PullRequest{p, q, r}, 4)
	for k := range in.Evaluation.Admissions {
		in.Evaluation.Admissions[k].Since = botPassAt.Add(time.Duration(k) * time.Minute)
	}
	t.Run("control two comparable ranks", func(t *testing.T) {
		got := mergebot.Order([]mergewindow.Admission{in.Evaluation.Admissions[0], in.Evaluation.Admissions[2]}, []mergewindow.PullRequest{p, r})
		if got[0].Number != 3 {
			t.Fatalf("two-head control=%+v", got)
		}
	})
	t.Run("cross project readiness hides higher board rank", func(t *testing.T) {
		got := mergebot.Build(in)
		members := botMembers(got)
		at1, at3 := -1, -1
		for k, n := range members {
			if n == 1 {
				at1 = k
			}
			if n == 3 {
				at3 = k
			}
		}
		if mergewindow.CompareRank(r.Rank, p.Rank) != mergewindow.Above {
			t.Fatal("fixture does not order #3 above #1")
		}
		if at1 < 0 || at3 < 0 {
			t.Fatalf("Order outputs %v without both expected members #1 and #3", members)
		}
		if at3 > at1 {
			t.Fatalf("Order outputs %v although shared CompareRank places #3 above #1", members)
		}
	})
}

// CompareRank can leave projects unordered while constraining members of one project.
// A result must preserve every precedence edge, not only the adjacent pairs a sort compares.
// Enumerate both input lists independently so neither GitHub's list order nor snapshot order
// can choose which linear extension is returned.
func TestMergeBotOrderExtendsGeneratedPartialRanksInEveryInputOrder(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7964, 1))
	projects := []string{"ONE", "TWO", "THREE"}
	boardRanks := []string{"", "a", "b", "z"}
	orders, comparable, unordered := 0, 0, 0
	for set := range 48 {
		t.Run(fmt.Sprintf("set_%02d", set), func(t *testing.T) {
			prs := make([]mergewindow.PullRequest, 3+set%3)
			admissions := make([]mergewindow.Admission, len(prs))
			ranks := make(map[int]mergewindow.DeliveryRank, len(prs))
			for i := range prs {
				p := readyPull(i+1, random.IntN(4))
				p.Rank.Project = projects[random.IntN(len(projects))]
				p.Rank.BoardRank = boardRanks[random.IntN(len(boardRanks))]
				if random.IntN(6) == 0 {
					p.Rank.Priority = nil
				}
				prs[i], ranks[p.Number] = p, p.Rank
				admissions[i] = mergewindow.Admission{Number: p.Number, Head: p.Head, Kind: mergewindow.Free}
				if minute := random.IntN(5); minute != 0 {
					admissions[i].Since = botPassAt.Add(time.Duration(minute) * time.Minute)
				}
			}
			if set%2 == 0 {
				// Force incomparable ranks between a reversed comparable pair. Uniform
				// sampling alone rarely exercises this shape at one priority.
				project, priority := random.IntN(len(projects)), random.IntN(4)
				low := random.IntN(len(boardRanks) - 1)
				high := low + 1 + random.IntN(len(boardRanks)-low-1)
				for i := range 3 {
					prs[i].Rank.Project, prs[i].Rank.Priority = projects[project], &priority
					admissions[i].Since = botPassAt.Add(time.Duration(i) * time.Minute)
				}
				prs[1].Rank.Project = projects[(project+1)%len(projects)]
				prs[0].Rank.BoardRank, prs[2].Rank.BoardRank = boardRanks[high], boardRanks[low]
				for _, p := range prs[:3] {
					ranks[p.Number] = p.Rank
				}
			}
			for i, a := range prs {
				for _, b := range prs[i+1:] {
					if mergewindow.CompareRank(a.Rank, b.Rank) == mergewindow.Equal {
						unordered++
					} else {
						comparable++
					}
				}
			}
			want := mergebot.Order(admissions, prs)
			ordertest.EveryOrder(admissions, func(list []mergewindow.Admission) {
				ordertest.EveryOrder(prs, func(snapshot []mergewindow.PullRequest) {
					got := mergebot.Order(list, snapshot)
					orders++
					if !slices.Equal(got, want) {
						t.Fatalf("Order depends on input order: got %v, want %v; admissions=%v ranks=%v", got, want, list, ranks)
					}
					if len(got) != len(admissions) {
						t.Fatalf("Order returned %d admissions, want %d", len(got), len(admissions))
					}
					for i, earlier := range got {
						for _, later := range got[i+1:] {
							if mergewindow.CompareRank(ranks[later.Number], ranks[earlier.Number]) == mergewindow.Above {
								t.Fatalf("Order puts #%d before higher-ranked #%d: got %v; ranks=%v", earlier.Number, later.Number, got, ranks)
							}
						}
					}
				})
			})
		})
	}
	if comparable == 0 || unordered == 0 || orders == 0 {
		t.Fatalf("generated cases did not cover both kinds of rank pair: comparable=%d unordered=%d orders=%d", comparable, unordered, orders)
	}
	t.Logf("%d generated sets; %d pairs of input orders; %d comparable and %d unordered rank pairs", 48, orders, comparable, unordered)
}
