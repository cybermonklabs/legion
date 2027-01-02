package main

import (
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
	"github.com/sjawhar/envoy/internal/testwait"
)

type reviewEvent struct {
	at    int
	mark  bool
	what  string
	front bool
}

type reviewOrders struct {
	*reviewGap
	t       *testing.T
	mu      sync.Mutex
	random  *rand.Rand
	events  []reviewEvent
	seen    int
	mark    uint64
	blocked bool
	held    bool
	healed  bool
	newer   []string
	cut     func()
	log     []string
	keys    sync.Map
}

var reviewKinds = []string{"former closes", "former closes", "former ends the count", "former notes", "opens", "a drain sees it open", "blocked again",
	"newer", "newer", "held", "drain", "drain", "given up", "count fails", "count fails"}

// step is one question of the listener to the hub: the events that are due come before its answer.
func (o *reviewOrders) step(seq uint64) {
	o.mu.Lock()
	o.seen++
	var due []string
	o.events = slices.DeleteFunc(o.events, func(e reviewEvent) bool {
		is := e.mark && o.seen >= e.at && seq != 0 && seq == o.mark || !e.mark && o.seen >= e.at
		if is {
			due = append(due, e.what)
		}
		return is
	})
	for _, what := range due {
		o.happens(what)
	}
	o.mu.Unlock()
}

func (o *reviewOrders) happens(what string) {
	walks := &o.cfg.roleKeepDrains.walks
	leads := walks.view(keptLane{role: blockedFirst}, 0).led.leader
	former := leads
	former.Since = former.Since.Add(time.Minute)
	switch what {
	case "former closes":
		if leads.Name == "" {
			return
		}
		walks.closed(bus.KeptCount{Leader: former}, 0)
	case "former ends the count":
		if leads.Name == "" || len(walks.view(keptLane{role: blockedFirst}, 0).led.stretches) == 0 {
			return
		}
		walks.forgetFormer(leads)
	case "former notes":
		if leads.Name == "" || !o.blocked {
			return
		}
		walks.noteUnread(former, o.block)
	case "opens":
		o.reads.Heal()
		o.blocked, o.healed = false, true
	case "a drain sees it open":
		if leads.Name == "" {
			return
		}
		o.reads.Heal()
		o.blocked, o.healed = false, true
		walks.forgetUnread(leads)
	case "blocked again":
		if o.blocked {
			return
		}
		o.reads.Block(o.block)
		o.blocked = true
	case "newer":
		if len(o.newer) == 2 {
			return
		}
		o.newer = append(o.newer, o.keep(o.t, blockedFirst, fmt.Sprintf("newer-%d", len(o.newer))))
	case "held":
		if o.held {
			return
		}
		o.held = true
		o.hold(o.t, blockedFirst)
	case "drain":
		if !o.held {
			return
		}
		go startHandover(o.cfg, blockedFirst, runKeptRoleDrain)
	case "given up":
		if o.cut == nil {
			return
		}
		o.cut()
	case "count fails":
		o.countFails.Store(1 + int32(o.random.IntN(2)))
	}
	o.log = append(o.log, fmt.Sprintf("%d:%s", o.seen, what))
}

func (o *reviewOrders) turn(quiet bool) {
	ctx, cut := context.WithCancel(testwait.Context(o.t))
	defer cut()
	o.mu.Lock()
	o.mark, o.cut = o.term.sweep.mark.Sequence, cut
	if quiet {
		o.cut = nil
	}
	o.log = append(o.log, fmt.Sprintf("%d:[pass %d from %d]", o.seen, len(o.began), o.term.sweep.from))
	o.mu.Unlock()
	walkForClaims(ctx, o.cfg)
	o.pass(o.t, ctx)
	if countUnreadKept(testwait.Context(o.t), o.cfg) {
		o.cfg.roleKeepDrains.walks.sweepAgain()
	}
	o.mu.Lock()
	o.cut = nil
	o.mu.Unlock()
}

func TestReviewRandomOrdersLoseNoMessageInSilence(t *testing.T) {
	first, _ := strconv.Atoi(os.Getenv("REVIEW_FIRST"))
	seeds, _ := strconv.Atoi(os.Getenv("REVIEW_SEEDS"))
	if seeds == 0 {
		t.Skip("REVIEW_SEEDS says how many")
	}
	for _, seed := range reviewSeeds(first, seeds) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(uint64(seed), 9913))
			o := &reviewOrders{reviewGap: newReviewGap(t), t: t, random: random, blocked: true}
			for range 2 + random.IntN(6) {
				o.events = append(o.events, reviewEvent{at: random.IntN(110), mark: random.IntN(3) == 0, what: reviewKinds[random.IntN(len(reviewKinds))]})
			}
			hook := func(string) { o.step(0) }
			o.onInfo.Store(&hook)
			o.reads.Before(func(read bustest.StoredRead) {
				if read.Kind == bustest.SequenceRead {
					o.step(read.Seq)
					return
				}
				o.step(0)
			})
			for range 3 + random.IntN(3) {
				o.turn(false)
			}
			o.onInfo.Store(nil)
			o.reads.Before(nil)
			o.countFails.Store(0)
			o.mu.Lock()
			if !o.held {
				o.held = true
				o.hold(t, blockedFirst)
			}
			o.mu.Unlock()
			pause, _ := time.ParseDuration(os.Getenv("REVIEW_PAUSE"))
			for range 7 {
				time.Sleep(pause)
				o.turn(true)
			}
			for until := time.Now().Add(40 * time.Second); !o.cfg.roleKeepDrains.idle(blockedFirst) && time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
				o.turn(true)
			}
			for range 2 {
				o.turn(true)
			}
			cursor, handed := o.cursor(t, blockedFirst), o.handed(blockedFirst)
			inside := slices.Contains(handed, o.inside)
			told := slices.Contains(cursor.Gaps, o.block)
			lines := len(linesIn(o.lane.harness.logs.String(), keptGapLine, map[string]any{"role": blockedFirst, "level": "ERROR"}))
			state := fmt.Sprintf("seed %d blocked %t healed %t handed %t gap %t lines %d newer %d kept %d: %s", seed, o.blocked, o.healed, inside, told, lines, len(o.newer), cursor.Kept, strings.Join(o.log, " "))
			for _, newer := range o.newer {
				if !slices.Contains(handed, newer) {
					t.Errorf("RANDOM newer %s is not handed over: %s", newer, state)
				}
			}
			switch {
			case inside:
				t.Logf("RANDOM END handed")
			case o.blocked && told && lines > 0:
				t.Logf("RANDOM END told")
			default:
				t.Errorf("RANDOM LOST: %s", state)
			}
		})
	}
}
