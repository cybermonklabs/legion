package main

import (
	"cmp"
	"math"
	"slices"
)

type mixDocChoice struct {
	owners  []string
	holds   [][]int
	slugs   []string
	holders [][]int
	named   []bool
	room    []float64
	seated  []bool
	places  []float64
	sits    []int
	taken   int
	loose   float64
	mean    float64
	unnamed []int
}

func chooseMixDocs(ownerSpread, slugSpread mixKeySpread, owners []string, docs map[string][]mixDoc) (population, available mixSources) {
	c := newMixDocChoice(owners, docs)
	population = mixSources{list: owners, stand: map[string]string{}}
	available = mixSources{stand: map[string]string{}}

	at := make(map[string]int, len(owners))
	for i, owner := range owners {
		at[owner] = i
	}
	var away []mixKeyWeight
	rest := eachMixDocTop(ownerSpread, func(key string, w float64) {
		if i, held := at[key]; held {
			c.room[i] += w
			c.named[i] = true
			return
		}
		away = append(away, mixKeyWeight{Key: key, Weight: w})
	})
	free := 0
	for i, named := range c.named {
		if named {
			continue
		}
		free++
		for _, j := range c.holds[i] {
			c.unnamed[j]++
		}
	}
	keysAt := make([][]string, min(len(away), free))
	tailFrom, tailPlaces := len(keysAt), min(spreadRest(ownerSpread), free-len(keysAt))
	if tailPlaces == 0 {
		tailFrom, tailPlaces = 0, min(spreadRest(ownerSpread), free)
	}
	c.places = make([]float64, max(len(keysAt), tailFrom+tailPlaces))
	if free > 0 {
		for k, kw := range away[:min(len(away), free)] {
			keysAt[k%free] = append(keysAt[k%free], kw.Key)
			c.places[k%free] += kw.Weight
		}
	}
	for k := range tailPlaces {
		c.places[tailFrom+k] += rest / float64(tailPlaces)
	}
	for _, w := range c.places {
		c.loose += w
	}
	c.mean = c.loose / max(1, float64(len(c.places)))
	c.sits = slices.Repeat([]int{-1}, len(c.places))

	bySlug := make(map[string]int, len(c.slugs))
	left := make([]bool, len(c.slugs))
	for j, slug := range c.slugs {
		bySlug[slug] = j
		left[j] = true
		available.list = append(available.list, slug)
	}
	type share struct {
		slug   int
		weight float64
	}
	var top []share
	var missing []mixKeyWeight
	rest = eachMixDocTop(slugSpread, func(key string, w float64) {
		j, held := bySlug[key]
		if !held {
			missing = append(missing, mixKeyWeight{Key: key, Weight: w})
			return
		}
		left[j] = false
		top = append(top, share{j, w})
		c.reserve(j, w)
	})
	for _, m := range missing {
		j := c.best(left, m.Weight, false)
		if j < 0 {
			break
		}
		left[j] = false
		available.stand[m.Key] = c.slugs[j]
		top = append(top, share{j, m.Weight})
		c.reserve(j, m.Weight)
	}
	var tail []share
	remaining := 0
	for _, l := range left {
		if l {
			remaining++
		}
	}
	if n := min(spreadRest(slugSpread), remaining); n > 0 {
		for range n {
			w := rest / float64(n)
			j := c.best(left, w, true)
			left[j] = false
			tail = append(tail, share{j, w})
			available.tail = append(available.tail, c.slugs[j])
			c.loose = max(0, c.loose-c.seat(j, c.serve(j, w)))
		}
	}

	c.reset(ownerSpread, at)
	for _, s := range tail {
		c.serve(s.slug, s.weight)
	}
	slices.SortStableFunc(top, func(a, b share) int { return cmp.Compare(len(c.holders[a.slug]), len(c.holders[b.slug])) })
	for _, s := range top {
		c.seat(s.slug, c.serve(s.slug, s.weight))
	}
	for i := range owners {
		if c.taken == len(c.places) {
			break
		}
		if !c.named[i] && !c.seated[i] {
			c.take(i, 0)
		}
	}
	for k, i := range c.sits {
		if i < 0 {
			continue
		}
		if k < len(keysAt) {
			for _, key := range keysAt[k] {
				population.stand[key] = owners[i]
			}
		}
		if k >= tailFrom && k < tailFrom+tailPlaces {
			population.tail = append(population.tail, owners[i])
		}
	}
	return population, available
}

func newMixDocChoice(owners []string, docs map[string][]mixDoc) *mixDocChoice {
	counts := map[string]int{}
	for _, owner := range owners {
		for _, doc := range docs[owner] {
			counts[doc.slug]++
		}
	}
	slugs := sortedKeys(counts)
	slices.SortStableFunc(slugs, func(a, b string) int { return cmp.Compare(counts[b], counts[a]) })
	at := make(map[string]int, len(slugs))
	for j, slug := range slugs {
		at[slug] = j
	}
	c := &mixDocChoice{owners: owners, slugs: slugs, holds: make([][]int, len(owners)), holders: make([][]int, len(slugs)),
		named: make([]bool, len(owners)), room: make([]float64, len(owners)), seated: make([]bool, len(owners)), unnamed: make([]int, len(slugs))}
	for i, owner := range owners {
		for _, doc := range docs[owner] {
			j := at[doc.slug]
			c.holds[i] = append(c.holds[i], j)
			c.holders[j] = append(c.holders[j], i)
		}
	}
	return c
}

func eachMixDocTop(spread mixKeySpread, take func(key string, w float64)) (rest float64) {
	cum := 0.0
	for _, kw := range spread.Top {
		from := min(cum, 1)
		cum += kw.Weight
		if w := min(cum, 1) - from; w > 0 {
			take(kw.Key, w)
		}
	}
	return 1 - min(cum, 1)
}

func (c *mixDocChoice) unseated(j int) float64 { return c.mean * float64(c.unnamed[j]) }

func (c *mixDocChoice) capacity(j int) float64 {
	room := 0.0
	for _, i := range c.holders[j] {
		room += c.room[i]
	}
	return room + min(c.loose, c.unseated(j))
}

func (c *mixDocChoice) best(left []bool, w float64, roomiest bool) int {
	best, met, most := -1, 0.0, 0.0
	for j, l := range left {
		if !l {
			continue
		}
		capacity := c.capacity(j)
		m, room := math.Round(min(w, capacity)*1e9), 0.0
		if roomiest {
			room = math.Round(capacity * 1e9)
		}
		if best < 0 || m > met || m == met && room > most {
			best, met, most = j, m, room
		}
	}
	return best
}

func (c *mixDocChoice) reserve(j int, w float64) {
	g := min(w, c.loose, c.unseated(j))
	c.loose -= g
	c.serve(j, w-g)
}

func (c *mixDocChoice) serve(j int, w float64) float64 {
	holders := slices.Clone(c.holders[j])
	slices.SortStableFunc(holders, func(a, b int) int { return cmp.Compare(c.room[b], c.room[a]) })
	for _, i := range holders {
		if w <= mixDocRoundoff || c.room[i] <= 0 {
			break
		}
		g := min(w, c.room[i])
		c.room[i] -= g
		w -= g
	}
	return w
}

func (c *mixDocChoice) seat(j int, w float64) (seated float64) {
	for _, i := range c.holders[j] {
		if w <= mixDocRoundoff || c.taken == len(c.places) {
			return seated
		}
		if c.named[i] || c.seated[i] {
			continue
		}
		place := c.take(i, w)
		seated += place
		g := min(w, place)
		c.room[i] = place - g
		w -= g
	}
	return seated
}

func (c *mixDocChoice) take(i int, w float64) float64 {
	at := -1
	for k, place := range c.places {
		if c.sits[k] >= 0 {
			continue
		}
		if at < 0 || closerMixDocPlace(place, c.places[at], w-mixDocRoundoff) {
			at = k
		}
	}
	c.sits[at] = i
	c.taken++
	c.seated[i] = true
	for _, j := range c.holds[i] {
		c.unnamed[j]--
	}
	return c.places[at]
}

func closerMixDocPlace(place, best, w float64) bool {
	if place >= w && best >= w {
		return place < best
	}
	return place > best
}

func (c *mixDocChoice) reset(ownerSpread mixKeySpread, at map[string]int) {
	clear(c.room)
	eachMixDocTop(ownerSpread, func(key string, w float64) {
		if i, held := at[key]; held {
			c.room[i] += w
		}
	})
	for k, i := range c.sits {
		if i >= 0 {
			c.room[i] = c.places[k]
		}
	}
}
