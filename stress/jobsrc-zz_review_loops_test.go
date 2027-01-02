package main

import (
	"encoding/json"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
)

func reviewSeeds(first, count int) []int {
	var seeds []int
	for _, named := range strings.Fields(os.Getenv("REVIEW_NAMED")) {
		seed, _ := strconv.Atoi(named)
		seeds = append(seeds, seed)
	}
	if len(seeds) == 0 {
		for seed := first; seed < first+count; seed++ {
			seeds = append(seeds, seed)
		}
	}
	return seeds
}

type reviewLoops struct {
	*reviewOrders
	acts sync.WaitGroup
	went bool
}

func (l *reviewLoops) slow(quiet time.Time, state string) {
	if time.Since(quiet) < 20*time.Second {
		return
	}
	l.t.Logf("SLOWCASE quiet began %s: %s", quiet.UTC().Format("15:04:05.000"), state)
	lines := strings.Split(strings.TrimSpace(l.lane.harness.logs.String()), "\n")
	last, same := "", 0
	for _, line := range lines {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil {
			continue
		}
		at, _ := fields["time"].(string)
		msg, _ := fields["msg"].(string)
		if msg == last {
			same++
			if same > 12 {
				continue
			}
		} else {
			last, same = msg, 0
		}
		rest := ""
		for _, k := range []string{"level", "from", "part", "role", "error", "err", "retry_in", "pause", "sequence", "reason"} {
			if v, ok := fields[k]; ok {
				rest += fmt.Sprintf(" %s=%v", k, v)
			}
		}
		if len(rest) > 260 {
			rest = rest[:260]
		}
		if len(at) > 23 {
			at = at[11:23]
		}
		l.t.Logf("SLOWLINE %s %s%s", at, msg, rest)
	}
}

func (l *reviewLoops) gaveUp() {
	for _, line := range linesIn(l.lane.harness.logs.String(), "listener kept role sweep could not read the kept copies", nil) {
		if from, _ := line["from"].(float64); from == 0 {
			l.t.Logf("GAVEUP a whole walk")
			return
		}
	}
}

func (l *reviewLoops) act(do func()) {
	l.acts.Add(1)
	done := make(chan struct{})
	go func() {
		defer l.acts.Done()
		defer close(done)
		do()
	}()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
	}
}

func (l *reviewLoops) happens(what string) {
	switch what {
	case "silence":
		span := time.Duration(18000+l.random.IntN(8000)) * time.Millisecond
		l.relay.Cut()
		l.acts.Add(1)
		time.AfterFunc(span, func() { defer l.acts.Done(); l.relay.Restore() })
		l.log = append(l.log, fmt.Sprintf("%d:silence for %s", l.seen, span))
	case "given up":
		span := time.Duration(30+l.random.IntN(1500)) * time.Millisecond
		l.relay.Cut()
		l.acts.Add(1)
		time.AfterFunc(span, func() { defer l.acts.Done(); l.relay.Restore() })
		l.log = append(l.log, fmt.Sprintf("%d:cut for %s", l.seen, span))
	case "newer":
		if len(l.newer) == 2 {
			return
		}
		name := fmt.Sprintf("newer-%d", len(l.newer))
		l.newer = append(l.newer, "")
		at := len(l.newer) - 1
		l.act(func() { key := l.keep(l.t, blockedFirst, name); l.keys.Store(at, key) })
		l.log = append(l.log, fmt.Sprintf("%d:newer", l.seen))
	case "held":
		if l.held {
			return
		}
		l.held = true
		l.act(func() { l.hold(l.t, blockedFirst) })
		l.log = append(l.log, fmt.Sprintf("%d:held", l.seen))
	default:
		l.reviewOrders.happens(what)
		if strings.HasPrefix(what, "former") || what == "a drain sees it open" || what == "opens" {
			l.went = true
		}
	}
}

func (l *reviewLoops) step(seq uint64, front bool) {
	walks, mark := &l.cfg.roleKeepDrains.walks, uint64(0)
	walks.mu.Lock()
	if walks.term != nil {
		mark = walks.term.sweep.mark.Sequence
	}
	walks.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen++
	var due []string
	l.events = slices.DeleteFunc(l.events, func(e reviewEvent) bool {
		is := l.seen >= e.at && (!e.mark || seq != 0 && seq == mark) && (!e.front || front && l.went)
		if is {
			due = append(due, e.what)
		}
		return is
	})
	for _, what := range due {
		l.happens(what)
	}
}

// aim makes the orders that the five known losses need more frequent: a count that fails at first, so that a part is
// noted and no gap is written yet, and an answer that takes the note just as the sweep reads back what its start rests on.
func (l *reviewLoops) aim() {
	pick := func(kinds ...string) string { return kinds[l.random.IntN(len(kinds))] }
	l.events = nil
	for range 1 + l.random.IntN(2) {
		l.events = append(l.events, reviewEvent{at: 12 + l.random.IntN(50), mark: l.random.IntN(4) != 0, what: pick("former closes", "former closes", "former ends the count", "a drain sees it open", "opens")})
	}
	for range l.random.IntN(3) {
		l.events = append(l.events, reviewEvent{at: 12 + l.random.IntN(90), mark: l.random.IntN(3) == 0, what: pick("given up", "former notes", "count fails", "drain", "blocked again", "former closes")})
	}
	l.events = append(l.events, reviewEvent{at: l.random.IntN(70), what: "newer"})
	if l.random.IntN(3) == 0 {
		l.events = append(l.events, reviewEvent{at: l.random.IntN(30), what: "held"})
	}
	if l.random.IntN(3) == 0 {
		l.events = l.events[:len(l.events)-1]
	}
	if l.random.IntN(3) != 0 { // the whole walk that follows is cut off before it comes to the part
		l.events = append(l.events, reviewEvent{at: 12, front: true, what: "silence"})
	}
	l.countFails.Store(1 + int32(l.random.IntN(6)))
}

func TestReviewLoopsLoseNoMessageInSilence(t *testing.T) {
	first, _ := strconv.Atoi(os.Getenv("REVIEW_FIRST"))
	count, _ := strconv.Atoi(os.Getenv("REVIEW_SEEDS"))
	if count == 0 {
		t.Skip("REVIEW_SEEDS says how many")
	}
	for _, seed := range reviewSeeds(first, count) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(uint64(seed), 9913))
			l := &reviewLoops{reviewOrders: &reviewOrders{reviewGap: newReviewGap(t), t: t, random: random, blocked: true}}
			for range 2 + random.IntN(6) {
				l.events = append(l.events, reviewEvent{at: random.IntN(110), mark: random.IntN(3) == 0, what: reviewKinds[random.IntN(len(reviewKinds))]})
			}
			if os.Getenv("REVIEW_AIMED") != "" {
				l.aim()
			}
			hook := func(string) { l.step(0, false) }
			l.onInfo.Store(&hook)
			l.reads.Before(func(read bustest.StoredRead) {
				if read.Kind == bustest.SequenceRead {
					l.step(read.Seq, false)
					return
				}
				l.step(0, read.Kind == bustest.NextRead && read.Subject == bus.KeptFilter() && read.Seq < l.block.From)
			})
			startUntilStopped(t, "the sweep", func(ctx context.Context) <-chan struct{} { return startKeptRoleSweep(ctx, l.cfg) })
			startUntilStopped(t, "the walks", func(ctx context.Context) <-chan struct{} {
				return startKeptRoleWalks(ctx, l.cfg, 250*time.Millisecond, 0)
			})
			left := func() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.events) }
			for until := time.Now().Add(20 * time.Second); left() != 0 && time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			}
			l.onInfo.Store(nil)
			l.reads.Before(nil)
			l.acts.Wait()
			l.countFails.Store(0)
			l.mu.Lock()
			over, held := len(l.events), l.held
			l.held = true
			l.mu.Unlock()
			if !held {
				l.hold(t, blockedFirst)
			}
			quiet := time.Now()
			var state string
			for {
				cursor, handed := l.cursor(t, blockedFirst), l.handed(blockedFirst)
				inside, told := slices.Contains(handed, l.inside), slices.Contains(cursor.Gaps, l.block)
				lines := len(linesIn(l.lane.harness.logs.String(), keptGapLine, map[string]any{"role": blockedFirst, "level": "ERROR"}))
				all := true
				for at := range l.newer {
					key, _ := l.keys.Load(at)
					name, _ := key.(string)
					all = all && name != "" && slices.Contains(handed, name)
				}
				l.mu.Lock()
				state = fmt.Sprintf("seed %d after %s blocked %t healed %t handed %t gap %t lines %d newer %d all %t kept %d left %d: %s", seed, time.Since(quiet).Round(time.Millisecond),
					l.blocked, l.healed, inside, told, lines, len(l.newer), all, cursor.Kept, over, strings.Join(l.log, " "))
				blocked := l.blocked
				l.mu.Unlock()
				if all && inside {
					t.Logf("RANDOM END handed %.1f", time.Since(quiet).Seconds())
					l.slow(quiet, state)
					l.gaveUp()
					return
				}
				if all && blocked && told && lines > 0 {
					t.Logf("RANDOM END told %.1f", time.Since(quiet).Seconds())
					l.slow(quiet, state)
					l.gaveUp()
					return
				}
				if time.Since(quiet) > 200*time.Second {
					t.Errorf("RANDOM LOST: %s", state)
					l.slow(quiet, state)
					l.gaveUp()
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}

var _ = bus.KeptGap{}
