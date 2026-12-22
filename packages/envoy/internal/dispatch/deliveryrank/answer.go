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

// ReadSet records a value keyed by each issue and project of a decision: the sequence read, or
// the rank revision.
type ReadSet struct {
	Issues   map[string]int64 `json:"issues" nullable:"false"`
	Projects map[string]int64 `json:"projects" nullable:"false"`
}

// Answer holds the rank decision or an unread result, never both. First is "" when no key
// waits for a slot.
type Answer struct {
	Project   string
	Bands     []BandEntries
	First     string
	Holders   []Holder
	ReadSet   ReadSet
	Revisions *ReadSet
	Unread    *Unread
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

// RankLink is one stored blocked_by link, from dependent to prerequisite.
type RankLink struct {
	Issue     string `json:"issue"`
	BlockedBy string `json:"blocked_by"`
}

// OrderEntry is one issue of an order across projects.
type OrderEntry struct {
	Issue string `json:"issue"`
	// Inherits is true when the issue's effective rank is another issue's own rank.
	Inherits bool `json:"inherits"`
	// RankSource names the issue whose own rank is the effective rank, where the issue inherits
	// it; it is left out otherwise. LoadAcross reads no issue the caller cannot read, so the
	// caller can read it.
	RankSource string `json:"rank_source,omitempty"`
	// RankChain is a deterministic path of blocked_by links from RankSource to Issue.
	// An issue that keeps its own rank has an empty chain.
	RankChain []RankLink `json:"rank_chain" nullable:"false"`
	// RankInputs names every distinct readable unfinished dependent, including those that
	// do not supply the winning rank, in key byte order. It excludes Issue itself.
	RankInputs []string `json:"rank_inputs" nullable:"false"`
	// DoneBoundary names the distinct readable done issues blocked_by Issue or a RankInput,
	// in key byte order. The dependency walk stops at them until they reopen.
	DoneBoundary []string `json:"done_boundary" nullable:"false"`
}

// Across holds the order of exact keys of any projects or an unread result, never both. Beside an
// order, StackLending is the merge window's stored stack lending to those keys, never nil.
type Across struct {
	Order        []OrderEntry
	StackLending []StackLending
	Unread       *Unread
}

// BuildAcross orders the exact keys of a LoadAcross by CompareRanked, highest first, and explains
// each rank using its source path, all unfinished inputs and the nearest done boundary. It answers
// the stack lending the load read beside the order, an empty one where it read none.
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
