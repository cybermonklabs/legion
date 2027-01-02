package refs

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

var _ = declareNodeKind(ResultNodeKind, resolvedKind(loadResultNodes).withAccess(resultSourceReadable))

func loadResultNodes(read *nodeRead, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	if !read.results {
		return nil
	}
	storedJoin, storedColumns := storedNode(ResultNodeKind, "r.id::text")
	args := []any{ids, VisibilityArg(read.who)}
	readable, err := heldAccess(&args, read.who, ResultNodeKind, "r.id::text", false)
	if err != nil {
		return err
	}
	load := read.queue(ResultNodeKind, `
		select r.id::text, r.check_issue_key, coalesce(i.project_key, ''), r.verdict, r.observed, r.commit_sha,
		       r.actor, r.created_at, `+storedColumns+`
		from check_results r
		left join lateral (select i.project_key from issues i where i.key = r.check_issue_key limit 1) i on true
		`+storedJoin+`
		where r.id::text = any($1)
		  and `+VisibleKind(ResultNodeKind, "r.id::text", "$2")+`
		  and `+VisibleKind("issue", "r.check_issue_key", "$2")+readable, args, func(row pgx.CollectableRow) error {
		var id, checkIssueKey, project, verdict, observed, commitSHA string
		var actor []byte
		var createdAt time.Time
		var stored StoredNode
		if err := row.Scan(&id, &checkIssueKey, &project, &verdict, &observed, &commitSHA, &actor, &createdAt, &stored.State, &stored.Visibility); err != nil {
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
		nodes[[2]string{ResultNodeKind, id}] = resolvedNode{
			GraphNode: node, text: summary, piece: strings.TrimLeftFunc(observed, unicode.IsSpace) != observed,
		}
		return nil
	})
	load.identity = rowIs(ResultNodeKind, `node_id, _, node_project, _, _, _, _, node_made_at`)
	return nil
}
