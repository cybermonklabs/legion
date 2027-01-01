package mergewindow_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

func questionSet(s mergewindow.Snapshot) map[conflicts.Question]bool {
	set := map[conflicts.Question]bool{}
	for _, q := range mergewindow.Needed(s) {
		set[q] = true
	}
	return set
}

// A pass asks no more about pull requests whose offer the merge bot has not read than it asks once
// the bot takes each of them. After a push to the base GitHub answers `mergeable` UNKNOWN for many
// pull requests at once; where each of them was asked about against every open pull request, whatever
// their ranks, one pass owed more questions than the worker answers in several.
func TestUnreadOffersAskNoMoreThanTakenOnes(t *testing.T) {
	t.Parallel()
	const open, unread = 870, 156
	snapshot := func(offer func(n int) mergewindow.BotTake) mergewindow.Snapshot {
		bot := &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{}}
		var prs []mergewindow.PullRequest
		for n := 1; n <= open; n++ {
			rank := noIssue
			if n%3 == 0 {
				rank = issueAt("ACME", n)
			}
			prs = append(prs, pull(n, rank))
			switch {
			case n%5 == 0 && n/5 <= unread:
				bot.Takes[n] = offer(n)
			case n%12 == 1:
				bot.Takes[n] = mergewindow.BotTake{Take: true}
			default:
				bot.Takes[n] = mergewindow.BotTake{}
			}
		}
		s := window(prs...)
		s.Bot = bot
		return s
	}
	taken := questionSet(snapshot(func(int) mergewindow.BotTake { return mergewindow.BotTake{Take: true} }))
	pending := questionSet(snapshot(func(n int) mergewindow.BotTake {
		return mergewindow.BotTake{Unread: mergewindow.PendingMergeability(n)}
	}))
	if len(taken) == 0 {
		t.Fatal("the control asks no question")
	}
	extra := 0
	for q := range pending {
		if !taken[q] {
			extra++
		}
	}
	if extra != 0 {
		t.Fatalf("with %d offers unread a pass asks %d questions, %d of them not among the %d it asks with those offers taken", unread, len(pending), extra, len(taken))
	}
}

// Every question that a reading of the unread facts would bring is asked for the same pull request
// while they are unread: an answer that arrives then judges the pull request at once, and the replay
// of the readings (completionIndex) never lacks an answer nobody asked for. Each seed is a few pull
// requests, some in one stack, at an inherited rank, in flight or at a shared head, and at most two
// of them with an unread rank, checks or offer.
func TestEveryQuestionOfAPossibleReadingIsAsked(t *testing.T) {
	t.Parallel()
	const seeds, open = 600, 6
	ranks := []mergewindow.DeliveryRank{noIssue, issueAt("ACME", 5), issueAt("ACME", 35), issueAt("ACME", 75)}
	readings, brought := 0, 0
	for seed := range uint64(seeds) {
		r := rand.New(rand.NewPCG(seed, 10216))
		withBot := r.IntN(4) != 0
		takes := map[int]mergewindow.BotTake{}
		var prs []mergewindow.PullRequest
		var inFlight []mergewindow.HeadRef
		for n := 1; n <= open; n++ {
			rank := noIssue
			if r.IntN(4) != 0 {
				rank = issueAt("ACME", 10*(1+r.IntN(8)))
				if r.IntN(4) == 0 {
					rank = rankOf(rank.Ranked.Own, issueAt("ACME", 10*(1+r.IntN(8))).Ranked.Own)
				}
			}
			p := pull(n, rank)
			if n == open && r.IntN(4) == 0 {
				atHead(headOf(n - 1))(&p)
			}
			if n <= 3 && seed%2 == 0 {
				base := "main"
				if n > 1 {
					base = fmt.Sprintf("b%d", n-1)
				}
				layerOf(7, base)(&p)
			}
			if r.IntN(5) == 0 {
				changesRequested(&p)
			}
			takes[n] = mergewindow.BotTake{Take: r.IntN(3) != 0}
			if r.IntN(8) == 0 {
				inFlight = append(inFlight, mergewindow.HeadRef{Number: n, Head: p.Head})
			}
			prs = append(prs, p)
		}
		snapshot := func(prs []mergewindow.PullRequest, takes map[int]mergewindow.BotTake) mergewindow.Snapshot {
			s := window(prs...)
			if withBot {
				// The window asks for no offer of a pull request in flight (botTakes).
				offers := maps.Clone(takes)
				for _, m := range inFlight {
					delete(offers, m.Number)
				}
				s.Bot = &mergewindow.BotFacts{Takes: offers, InFlight: inFlight}
			}
			return s
		}
		type reading struct {
			pull mergewindow.PullRequest
			take mergewindow.BotTake
		}
		possible := map[int][]reading{}
		for range 1 + r.IntN(2) {
			i := r.IntN(open)
			if possible[i] != nil {
				continue
			}
			read := prs[i]
			rows := []reading{{read, mergewindow.BotTake{Take: true}}, {read, mergewindow.BotTake{}}}
			switch r.IntN(3) {
			case 0:
				takes[read.Number] = mergewindow.BotTake{Unread: mergewindow.PendingMergeability(read.Number)}
			case 1:
				prs[i].ChecksHead, prs[i].PassedChecks = "older", nil
				delete(takes, read.Number)
				failed := read
				failed.PassedChecks, failed.FailedChecks = nil, []string{"ci-ok"}
				rows = append(rows, reading{failed, mergewindow.BotTake{}})
			case 2:
				unread := fmt.Sprintf("the Dispatch issue of #%d", read.Number)
				prs[i].Rank = mergewindow.DeliveryRank{Unread: unread}
				takes[read.Number] = mergewindow.BotTake{Unread: unread}
				rows = nil
				for _, rank := range ranks {
					ranked := read
					ranked.Rank = rank
					rows = append(rows, reading{ranked, mergewindow.BotTake{Take: true}}, reading{ranked, mergewindow.BotTake{}})
				}
			}
			possible[i] = rows
		}
		asked := mergewindow.AskedBySubject(snapshot(prs, takes))
		worlds := []mergewindow.Snapshot{snapshot(prs, takes)}
		for i, rows := range possible {
			var next []mergewindow.Snapshot
			for _, w := range worlds {
				for _, row := range rows {
					read, readTakes := slices.Clone(w.PullRequests), map[int]mergewindow.BotTake{}
					read[i] = row.pull
					if withBot {
						for n, take := range w.Bot.Takes {
							readTakes[n] = take
						}
					}
					readTakes[row.pull.Number] = row.take
					next = append(next, snapshot(read, readTakes))
				}
			}
			worlds = next
		}
		for _, w := range worlds {
			readings++
			for n := 1; n <= open; n++ {
				for _, q := range mergewindow.QuestionsOf(w, n) {
					brought++
					if !slices.Contains(asked[n], q) {
						t.Fatalf("seed %d: a reading needs %+v to judge #%d, which the pass with the unread facts does not ask for it\nunread: %+v, takes %+v\nread: %+v, takes %+v",
							seed, q, n, prs, takes, w.PullRequests, w.Bot)
					}
				}
			}
		}
	}
	if readings < seeds || brought == 0 {
		t.Fatalf("%d readings brought %d questions, want at least one reading of each of the %d seeds and some questions", readings, brought, seeds)
	}
}
