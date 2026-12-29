package api

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
)

func (c *asOfSyntheticCorpus) zzParentsAndLabels(closed map[int]bool) {
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, 7377))
	type member struct {
		issue int
		upTo  float64
	}
	pools, depth, children := map[int][]member{}, make([]int, len(c.issues)), make([]int, len(c.issues))
	for index := range c.issues {
		issue := &c.issues[index]
		pool := pools[issue.project]
		if len(pool) > 0 && random.Float64() < 0.71 {
			at := random.Float64() * pool[len(pool)-1].upTo
			place, _ := slices.BinarySearchFunc(pool, at, func(m member, at float64) int { return cmp.Compare(m.upTo, at) })
			parent := pool[min(place, len(pool)-1)].issue
			if depth[parent] < 4 {
				issue.parent, depth[index] = c.issues[parent].key, depth[parent]+1
				children[parent]++
			}
		}
		if random.Float64() < 0.17 {
			issue.labels = append(issue.labels, "legion")
		}
		if random.Float64() < 0.16 {
			weight, upTo := min(400, math.Pow(1-random.Float64(), -1.05)), 0.0
			if len(pool) > 0 {
				upTo = pool[len(pool)-1].upTo
			}
			pools[issue.project] = append(pool, member{index, upTo + weight})
		}
	}
	large := c.projectOrder[0]
	taken := map[int]bool{}
	for _, wanted := range []int{268, 77, 34, 12, 9, 8, 6, 2, 2, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0} {
		best := -1
		for index := range c.issues {
			if c.issues[index].project != large || closed[index] || taken[index] || index > len(c.issues)/5 {
				continue
			}
			if best < 0 || abs(children[index]-wanted) < abs(children[best]-wanted) {
				best = index
			}
		}
		if best >= 0 {
			taken[best] = true
			c.issues[best].labels = append(c.issues[best].labels, "person-request")
		}
	}
	held := slices.Sorted(slices.Values(children))
	slices.Reverse(held)
	with, parents := 0, 0
	for index := range c.issues {
		if c.issues[index].parent != nil {
			with++
		}
		if children[index] > 0 {
			parents++
		}
	}
	fmt.Printf("ZZCORPUS parents: %d of %d issues have one, %d are one, the most children %v, median %d; the labelled issues %d\n",
		with, len(c.issues), parents, held[:min(10, len(held))], held[parents/2], len(taken))
}

func abs(value int) int { return max(value, -value) }
