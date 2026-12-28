package deliveryrank

import "slices"

type BandEntries struct {
	Band     Band     `json:"band" enum:"all"`
	Returned []string `json:"returned" nullable:"false"`
	Starting []string `json:"starting" nullable:"false"`
}

type Holder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

type ReadSet struct {
	Issues   map[string]int64 `json:"issues" nullable:"false"`
	Projects map[string]int64 `json:"projects" nullable:"false"`
}

type Answer struct {
	Project   string
	Bands     []BandEntries
	First     string
	Holders   []Holder
	ReadSet   ReadSet
	Revisions *ReadSet
	Unread    *Unread
}

func BuildAnswer(project string, returned, starting, holding, waiting []string, loaded Loaded) Answer {
	if loaded.Unread != nil {
		return Answer{Project: project, Unread: loaded.Unread}
	}
	answer := Answer{
		Project: project, Bands: []BandEntries{},
		Holders: make([]Holder, 0, len(holding)),
		ReadSet: loaded.readSet,
	}
	if loaded.revisions.Issues != nil {
		answer.Revisions = &loaded.revisions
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

func (data Loaded) inRankOrder(keys []string) []string {
	ordered := slices.Clone(keys)
	if ordered == nil {
		ordered = []string{}
	}
	slices.SortFunc(ordered, func(a, b string) int { return int(CompareRanked(data.ranked[a], data.ranked[b])) })
	return ordered
}

type RankLink struct {
	Issue     string `json:"issue"`
	BlockedBy string `json:"blocked_by"`
}

type OrderEntry struct {
	Issue        string     `json:"issue"`
	Inherits     bool       `json:"inherits"`
	RankSource   string     `json:"rank_source,omitempty"`
	RankChain    []RankLink `json:"rank_chain" nullable:"false"`
	RankInputs   []string   `json:"rank_inputs" nullable:"false"`
	DoneBoundary []string   `json:"done_boundary" nullable:"false"`
}

type Across struct {
	Order        []OrderEntry
	StackLending []StackLending
	Unread       *Unread
}

func BuildAcross(keys []string, loaded Loaded) Across {
	if loaded.Unread != nil {
		return Across{Unread: loaded.Unread}
	}
	order := make([]OrderEntry, 0, len(keys))
	for _, key := range loaded.inRankOrder(keys) {
		ranked := loaded.ranked[key]
		entry := OrderEntry{
			Issue: key, Inherits: ranked.Inherits(),
			RankChain: []RankLink{}, RankInputs: []string{}, DoneBoundary: []string{},
		}
		if entry.Inherits {
			entry.RankSource = ranked.Effective.Issue
		}
		if loaded.explanation != nil {
			loaded.explanation.describe(&entry)
		}
		order = append(order, entry)
	}
	lending := loaded.stackLending
	if lending == nil {
		lending = []StackLending{}
	}
	return Across{Order: order, StackLending: lending}
}
