package refs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ResultNodeKind is the node kind under which a recorded check_results row resolves in the graph.
// check_results stays the single source of truth; no second result table or projection store is
// written. Default graph reads leave result nodes out so deployed clients that do not expect kind
// "result" see unchanged answers; a caller opts in explicitly through WithResultNodes.
const ResultNodeKind = "result"

type resultNodesKey struct{}

// WithResultNodes opts graph reads on ctx into resolving recorded check_results rows as nodes of
// ResultNodeKind. Without it, loadResultNodes sends no statement and resolves no result, so
// default reference reads stay byte-compatible for deployed clients.
func WithResultNodes(ctx context.Context) context.Context {
	return context.WithValue(ctx, resultNodesKey{}, true)
}

func allowsResultNodes(ctx context.Context) bool {
	allowed, _ := ctx.Value(resultNodesKey{}).(bool)
	return allowed
}

// loadResultNodes resolves recorded check results from check_results by id, for a read whose ctx
// opted in (WithResultNodes), and none for any other. Each result stands under its check's issue
// (check_issue_key) and is visible only to a reader whom the visibility predicates of both result
// and its check's issue admit. Canonical uuids probe check_results' primary key, as the message
// loader probes messages' (form F1): under row security a comparison of the id's text, which the
// expression index check_results_id_text (migration 20261210232943) keys, is held leaky and reads
// no index.
func loadResultNodes(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	if !allowsResultNodes(ctx) {
		return nil
	}
	storedJoin, storedColumns := storedNode(ResultNodeKind, "r.id::text")
	rows, err := q.Query(ctx, `
		select r.id::text, r.check_issue_key, coalesce(i.project_key, ''), r.verdict, r.observed, r.commit_sha,
		       r.actor, r.created_at, `+storedColumns+`
		from check_results r
		left join lateral (select i.project_key from issues i where i.key = r.check_issue_key limit 1) i on true
		`+storedJoin+`
		where r.id = any($1::text[]::uuid[])
		  and `+VisibleKind(ResultNodeKind, "r.id::text", "$2")+`
		  and `+VisibleKind("issue", "r.check_issue_key", "$2"),
		CanonicalUUIDs(ids), VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load result nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, checkIssueKey, project, verdict, observed, commitSHA string
		var actor []byte
		var createdAt time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &checkIssueKey, &project, &verdict, &observed, &commitSHA, &actor, &createdAt, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan result node: %w", err)
		}
		node := model.GraphNode{
			Kind: ResultNodeKind, ID: id, IssueKey: new(checkIssueKey), Project: project,
			Ref: StoreRef(ResultNodeKind, id), Parent: issueParent(&checkIssueKey),
		}
		if err := setMadeAndChanged(&node, actor, createdAt, nil, nil, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		summary := strings.TrimSpace(observed)
		if summary == "" {
			short := commitSHA
			if len(short) > 12 {
				short = short[:12]
			}
			summary = strings.TrimSpace(verdict + " " + short)
		}
		nodes[[2]string{ResultNodeKind, id}] = resolvedNode{GraphNode: node, text: summary}
	}
	return rows.Err()
}
