package deliveryrank

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
	return sortedKeys(keys, func(a, b string) int { return int(CompareRanked(data.ranked[a], data.ranked[b])) })
}

func (data Loaded) inAdmissionOrder(keys []string) []string {
	return sortedKeys(keys, func(a, b string) int { return int(CompareAdmission(data.admission(a), data.admission(b))) })
}

func sortedKeys(keys []string, compare func(a, b string) int) []string {
	ordered := slices.Clone(keys)
	if ordered == nil {
		ordered = []string{}
	}
	slices.SortFunc(ordered, compare)
	return ordered
}

func (data Loaded) admission(key string) Admission {
	return Admission{Ranked: data.ranked[key], Standing: data.standing[key]}
}

// UnorderedStatuses is the statuses whose issues a project's committed order leaves out: an issue
// that is done, in triage, in the icebox or on the backlog waits for no slot.
var UnorderedStatuses = []string{"done", "triage", "icebox", "backlog"}

// ProjectOrder is a project's committed delivery-rank order: Keys, its issues of no status of
// UnorderedStatuses, in the order CompareAdmission gives them (each rank the highest of its own
// and of each issue of any project it blocks through unfinished blocked_by links, and at one rank
// an eligible active issue before every other issue of that rank, as R48 asks), and Revision, the
// project's delivery-rank revision. Unread says why the order cannot be read, as Load says it, and
// then Keys is nil.
type ProjectOrder struct {
	Revision int64
	Keys     []string
	Unread   *Unread
}

// ReadProjectOrder reads project's ProjectOrder from tx, with every project's issues as the
// inputs of its ranks.
func ReadProjectOrder(ctx context.Context, tx pgx.Tx, project string) (ProjectOrder, error) {
	var keys []string
	var revision int64
	if err := tx.QueryRow(ctx, `
		select array(select key from issues where project_key = $1 and status <> all($2::text[]) order by key),
		       `+store.ProjectRankRevisionOf("$1"), project, UnorderedStatuses).Scan(&keys, &revision); err != nil {
		return ProjectOrder{}, readFailure(ctx, "read the issues of the project's committed delivery-rank order", err)
	}
	data, err := newLoaded().rank(ctx, tx, keys, everyProject, MaxClosure)
	if err != nil {
		return ProjectOrder{}, err
	}
	if data.Unread != nil {
		return ProjectOrder{Revision: revision, Unread: data.Unread}, nil
	}
	return ProjectOrder{Revision: revision, Keys: data.inAdmissionOrder(keys)}, nil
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
