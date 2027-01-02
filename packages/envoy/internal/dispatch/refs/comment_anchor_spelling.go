package refs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type CommentAnchorSpelling struct{ id, spelling string }

func RespellCommentAnchor(ctx context.Context, q store.Queryer, id string) (CommentAnchorSpelling, bool, error) {
	write := CommentAnchorSpelling{id: id}
	switch err := q.QueryRow(ctx, `
		select (c.anchor->>'artifact_id')::uuid::text from comments c
		where c.id = $1::uuid and `+store.LegacyAnchorSpelling("c.anchor"), id).Scan(&write.spelling); {
	case errors.Is(err, pgx.ErrNoRows):
		return CommentAnchorSpelling{}, false, nil
	case err != nil:
		return CommentAnchorSpelling{}, false, fmt.Errorf("read the anchor spelling of comment %s: %w", id, err)
	}
	return write, true, nil
}

func (w CommentAnchorSpelling) Queue(b *store.WriteBatch) {
	b.Queue("write a comment anchor's canonical document spelling", `
		update comments
		set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
		where id = $1::uuid and `+store.LegacyAnchorSpelling("anchor"), w.id, w.spelling)
}
