package deliveryrank

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Seed is an issue whose change, or whose link's change, moves an input of a delivery order. Gate says
// that the write closes or reopens it or gives it another parent, by which the issues that wait for it
// are judged. Links says that the write changes its own blockers, by which they are judged only while
// planned blocker delivery is on. Enters says that it stands in its project's order after the write. A
// row of delivery_rank_order_writes holds the seeds of its write, which another release can read.
type Seed struct {
	Issue  string `json:"issue"`
	Gate   bool   `json:"gate,omitempty"`
	Links  bool   `json:"links,omitempty"`
	Enters bool   `json:"enters,omitempty"`
}

// MovedProjects reads the projects whose order a write with these seeds can move. Those are the
// projects of the issues that it can give another place and that stand in an order: each seed, each
// issue that blocks one through any number of links and so takes its rank, and each issue that waits
// for a seed whose Gate or Links says that it is judged again. The blockers that a write adds or
// removes are seeds too, so it finds them whether it reads the links before the write or after it. Of
// an issue's own facts and links, rankInputs reads nothing that this does not follow: a change of the
// one is a change of the other.
func MovedProjects(ctx context.Context, q store.Queryer, seeds []Seed) ([]string, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	issues := make([]string, len(seeds))
	gates, links := make([]bool, len(seeds)), make([]bool, len(seeds))
	var entering []string
	for index, seed := range seeds {
		issues[index], gates[index], links[index] = seed.Issue, seed.Gate, seed.Links
		if seed.Enters {
			entering = append(entering, seed.Issue)
		}
	}
	var moved []string
	err := store.AsOwnerIn(ctx, q, store.OwnerFindsMovedRankOrders, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
		with recursive seeds(key, gate, links) as (
			select * from unnest($1::text[], $2::bool[], $3::bool[])
		), reached(key) as (
			select key from seeds
			union
			select l.target_key from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
		), affected(key) as (
			select key from reached
			union
			select l.issue_key from seeds s join issue_links l on l.target_key = s.key and l.kind = 'blocked_by'
				where s.gate or s.links and issue_planned_blocker_delivery_enabled()
		)
		select coalesce(array_agg(distinct i.project_key order by i.project_key), '{}')
		from affected a cross join lateral (select project_key, key, status from issues where key = a.key offset 0) i
		where i.status <> all($4::text[]) or i.key = any($5::text[])
	`, issues, gates, links, UnorderedStatuses, append([]string{}, entering...)).Scan(&moved)
	})
	if err != nil {
		return nil, fmt.Errorf("read the projects whose delivery-rank order %v can move: %w", issues, err)
	}
	return moved, nil
}
