package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PlainComment is a comment of an issue or of a document, whichever of IssueKey and ArtifactID is
// set. It has no anchor, suggestion, ask or comment it replies to.
type PlainComment struct {
	ID         string
	IssueKey   *string
	ArtifactID *string
	Author     model.Actor
	Body       string
	CreatedAt  time.Time
}

// InsertComment writes comment beside the node and the tuples its row projects, in tx, which its
// caller commits or rolls back. The node and the tuples name no event, and InsertComment appends
// none: a caller whose comment needs its comment.created appends that itself. It takes the owner's
// lock before it reads the owner, and writes the node before the row that names it.
func InsertComment(ctx context.Context, tx pgx.Tx, comment PlainComment) error {
	owner := store.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if owner == nil {
		return errors.New("the comment has no owner")
	}
	if err := store.LockOwner(ctx, tx, *owner); err != nil {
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
	var session string
	if comment.IssueKey != nil {
		if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, *comment.IssueKey).Scan(&row.project); err != nil {
			return fmt.Errorf("read the project of its issue: %w", err)
		}
	} else if err := tx.QueryRow(ctx, `select ref_key, coalesce(project_key, ''), coalesce(session_id, '') from artifacts where id = $1`,
		*comment.ArtifactID).Scan(&row.owner, &row.project, &session); err != nil {
		return fmt.Errorf("read the address of its document: %w", err)
	}
	row.project, row.parties = graphstore.SessionScope(row.project, session)
	write := commentWriteOf([]commentRow{row})
	if err := graphstore.Write(ctx, tx, write.Nodes, write.Tuples); err != nil {
		return fmt.Errorf("its node: %w", err)
	}
	_, err = tx.Exec(ctx, `
		insert into comments (id, issue_key, artifact_id, author, body, created_at, node_kind, node_address)
		values ($1, $2, $3, $4::jsonb, $5, $6, $7, $8)
	`, comment.ID, comment.IssueKey, comment.ArtifactID, string(author), comment.Body, comment.CreatedAt, graphstore.KindComment, comment.ID)
	return err
}
