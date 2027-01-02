package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	drawReference           mixQueryDraw = "{reference}"
	mixReferencedIssue                   = "issue"
	mixReferencedIssueKinds              = "&kind=child_of%2Cblocked_by"
)

type mixReferencedRead struct {
	kind, table string
	mounts      []string
}

var mixReferencedReads = []mixReferencedRead{
	{"comment", "comments", []string{"GET /api/v1/comments/{id}", "GET /api/v2/comments/{id}"}},
	{"ask", "asks", []string{"GET /api/v1/asks/{id}", "GET /api/v2/asks/{id}"}},
	{mixReferencedIssue, "issues", []string{"GET /api/v1/issues/{key}/references", "GET /api/v2/issues/{key}/references"}},
}

type mixReferenced struct {
	mixReferencedRead
	share  float64
	items  *mixItemDraw
	itemOf string
	nodes  []mixReferencedNode
}

type mixReferencedNode struct{ owner, id string }

func (s *mixSetup) referencedShare(read mixReferencedRead) float64 {
	var sum float64
	for i := range s.doc.Routes {
		if r := &s.doc.Routes[i]; slices.Contains(read.mounts, r.Method+" "+r.Route) {
			sum += s.perSecond(r.RequestsPerDay, r.RequestsPerHour)
		}
	}
	return sum
}

func (s *mixSetup) referencedEntry(read mixReferencedRead) *mixEntry {
	if !plannedQuery(s, drawReference) {
		return nil
	}
	for _, mount := range read.mounts {
		method, route, _ := strings.Cut(mount, " ")
		e := &mixEntry{Method: method, Route: route, Kind: kindRead, source: &mixRoute{Method: method, Route: route}}
		if read.kind != mixReferencedIssue {
			e.correlation = correlateReferenced
		}
		if s.itemRoute(e) != nil {
			return e
		}
	}
	return nil
}

func (s *mixSetup) referencedEntries() []*mixEntry {
	var out []*mixEntry
	for _, read := range mixReferencedReads {
		if e := s.referencedEntry(read); e != nil {
			out = append(out, e)
		}
	}
	return out
}

func mixReferencedOwner(table string) string {
	live := ""
	if table == "comments" {
		live = ` and n.deleted_at is null`
	}
	return ` cross join lateral (select coalesce(n.issue_key, a.issue_key, a.project_key || '/artifact/' || a.slug) as owner
		from public.` + table + ` n left join public.artifacts a on a.id = n.artifact_id
		where n.id = ` + store.CastableUUID("l.v1") + live + ` and ` + mixSharedTokenItem("n") + ` offset 0) named where named.owner is not null`
}

func loadMixReferenced(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	p.referenced = map[string][]mixReferencedNode{}
	if !plannedQuery(s, drawReference) {
		return nil
	}
	for _, read := range mixReferencedReads {
		if read.kind == mixReferencedIssue || s.referencedShare(read) == 0 || s.referencedEntry(read) != nil {
			continue
		}
		done := s.listing("the addresses of the " + read.table)
		rows, err := conn.Query(ctx, s.listText.of(`select named.owner, l.v1 from (select id::text as v1 from public.`+read.table+`
			order by md5(id::text) limit $1) l`+mixReferencedOwner(read.table)), mixPoolLimit)
		if err != nil {
			return fmt.Errorf("the addresses of the %s: %w", read.table, err)
		}
		nodes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mixReferencedNode, error) {
			var node mixReferencedNode
			err := row.Scan(&node.owner, &node.id)
			return node, err
		})
		if err != nil {
			return fmt.Errorf("the addresses of the %s: %w", read.table, err)
		}
		p.referenced[read.kind] = nodes
		done(len(nodes))
	}
	return nil
}

func (s *mixSetup) planReferences() {
	if !plannedQuery(s, drawReference) || !s.pools.dry && !s.pools.read {
		return
	}
	for _, read := range mixReferencedReads {
		of := mixReferenced{mixReferencedRead: read, share: s.referencedShare(read), nodes: s.pools.referenced[read.kind]}
		if e := s.referencedEntry(read); e != nil {
			route := s.itemRoute(e)
			of.items, of.itemOf = s.newItemDraw(e, route, s.itemHeld(e)), route.Method+" "+route.Route
		}
		if of.share > 0 && (of.items != nil || len(of.nodes) > 0 || s.pools.dry || read.kind == mixReferencedIssue) {
			s.referenced = append(s.referenced, of)
		}
	}
	if s.opt.items == nil {
		return
	}
	for _, e := range s.entries {
		if !e.oneProject && mixReadQueries[e.Method+" "+e.Route].uses(drawReference) {
			s.itemDraws = append(s.itemDraws, s.referenceItemDraw(e))
		}
	}
}

func (s *mixSetup) referenceItemDraw(e *mixEntry) routeItemDraw {
	row := s.itemDrawRow(e)
	var of []string
	var total, standIns float64
	for _, r := range s.referenced {
		total += r.share
		if r.items == nil {
			continue
		}
		items, requests := r.items.standIns()
		row.Items += len(r.items.items)
		row.StandInItems += items
		standIns += r.share * float64(requests) / float64(r.items.cum[len(r.items.cum)-1])
		of = append(of, r.itemOf)
	}
	if len(of) == 0 {
		row.FellBack = "the file names no comment, ask or issue that the copy holds and that the mix shows"
		return row
	}
	row.ItemsOf = strings.Join(of, ", ")
	row.StandInRequests = int64(math.Round(float64(row.Requests) * standIns / total))
	return row
}

func (s *mixSetup) drawReferenced(r *rand.Rand) mixReferenced {
	var total float64
	for _, of := range s.referenced {
		total += of.share
	}
	x := r.Float64() * total
	for _, of := range s.referenced {
		if x < of.share {
			return of
		}
		x -= of.share
	}
	return mixReferenced{mixReferencedRead: mixReferencedRead{kind: mixReferencedIssue}}
}

func (s *mixSetup) referencedNode(r *rand.Rand, of mixReferenced) string {
	if of.items == nil && of.kind == mixReferencedIssue {
		return s.issueKey(r)
	}
	replica := s.drawReplica(r)
	var node mixReferencedNode
	switch {
	case of.items != nil:
		at, _ := of.items.draw(r)
		value := of.items.items[at].values[0]
		if of.kind == mixReferencedIssue {
			return s.replicaIssue(value, replica)
		}
		node = mixReferencedNode{owner: of.items.extra[at], id: value}
	case len(of.nodes) > 0:
		node, replica = of.nodes[r.IntN(len(of.nodes))], 0
	default:
		node.id = fmt.Sprintf("00000000-0000-4000-b000-%012d", 1+r.IntN(1000))
	}
	if node.owner == "" {
		node.owner = s.sourceKey(r)
	}
	if !s.withinSpan(node.owner) {
		replica = 0
	}
	if replica > 0 {
		node = mixReferencedNode{owner: s.replicaIssue(node.owner, replica), id: copyReplicaID(node.id, replica)}
	}
	return node.owner + "/" + of.kind + "/" + node.id
}

func (s *mixSetup) referenceQuery(r *rand.Rand) string {
	of := s.drawReferenced(r)
	node := url.QueryEscape("dispatch://" + s.referencedNode(r, of))
	if r.IntN(2) == 0 {
		return "from=" + node
	}
	query := "to=" + node
	if of.kind == mixReferencedIssue {
		query += mixReferencedIssueKinds
	}
	return query
}

// referencesInForm gives the query of a read in one form. Only the web app names a view, and it asks for the links to a node, of every kind.
func referencesInForm(query, form string) string {
	if !strings.HasPrefix(form, "view=") {
		return query
	}
	if node, from := strings.CutPrefix(query, "from="); from {
		return "to=" + node
	}
	return strings.TrimSuffix(query, mixReferencedIssueKinds)
}
