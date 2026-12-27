package refs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ResultNodeKind = "result"

type resultNodesKey struct{}

func WithResultNodes(ctx context.Context) context.Context {
	return context.WithValue(ctx, resultNodesKey{}, true)
}

func allowsResultNodes(ctx context.Context) bool {
	allowed, _ := ctx.Value(resultNodesKey{}).(bool)
	return allowed
}

var _ = declareNodeKind(ResultNodeKind, resolvedKind(loadResultNodes))

func loadResultNodes(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	if !allowsResultNodes(ctx) {
		return nil
	}
	viewerSQL, argument, err := graphReadScope(who, "$3")
	if err != nil {
		return err
	}
	storedJoin, storedColumns := storedNode(ResultNodeKind, "r.id::text")
	rows, err := q.Query(ctx, `
		with viewer as materialized (select `+viewerSQL+` as arg)
		select r.id::text, r.check_issue_key, coalesce(i.project_key, ''), r.verdict, r.observed, r.commit_sha,
		       case when r.check_artifact_id is null then r.check_block_id end,
		       r.check_artifact_id is null and not exists (
		           select from graph_nodes c where c.kind='check' and c.id=r.check_block_id and c.state<>'gone'),
		       r.actor, r.created_at, `+storedColumns+`
		from check_results r
		left join lateral (select i.project_key from issues i where i.key = r.check_issue_key limit 1) i on true
		`+storedJoin+`
		where r.id::text = any($1)
		  and `+VisibleKind(ResultNodeKind, "r.id::text", "$2")+`
		  and `+access.ProjectClause("i.project_key", "(select arg from viewer)")+`
		  and (r.check_artifact_id is not null or `+VisibleKind("check", "r.check_block_id", "$2")+`)
		  and `+VisibleKind("issue", "r.check_issue_key", "$2"),
		ids, VisibilityArg(who), argument)
	if err != nil {
		return fmt.Errorf("load result nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, checkIssueKey, project, verdict, observed, commitSHA string
		var graphCheck *string
		var removed bool
		var actor []byte
		var createdAt time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &checkIssueKey, &project, &verdict, &observed, &commitSHA, &graphCheck, &removed, &actor, &createdAt, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan result node: %w", err)
		}
		node := model.GraphNode{
			Kind: ResultNodeKind, ID: id, IssueKey: new(checkIssueKey), Project: project,
			Ref: StoreRef(ResultNodeKind, id),
		}
		if graphCheck != nil {
			node.Parent = &model.NodeParent{Kind: "check", ID: *graphCheck, Ref: StoreRef("check", *graphCheck), Removed: removed}
		} else {
			node.Parent = issueParent(&checkIssueKey)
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
