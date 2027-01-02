package deliveryrank

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Seed is an issue whose change, or whose link's change, can give issues another place in a delivery
// order. Gate says that the write closes or reopens it or gives it another parent, by which the issues
// that wait for it are judged. Links says that the write changes its own blockers, by which they are
// judged only while planned blocker delivery is on. Enters says that it stands in its project's order
// after the write, and Moves that the write changes an input of an order.
type Seed struct {
	Issue  string
	Gate   bool
	Links  bool
	Enters bool
	Moves  bool
}

// Projects are the projects of the issues that a write can give another place: All of them, and
// Moved, those whose order the write can move.
type Projects struct {
	All   []string
	Moved []string
}

// AffectedProjects reads the projects of the issues that a write with these seeds can give another
// place: each seed, each issue that blocks one through any number of links and so takes its rank, and
// each issue that waits for a seed whose Gate or Links says that it is judged again. It reads the links
// as they are before the write, so the blockers that a write adds are seeds too. Of an issue's own facts
// and links, rankInputs reads nothing that this does not follow: a change of the one is a change of the
// other.
func AffectedProjects(ctx context.Context, q store.Queryer, seeds []Seed) (Projects, error) {
	if len(seeds) == 0 {
		return Projects{}, nil
	}
	issues := make([]string, len(seeds))
	gates, links := make([]bool, len(seeds)), make([]bool, len(seeds))
	enters, moves := make([]bool, len(seeds)), make([]bool, len(seeds))
	for index, seed := range seeds {
		issues[index], gates[index], links[index] = seed.Issue, seed.Gate, seed.Links
		enters[index], moves[index] = seed.Enters, seed.Moves
	}
	var scratch int
	if err := q.QueryRow(ctx, `select count(title) from issues where project_key = any(array(select project_key from issues where key = any($1)))`, issues).Scan(&scratch); err != nil {
		return Projects{}, err
	}
	var projects Projects
	err := store.AsOwnerIn(ctx, q, store.OwnerFindsMovedRankOrders, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
		with recursive seeds(key, gate, links, enters, moves) as (
			select * from unnest($1::text[], $2::bool[], $3::bool[], $4::bool[], $5::bool[])
		), reached(key, moves) as (
			select key, moves from seeds
			union
			select l.target_key, r.moves from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
		), affected(key, moves) as (
			select key, moves from reached
			union
			select l.issue_key, s.moves from seeds s join issue_links l on l.target_key = s.key and l.kind = 'blocked_by'
				where s.gate or s.links and issue_planned_blocker_delivery_enabled()
		), projects as (
			select i.project_key as key,
			       bool_or(a.moves and (i.status <> all($6::text[]) or i.key = any(array(select key from seeds where enters)))) as moved
			from affected a cross join lateral (select project_key, key, status from issues where key = a.key offset 0) i group by i.project_key
		)
		select coalesce(array_agg(key order by key), '{}'), coalesce(array_agg(key order by key) filter (where moved), '{}') from projects
	`, issues, gates, links, enters, moves, UnorderedStatuses).Scan(&projects.All, &projects.Moved)
	})
	if err != nil {
		return Projects{}, fmt.Errorf("read the projects whose delivery-rank order %v can move: %w", issues, err)
	}
	return projects, nil
}
