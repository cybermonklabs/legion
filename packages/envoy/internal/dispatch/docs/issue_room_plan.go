package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An issue room holds two artifacts of its own beside its documents (R5 and R6 of the issue-tree
// spec): its tree artifact, whose Yjs document is the room and whose own fragment holds the nodes
// written into the issue rather than into a document, and its decisions query, the query node
// whose versions render the issue's decisions, a doc no fragment of any room holds. The create of
// an issue born converted (api's createIssue) and the conversion of an issue (ConvertIssue) write
// both from the one plan here (PlanIssueTree, PlanDecisionsQuery): the create queues each plan on
// its write phase's batch and causes what its node write states under the issue's own event; the
// conversion runs each on its transaction and causes it at the sentinel, as no event records the
// conversion's own documents. So both ways to an issue room write the same rows and the same nodes.

// IssueTreeName and DecisionsQueryName are the names an issue's tree artifact and its decisions
// query are created under, from which their slugs are taken (IssueRoomSlug). The decisions query is
// no decisions document: decisions_documents(), which the decisions step selects by, takes a role
// of `decisions` or the slug `decisions-md`, and the query's row carries no role and never that
// slug.
const (
	IssueTreeName      = "tree"
	DecisionsQueryName = "decisions"
)

// IssueRoomSlug is the first slug of base, base-2, base-3 and so on that no document of the issue
// issueKey holds, read through q; base is one of the names above, which is a slug already. The
// caller holds the lock every writer of the issue's documents takes first: the issue's owner lock
// for the conversion, and the project's for a create, whose issue holds no document yet.
func IssueRoomSlug(ctx context.Context, q Queryer, issueKey, base string) (string, error) {
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			candidate = fmt.Sprintf("%s-%d", base, suffix)
		}
		var taken bool
		if err := q.QueryRow(ctx, `select exists (select 1 from artifacts where issue_key = $1 and slug = $2)`,
			issueKey, candidate).Scan(&taken); err != nil {
			return "", fmt.Errorf("read whether %s holds the slug %s: %w", issueKey, candidate, err)
		}
		if !taken {
			return candidate, nil
		}
	}
}

// IssueRoomArtifact is the plan of one artifact an issue room holds of its own: its id, its slug,
// its node's address, the node write (graphstore.PlanUncaused) - the node, made by the writer at
// the plan's time, with its part_of the issue and, for a query node, its query values - and the
// rows that name the node, which Queue queues after the node write. What the node write states
// waits for its writer's cause (graphstore.QueueCaused), beside which the writer writes the node's
// head rows (graphstore.QueueHeads).
type IssueRoomArtifact struct {
	ID, Slug, RefKey string
	Written          graphstore.Uncaused
	rows             []issueRoomRow
}

// issueRoomRow is one statement of an IssueRoomArtifact: what it writes, as a failure names it, its
// SQL and its arguments.
type issueRoomRow struct {
	what, sql string
	args      []any
}

// PlanIssueTree is the plan of the tree artifact id of the issue key in project under slug, made by
// actor at at: its node (graphstore.ArtifactNode), its artifacts row, of kind file, and the issue's
// issue_trees row, which marks that row as the issue's tree, the kind every read of this build
// answers for it (model.ArtifactKindSQL), and holds the issue to one tree: a second tree of the
// issue is refused by that row's key, and the transaction with it. Both rows are queued on the one
// batch, so the marker commits with the row it marks. The tree's version 1 is its writer's: the
// create's empty version, the conversion's of the tree's own fragment.
func PlanIssueTree(id, slug, key, project string, actor model.Actor, at time.Time) (IssueRoomArtifact, error) {
	refKey := graphstore.ArtifactRefKey(key, project, "", slug)
	node := graphstore.Created(graphstore.ArtifactNode(refKey, project, "", actor, at))
	plan, err := planIssueRoomArtifact(id, slug, key, project, refKey, "file", IssueTreeName, node,
		[]graphstore.Tuple{graphstore.ArtifactPartOf(refKey, key, actor, at)}, actor, at)
	if err != nil {
		return IssueRoomArtifact{}, err
	}
	plan.rows = append(plan.rows, issueRoomRow{
		what: "record the issue's tree", sql: `insert into issue_trees (issue_key, artifact_id) values ($1, $2)`, args: []any{key, id},
	})
	return plan, nil
}

// PlanDecisionsQuery is the plan of the decisions query id of the issue key in project under slug,
// made by actor at at: a query node of query `decisions` (graphstore.QueryNode) with its query
// values, and its artifacts row, a doc with no role, since the read projects `decisions` from the
// node's query value, and with no fragment and no document_rooms row. Its version 1 is its
// writer's: the create's rendering of the decisions the spec holds, the conversion's empty one.
func PlanDecisionsQuery(id, slug, key, project string, actor model.Actor, at time.Time) (IssueRoomArtifact, error) {
	refKey := graphstore.ArtifactRefKey(key, project, "", slug)
	node := graphstore.Created(graphstore.QueryNode(refKey, project, graphstore.QueryDecisions, actor, at))
	return planIssueRoomArtifact(id, slug, key, project, refKey, "doc", DecisionsQueryName, node,
		graphstore.AttributeFacts([]graphstore.Tuple{graphstore.ArtifactPartOf(refKey, key, actor, at)}, node), actor, at)
}

// planIssueRoomArtifact is the plan of the artifact id of the issue key in project under slug and
// name, of kind, whose node at refKey is node with the facts stated: the node write, then the
// artifacts row and the artifact_nodes row naming the node, in one statement, created by actor at
// at.
func planIssueRoomArtifact(id, slug, key, project, refKey, kind, name string, node graphstore.Node, stated []graphstore.Tuple, actor model.Actor, at time.Time) (IssueRoomArtifact, error) {
	createdBy, err := json.Marshal(actor)
	if err != nil {
		return IssueRoomArtifact{}, fmt.Errorf("encode the creator of the %s of %s: %w", name, key, err)
	}
	return IssueRoomArtifact{
		ID: id, Slug: slug, RefKey: refKey,
		Written: graphstore.PlanUncaused([]graphstore.Node{node}, stated),
		rows: []issueRoomRow{{
			what: "create the " + name + " of the issue",
			sql: `
				with artifact as (
					insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
					values ($1, $2, $3, $4, $5, '` + kind + `', false, $6, $7)
					returning id
				)
				insert into artifact_nodes (artifact_id, node_kind, node_address) select id, $8, $9 from artifact`,
			args: []any{id, key, project, slug, name, createdBy, at, graphstore.KindArtifact, refKey},
		}},
	}, nil
}

// Queue queues the plan on b: its node write (graphstore.QueueNodes), then each row that names the
// node, in order.
func (a IssueRoomArtifact) Queue(b *store.WriteBatch) {
	graphstore.QueueNodes(b, a.Written)
	for _, row := range a.rows {
		b.Queue(row.what, row.sql, row.args...)
	}
}
