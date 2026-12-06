package deliveryrank

import "slices"

// BandEntries gives the two ordered parts of a non-empty band.
type BandEntries struct {
	Band     Band     `json:"band" enum:"all"`
	Returned []string `json:"returned" nullable:"false"`
	Starting []string `json:"starting" nullable:"false"`
}

// Holder says whether the first waiting key ranks above an issue holding a slot.
type Holder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

// ReadSet records the sequences read for visible issues and projects.
type ReadSet struct {
	Issues   map[string]int64 `json:"issues" nullable:"false"`
	Projects map[string]int64 `json:"projects" nullable:"false"`
}

// Answer holds the rank decision or an unread result, never both. First is "" when no key
// waits for a slot.
type Answer struct {
	Project      string
	Setting      Setting
	Bands        []BandEntries
	First        string
	Holders      []Holder
	ReadSet      ReadSet
	HiddenInputs bool
	Unread       *Unread
}

// BuildAnswer assembles the parts for the exact project and key lists of a load. The line is one
// band, All, when it holds a key: its returned keys in the order sent, then its starting keys in
// rank order (CompareRanked). waiting is the keys of returned and starting that wait for a slot.
// First is the first of them in the line, and a holder is below it only when First ranks above
// the holder. The answer grows with the request: one entry per key.
func BuildAnswer(project string, returned, starting, holding, waiting []string, loaded Loaded) Answer {
	if loaded.Unread != nil {
		return Answer{Project: project, Unread: loaded.Unread}
	}
	answer := Answer{
		Project: project, Setting: BoardRankAlone, Bands: []BandEntries{},
		Holders: make([]Holder, 0, len(holding)),
		ReadSet: loaded.readSet, HiddenInputs: loaded.hiddenInputs,
	}
	if len(returned)+len(starting) != 0 {
		if returned == nil {
			returned = []string{}
		}
		answer.Bands = append(answer.Bands, BandEntries{Band: All, Returned: returned, Starting: loaded.inRankOrder(starting)})
	}
	answer.First = firstWaiting(answer.Bands, waiting)
	for _, key := range holding {
		below := answer.First != "" && CompareRanked(loaded.ranked[answer.First], loaded.ranked[key]) == Higher
		answer.Holders = append(answer.Holders, Holder{Issue: key, BelowFirst: below})
	}
	return answer
}

// firstWaiting is the first key of waiting in the line: band by band, each band's returned keys
// and then its starting keys.
func firstWaiting(bands []BandEntries, waiting []string) string {
	if len(waiting) == 0 {
		return ""
	}
	waits := make(map[string]struct{}, len(waiting))
	for _, key := range waiting {
		waits[key] = struct{}{}
	}
	for _, band := range bands {
		for _, part := range [2][]string{band.Returned, band.Starting} {
			for _, key := range part {
				if _, found := waits[key]; found {
					return key
				}
			}
		}
	}
	return ""
}

// inRankOrder is keys, each a key the load ranked, highest first by CompareRanked.
func (data Loaded) inRankOrder(keys []string) []string {
	ordered := slices.Clone(keys)
	if ordered == nil {
		ordered = []string{}
	}
	slices.SortFunc(ordered, func(a, b string) int { return int(CompareRanked(data.ranked[a], data.ranked[b])) })
	return ordered
}

// OrderEntry is one issue of an order across projects.
type OrderEntry struct {
	Issue string `json:"issue"`
	// Inherits is true when the issue's effective rank is another issue's own rank.
	Inherits bool `json:"inherits"`
	// RankSource names the issue whose own rank is the effective rank, where the issue inherits
	// it and the caller can read that issue; it is left out otherwise.
	RankSource string `json:"rank_source,omitempty"`
}

// Across holds the order of exact keys of any projects or an unread result, never both.
type Across struct {
	Order        []OrderEntry
	HiddenInputs bool
	Unread       *Unread
}

// BuildAcross orders the exact keys of a LoadAcross by CompareRanked, highest first. It names a
// rank's source only where the caller can read it: an issue of a project the load's visibility
// rule does not cover is no key of the answer.
func BuildAcross(keys []string, loaded Loaded) Across {
	if loaded.Unread != nil {
		return Across{Unread: loaded.Unread}
	}
	order := make([]OrderEntry, 0, len(keys))
	for _, key := range loaded.inRankOrder(keys) {
		ranked := loaded.ranked[key]
		entry := OrderEntry{Issue: key, Inherits: ranked.Inherits()}
		if _, visible := loaded.readSet.Issues[ranked.Effective.Issue]; entry.Inherits && visible {
			entry.RankSource = ranked.Effective.Issue
		}
		order = append(order, entry)
	}
	return Across{Order: order, HiddenInputs: loaded.hiddenInputs}
}
