package onesource

import (
	"context"
	"maps"
	"slices"
	"time"
)

const (
	rounds     = 3
	moreRounds = 3

	ofReads = -1
)

// Pass is one measurement of each list and each write alone. Only names the lists of a control, which has no
// writes. Against is what an earlier pass found: an item that is clearly dearer now runs in more rounds, and
// with Either one that is clearly cheaper too. Sets runs each round with a kept set of statistics, and AtStart
// asks for the plans that the statistics of the clone's start would give. Answers is how many short answers the pass that ends overdue ones
// has to find, as many as it found with the build before. Stored is how many short answers have to stand before the pass begins.
type Pass struct {
	Only    []Word `json:"only,omitempty"`
	Against []Item `json:"against,omitempty"`
	Either  bool   `json:"either,omitempty"`
	Answers int64  `json:"answers,omitempty"`
	Stored  int64  `json:"stored,omitempty"`
	Sets    bool   `json:"sets,omitempty"`
	AtStart bool   `json:"at_start,omitempty"`
}

func (p Pass) set(round int) int {
	if !p.Sets {
		return 0
	}
	return round + 1
}

// Round is what one of the rounds over all items found for one of them, with the kept statistics Set where the
// pass has any. A machine that is slow for some minutes touches one round and not every run of an item. The fixed
// calculation right before and right after the turn of the item tells such minutes: the turn waits for their end,
// and a list whose turn ended in them has another one. BesideSlow are the turns that do not count for it, which
// that calculation alone decides. Changed says that somebody read the statistics anew during the round.
type Round struct {
	Set        int        `json:"set,omitempty"`
	Runs       int        `json:"runs"`
	Pages      float64    `json:"pages"`
	Median     float64    `json:"median_ms"`
	Request    float64    `json:"request_ms"`
	Fixed      [2]float64 `json:"fixed_ms"`
	WaitedMs   float64    `json:"waited_ms,omitempty"`
	BesideSlow []Round    `json:"turns_beside_a_slow_machine,omitempty"`
	Changed    bool       `json:"statistics_changed,omitempty"`
}

// Turn is an item that has its turn in each round.
type Turn struct {
	item  Item
	group int
	plans map[string]Plan
	sent  []Sent
	run   func(ctx context.Context, turn *Turn, runs int) (part, error)
	into  *Turn
	parts []part
}

type part struct {
	took, pages, requests []float64
	uses, within          []map[string]Use
	sent                  []map[string]float64
	plans                 map[string]Plan
	set                   int
	fixed                 [2]float64
	waited                time.Duration
	slow                  []part
	changed               bool
}

func (p part) and(more part) part {
	return part{took: slices.Concat(p.took, more.took), pages: slices.Concat(p.pages, more.pages), requests: slices.Concat(p.requests, more.requests), uses: slices.Concat(p.uses, more.uses), within: slices.Concat(p.within, more.within), sent: slices.Concat(p.sent, more.sent)}
}

func shareOf(runs, round int) int {
	each := runs / rounds
	if round < runs%rounds {
		each++
	}
	return each
}

// Measure runs every item in each of three rounds. Then each item that the pass names against an earlier one
// runs in three more, once, and all of its runs count. For more rounds of a write, anew gets every write of its
// group ready on another issue of the same size, since a write reads what the writes before it left.
func (b *Bench) Measure(ctx context.Context, turns []*Turn, pass Pass, anew func(ctx context.Context, group int) ([]*Turn, error)) (items []Item, err error) {
	err = SameIndexes(ctx, b.DB, func() (err error) { items, err = b.measure(ctx, turns, pass, anew); return err })
	return items, err
}

func (b *Bench) measure(ctx context.Context, turns []*Turn, pass Pass, anew func(ctx context.Context, group int) ([]*Turn, error)) ([]Item, error) {
	left := b.Machine.within()
	for i := range rounds {
		if err := b.round(ctx, turns, shareOf(b.Runs, i), pass.set(i), &left); err != nil {
			return nil, err
		}
	}
	items, err := b.items(ctx, turns)
	if err != nil {
		return nil, err
	}
	if pass.AtStart {
		for _, turn := range turns {
			if turn.item.Otherwise, err = b.otherwise(ctx, turn.sent); err != nil {
				return nil, err
			}
		}
		if items, err = b.items(ctx, turns); err != nil {
			return nil, err
		}
	}
	more, err := pass.more(ctx, turns, items, anew)
	if err != nil || len(more) == 0 {
		return items, err
	}
	for i := range moreRounds {
		if err := b.round(ctx, more, shareOf(b.Runs, i), pass.set(i), &left); err != nil {
			return nil, err
		}
	}
	return b.items(ctx, turns)
}

func (p Pass) more(ctx context.Context, turns []*Turn, items []Item, anew func(context.Context, int) ([]*Turn, error)) (more []*Turn, err error) {
	var groups []int
	for i, item := range items {
		if !p.names(item) {
			continue
		}
		if turns[i].group == ofReads {
			more = append(more, turns[i])
		} else if !slices.Contains(groups, turns[i].group) {
			groups = append(groups, turns[i].group)
		}
	}
	for _, group := range groups {
		again, err := anew(ctx, group)
		if err != nil {
			return nil, err
		}
		for _, turn := range again {
			turn.into = turns[slices.IndexFunc(turns, func(one *Turn) bool { return one.group == group && one.item.Subject == turn.item.Subject })]
			turn.into.item.Stands = slices.Concat(turn.into.item.Stands, turn.item.Stands)
			for id, plan := range turn.plans {
				turn.into.plans[id] = plan
			}
		}
		more = append(more, again...)
	}
	return more, nil
}

func (p Pass) names(item Item) bool {
	for _, was := range p.Against {
		if was.Subject == item.Subject && was.Item == item.Item {
			found := Compare([]Item{was}, []Item{item})
			if p.Either {
				found = found.and(Compare([]Item{item}, []Item{was}))
			}
			return len(found.Losses)+len(found.Longer) > 0
		}
	}
	return false
}

func (b *Bench) round(ctx context.Context, turns []*Turn, runs, set int, left *time.Duration) error {
	if runs == 0 {
		return nil
	}
	if set > 0 {
		if err := Bring(ctx, b.DB, set); err != nil {
			return err
		}
	}
	if err := b.calm(ctx); err != nil {
		return Fail("waiting for the server before a round", err)
	}
	var ran []*Turn
	for _, turn := range turns {
		var plans map[string]Plan
		if set > 0 && turn.item.Write {
			var err error
			if plans, err = b.plansNow(ctx, turn); err != nil {
				return Fail(Word(turn.item.Subject), err)
			}
		}
		one, err := b.turn(ctx, turn, runs, left)
		if err != nil {
			return Fail(Word(turn.item.Subject), err)
		}
		if plans != nil {
			one.plans = plans
		}
		if turn.into != nil {
			turn = turn.into
		}
		one.set = set
		turn.parts, ran = append(turn.parts, one), append(ran, turn)
	}
	if set == 0 {
		return nil
	}
	others, err := otherThan(ctx, b.DB, set)
	if err != nil || len(others) == 0 {
		return err
	}
	for _, turn := range ran {
		turn.parts[len(turn.parts)-1].changed = true
	}
	return nil
}

func (b *Bench) plansNow(ctx context.Context, turn *Turn) (map[string]Plan, error) {
	plans := maps.Clone(turn.plans)
	if len(turn.sent) == 0 {
		return plans, nil
	}
	replay, err := b.Tap.Replay(ctx, turn.sent)
	if err != nil {
		return nil, err
	}
	defer replay.Close(ctx)
	explained, err := replay.Run(ctx, false)
	if err != nil {
		return nil, Fail("the plans with these statistics", err)
	}
	for _, one := range explained {
		id := IDOf(one.Plan)
		if known, counts := plans[id]; counts && known.Shape() != one.Plan.Shape() {
			plans[id] = one.Plan
		}
	}
	return plans, nil
}

func (b *Bench) turn(ctx context.Context, turn *Turn, runs int, left *time.Duration) (part, error) {
	var slow []part
	var waited time.Duration
	for {
		had := *left
		before, err := b.Machine.rested(ctx, left)
		if err != nil {
			return part{}, err
		}
		waited += had - *left
		one, err := turn.run(ctx, turn, runs)
		if err != nil {
			return part{}, err
		}
		one.fixed = [2]float64{before, b.Machine.now(ctx)}
		if turn.group == ofReads && len(slow) < turnsAgain && b.Machine.slow(one.fixed[1]) {
			slow = append(slow, one)
			continue
		}
		one.slow, one.waited = slow, waited
		return one, nil
	}
}

func (b *Bench) items(ctx context.Context, turns []*Turn) ([]Item, error) {
	var texts map[string]string
	var outlines map[string]Word
	if slices.ContainsFunc(turns, func(turn *Turn) bool { return turn.item.Write }) {
		var err error
		if texts, err = textsOf(ctx, b.DB); err != nil {
			return nil, err
		}
		if outlines, err = outlinesWithin(ctx, b.DB); err != nil {
			return nil, err
		}
	}
	items := make([]Item, len(turns))
	for i, turn := range turns {
		item, all := turn.item, part{}
		for n, one := range turn.parts {
			all = all.and(one)
			_, round := b.found(turn.plans, texts, one)
			item.Rounds = append(item.Rounds, round)
			if n >= min(rounds, b.Runs) {
				item.More += round.Runs
			}
		}
		for _, one := range turn.parts {
			if _, known := item.Sets[one.set]; one.set > 0 && !known {
				if item.Sets == nil {
					item.Sets = map[int]Item{}
				}
				item.Sets[one.set] = b.withSet(turn, texts, one.set)
			}
		}
		taken, whole := b.found(turn.plans, texts, all)
		item.Runs, item.Pages, item.Median, item.Request, item.Takes = whole.Runs, whole.Pages, whole.Median, whole.Request, taken
		if item.Write {
			item.Plans = turn.plans
			for _, one := range append(slices.Collect(maps.Values(item.Sets)), item) {
				if one.Takes == nil {
					continue
				}
				for id, inner := range one.Takes.Within {
					one.Takes.Within[id] = Inner{inner.Pages, outlines[id]}
				}
			}
		}
		items[i] = item
	}
	return items, nil
}

func (b *Bench) withSet(turn *Turn, texts map[string]string, set int) Item {
	all, plans := part{}, turn.plans
	for _, one := range turn.parts {
		if one.set == set {
			if all = all.and(one); one.plans != nil {
				plans = one.plans
			}
		}
	}
	taken, found := b.found(turn.plans, texts, all)
	return Item{Subject: turn.item.Subject, Item: turn.item.Item, Runs: found.Runs, Pages: found.Pages, Median: found.Median, Takes: taken, Plans: plans}
}

func (b *Bench) found(plans map[string]Plan, texts map[string]string, one part) (*Taken, Round) {
	round := Round{Runs: len(one.requests), Pages: Median(one.pages), Median: Median(one.took), Request: Median(one.requests), Fixed: one.fixed, Set: one.set, WaitedMs: milliseconds(one.waited), Changed: one.changed}
	for _, slow := range one.slow {
		_, turn := b.found(plans, texts, slow)
		round.BesideSlow = append(round.BesideSlow, turn)
	}
	if one.uses == nil {
		return nil, round
	}
	taken := b.taken(plans, texts, one)
	taken.RequestMs, round.Pages, round.Median = round.Request, taken.pages(), taken.work()
	return &taken, round
}

// Lists gives each item of a list its turn: its statements alone, and the whole request beside them.
func (b *Bench) Lists(asked []Asked, seen map[string]Seen) []*Turn {
	turns := make([]*Turn, len(asked))
	for i, one := range asked {
		turns[i] = &Turn{
			item: Item{Subject: string(one.List.Name), Item: one.Target.name(), Largest: one.Target.Largest, Limit: readLimits.P95}, group: ofReads, sent: seen[one.key()].Sent,
			run: func(ctx context.Context, turn *Turn, runs int) (part, error) {
				var requests []float64
				for i := range warmRuns + runs {
					rows, took, err := b.ask(ctx, one)
					if err != nil {
						return part{}, err
					}
					if i < warmRuns {
						continue
					}
					requests, turn.item.Rows = append(requests, milliseconds(took)), rows
				}
				if one.List.Tell != nil && turn.item.ToldAt == nil {
					asked := time.Now()
					answer, err := b.Client.Do(ctx, one.List.Request(one.Target, b.Times))
					if err != nil {
						return part{}, err
					}
					if err := one.List.Tell(answer.Body, &turn.item); err != nil {
						return part{}, err
					}
					turn.item.ToldAt = &asked
				}
				got, err := b.replayed(ctx, &turn.item, seen[one.key()].Sent, runs)
				got.requests = requests
				return got, err
			},
		}
	}
	return turns
}

// Writes gets each write ready for one issue and gives it its turn, as Takes measures it. Each is timed by its
// statements, those of a trigger that waits for the end of its transaction among them. The whole request, up to
// its answer, stands beside that.
func (b *Bench) Writes(ctx context.Context, shop *Shop, writes []Write, at Item, group int) ([]*Turn, error) {
	var turns []*Turn
	for _, write := range writes {
		shop := shop.Newcomer()
		sent, explained, left, err := b.look(ctx, shop, write)
		if err != nil {
			return nil, err
		}
		item, ready, send := at, readies(left), b.sends(shop, left)
		item.Subject, item.Write, item.Limit = string(write.Name), true, writeLimits.P95
		turns = append(turns, &Turn{item: item, group: group, sent: sent, plans: byID(explained), run: func(ctx context.Context, _ *Turn, runs int) (part, error) {
			return b.counts(ctx, runs, ready, send)
		}})
	}
	return turns, nil
}

func (b *Bench) sends(shop *Shop, calls []Call) func(context.Context) error {
	return func(ctx context.Context) error {
		answer, err := b.Client.Do(ctx, calls[0])
		if err == nil {
			shop.Made(calls[0], answer)
			calls = calls[1:]
		}
		return err
	}
}

func readies(calls []Call) func(context.Context) (bool, error) {
	return func(ctx context.Context) (made bool, err error) {
		one := calls[0]
		if calls[0], err = one.now(ctx); err == nil {
			calls = calls[1:]
		}
		return one.Ready != nil, err
	}
}

func (b *Bench) counts(ctx context.Context, runs int, ready func(context.Context) (bool, error), do func(context.Context) error) (part, error) {
	before, err := everyCount(ctx, b.DB)
	if err != nil {
		return part{}, err
	}
	within, err := countedAt(ctx, b.DB, false)
	if err != nil {
		return part{}, err
	}
	var got part
	for range runs {
		if ready != nil {
			made, err := ready(ctx)
			if err != nil {
				return part{}, err
			}
			if made {
				if err := b.calm(ctx); err != nil {
					return part{}, err
				}
				if before, err = everyCount(ctx, b.DB); err != nil {
					return part{}, err
				}
				if within, err = countedAt(ctx, b.DB, false); err != nil {
					return part{}, err
				}
			}
		}
		var now map[entry]counter
		sent := b.Tap.During(func() {
			began := time.Now()
			if err = do(ctx); err != nil {
				return
			}
			got.requests = append(got.requests, milliseconds(time.Since(began)))
			now, err = everyCount(ctx, b.DB)
		})
		if err != nil {
			return part{}, err
		}
		uses, _ := gained(before, now)
		got.uses, got.sent, before = append(got.uses, uses), append(got.sent, timesSent(sent)), now
		if now, err = countedAt(ctx, b.DB, false); err != nil {
			return part{}, err
		}
		uses, _ = gained(within, now)
		got.within, within = append(got.within, uses), now
	}
	return got, nil
}
