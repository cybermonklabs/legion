package storesites

import "slices"

// Origin identifies the source expression that creates an obligation.
type Origin struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// Location is a runtime call span that executes an origin.
type Location struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	EndLine int    `json:"end_line"`
}

// Obligation is one typed discovery, before or after ordinal allocation.
type Obligation struct {
	Function string
	Call     string
	Store    string
	Folded   bool
	Ordinal  int
	Verbs    []Verb
	Origin   Origin
	Runtime  []Location
}

// Allocate assigns register ordinals to discoveries in source order.
func Allocate(sites []Obligation) {
	type class struct {
		function, call, store string
		folded                bool
	}
	ordinals := make(map[class]int)
	for i := range sites {
		site := &sites[i]
		key := class{site.Function, site.Call, site.Store, site.Folded}
		site.Ordinal = ordinals[key]
		ordinals[key]++
	}
}

// Match associates each independent obligation with its register rows.
func Match(sites []Obligation, entries []Site) ([][]int, []bool) {
	matches := make([][]int, len(sites))
	matched := make([]bool, len(entries))
	match := func(site Obligation, entry Site) bool {
		return entry.Function == site.Function && entry.Call == site.Call && entry.Ordinal == site.Ordinal && (!site.Folded || entry.Store == site.Store)
	}
	for i, site := range sites {
		if !site.Folded {
			continue
		}
		index := slices.IndexFunc(entries, func(entry Site) bool { return match(site, entry) })
		if index >= 0 {
			matched[index] = true
			matches[i] = []int{index}
		}
	}
	for i, site := range sites {
		if site.Folded {
			continue
		}
		for index, entry := range entries {
			if matched[index] || !match(site, entry) {
				continue
			}
			folded := slices.ContainsFunc(sites, func(known Obligation) bool {
				return known.Folded && known.Function == entry.Function && known.Call == entry.Call && known.Store == entry.Store && known.Ordinal == entry.Ordinal
			})
			if folded {
				continue
			}
			matched[index] = true
			matches[i] = append(matches[i], index)
		}
	}
	return matches, matched
}
