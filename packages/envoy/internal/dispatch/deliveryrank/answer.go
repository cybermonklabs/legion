package deliveryrank

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Answer struct {
	Project   string
	Bands     []issues.RankBand
	First     string
	Holders   []issues.RankHolder
	ReadSet   issues.RankReadSet
	Revisions *issues.RankReadSet
	Unread    *issues.RankUnread
}

func BuildAnswer(project string, returned, starting, holding, waiting []string, loaded Loaded) Answer {
	if loaded.Unread != nil {
		return Answer{Project: project, Unread: loaded.Unread}
	}
	answer := Answer{
		Project: project, Bands: []issues.RankBand{},
		Holders: make([]issues.RankHolder, 0, len(holding)),
		ReadSet: loaded.readSet,
	}
	if loaded.revisions.Issues != nil {
		answer.Revisions = &loaded.revisions
	}
	if len(returned)+len(starting) != 0 {
		if returned == nil {
			returned = []string{}
		}
		answer.Bands = append(answer.Bands, issues.RankBand{Band: All, Returned: returned, Starting: loaded.inRankOrder(starting)})
	}
	answer.First = firstWaiting(answer.Bands, waiting)
	for _, key := range holding {
		below := answer.First != "" && CompareRanked(loaded.ranked[answer.First], loaded.ranked[key]) == Higher
		answer.Holders = append(answer.Holders, issues.RankHolder{Issue: key, BelowFirst: below})
	}
	return answer
}

func firstWaiting(bands []issues.RankBand, waiting []string) string {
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
	slices.SortFunc(ordered, func(a, b string) int {
		return int(CompareAdmission(data.admission(a), data.admission(b)))
	})
	return ordered
}

// SortKey is the Admission.SortKey of key, which is one of the issues that data was loaded for.
func (data Loaded) SortKey(key string) string { return data.admission(key).SortKey() }

func (data Loaded) admission(key string) Admission {
	return Admission{Ranked: data.ranked[key], Standing: data.standing[key]}
}

// UnorderedStatuses is the statuses whose issues a project's committed order leaves out: an issue
// that is done, in triage, in the icebox or on the backlog waits for no slot.
var UnorderedStatuses = []string{"done", "triage", "icebox", "backlog"}

type orderGroup int

const (
	orderUnfinished orderGroup = iota
	orderActive
	orderTodo
	orderDone
)

func orderGroupOf(status string) orderGroup {
	switch {
	case status == "done":
		return orderDone
	case status == "todo":
		return orderTodo
	case !InOrder(status):
		return orderUnfinished
	}
	return orderActive
}

// InOrder reports whether an issue of this status stands in its project's committed order.
func InOrder(status string) bool { return !slices.Contains(UnorderedStatuses, status) }

// StatusMoves reports whether an issue that goes from one status to another can move a project's
// committed order. rankInputs reads a status only as one of four groups: done, the other
// UnorderedStatuses, todo, and every other status.
func StatusMoves(from, to string) bool { return orderGroupOf(from) != orderGroupOf(to) }

// ProjectOrder is a project's committed delivery-rank order: Keys, its issues of no status of
// UnorderedStatuses, in the order CompareAdmission gives them (each rank the highest of its own
// and of each issue of any project it blocks through unfinished blocked_by links, and at one rank
// an eligible active issue before one in todo, as R48 asks), and Revision, the project's
// delivery-rank revision. Unread says why the order cannot be read, as Load says it, and then Keys
// is nil.
type ProjectOrder struct {
	Revision int64
	Keys     []string
	Unread   *issues.RankUnread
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
	return ProjectOrder{Revision: revision, Keys: data.inRankOrder(keys)}, nil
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
	Unread       *issues.RankUnread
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
