package graphstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type conversationIssues map[string]bool

var conversationIssuesSQL = `
	with named (key) as (
		select unnest($3::text[])
		union
		select ` + storedIssueOfSQL("written.kind", "written.id") + `
		from unnest($1::text[], $2::text[]) as written(kind, id)
	)
	select i.key, i.project_key, i.created_by, i.created_at
	from named
	join issues i on i.key = named.key
	order by i.key`

func (taken conversationIssues) take(ctx context.Context, tx pgx.Tx, nodes []Node, tuples []Tuple) ([]Node, error) {
	var kinds, ids, named []string
	seen := map[[2]string]bool{}
	written := func(kind, id string) {
		if !IsConversationKind(kind) || seen[[2]string{kind, id}] {
			return
		}
		seen[[2]string{kind, id}] = true
		kinds, ids = append(kinds, kind), append(ids, id)
	}
	for _, node := range nodes {
		written(node.Type.Kind(), node.ID)
	}
	for _, tuple := range tuples {
		written(tuple.FromKind, tuple.FromID)
		if IsConversationKind(tuple.FromKind) && tuple.Kind == LinkOfIssue && tuple.ToKind == KindIssue && tuple.Asserted {
			named = append(named, tuple.ToID)
		}
	}
	if len(kinds) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, conversationIssuesSQL, kinds, ids, named)
	if err != nil {
		return nil, fmt.Errorf("read the issues of the requirements and checks a write names: %w", err)
	}
	issues, err := issueNodes(rows, func(key string) bool {
		if taken[key] {
			return false
		}
		taken[key] = true
		return issueNodesTaken && !slices.ContainsFunc(nodes, func(node Node) bool { return node.Type.Kind() == KindIssue && node.ID == key })
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of the requirements and checks a write names: %w", err)
	}
	return issues, nil
}

var issueNodesTaken = true

func issueNodes(rows pgx.Rows, keep func(key string) bool) ([]Node, error) {
	var issues []Node
	var key, project string
	var creatorJSON []byte
	var createdAt time.Time
	_, err := pgx.ForEachRow(rows, []any{&key, &project, &creatorJSON, &createdAt}, func() error {
		if !keep(key) {
			return nil
		}
		var creator model.Actor
		if creatorJSON != nil {
			if err := json.Unmarshal(creatorJSON, &creator); err != nil {
				return fmt.Errorf("read the creator of the issue %s: %w", key, err)
			}
		}
		issues = append(issues, IssueNode(key, project, creator, createdAt.UTC()))
		return nil
	})
	return issues, err
}

// TakeIssueNodes writes the node of each issue of keys in tx, as a write of the issue's
// requirements and checks does: it takes the node's row, and makes the node where the store holds
// none. A key no issue has is left out.
func TakeIssueNodes(ctx context.Context, tx pgx.Tx, keys []string) error {
	rows, err := tx.Query(ctx, `
		select i.key, i.project_key, i.created_by, i.created_at from issues i
		where i.key = any($1::text[])
		order by i.key`, keys)
	if err != nil {
		return fmt.Errorf("read the issues %v: %w", keys, err)
	}
	issues, err := issueNodes(rows, func(string) bool { return true })
	if err != nil {
		return fmt.Errorf("read the issues %v: %w", keys, err)
	}
	return Write(ctx, tx, issues, nil)
}

func (taken conversationIssues) keys() []string {
	keys := make([]string, 0, len(taken))
	for key := range taken {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func withIssues(issues, nodes []Node) []Node {
	if len(issues) == 0 {
		return nodes
	}
	return append(issues, nodes...)
}
