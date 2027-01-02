package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PlainComment is a comment of an issue with no anchor, suggestion or ask that replies to no other.
type PlainComment struct {
	ID        string
	IssueKey  string
	Author    model.Actor
	Body      string
	CreatedAt time.Time
}

// InsertComment writes comment in tx beside the node and the tuples that its row projects. They name no
// event, and it appends none.
func InsertComment(ctx context.Context, tx pgx.Tx, comment PlainComment) error {
	if err := store.LockOwner(ctx, tx, store.IssueOwner(comment.IssueKey)); err != nil {
		return err
	}
	if _, _, named := graphstore.AuthorFacts(graphstore.KindComment, comment.ID, comment.Author, comment.CreatedAt, graphstore.NoEvent); !named {
		return fmt.Errorf("its author %q names nobody the store can name", comment.Author.ID)
	}
	author, err := json.Marshal(comment.Author)
	if err != nil {
		return err
	}
	row := commentRow{id: comment.ID, author: comment.Author, createdAt: comment.CreatedAt, event: graphstore.NoEvent}
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, comment.IssueKey).Scan(&row.project); err != nil {
		return fmt.Errorf("read the project of its issue: %w", err)
	}
	write := commentWriteOf([]commentRow{row})
	if err := graphstore.Write(ctx, tx, write.Nodes, write.Tuples); err != nil {
		return fmt.Errorf("its node: %w", err)
	}
	_, err = tx.Exec(ctx, `
		insert into comments (id, issue_key, author, body, created_at, node_kind, node_address)
		values ($1, $2, $3::jsonb, $4, $5, $6, $7)
	`, comment.ID, comment.IssueKey, string(author), comment.Body, comment.CreatedAt, graphstore.KindComment, comment.ID)
	return err
}
