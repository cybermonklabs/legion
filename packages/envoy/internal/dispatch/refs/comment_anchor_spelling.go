package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type CommentAnchorSpelling struct {
	id, spelling string
	tuples       []graphstore.Tuple
}

func RespellCommentAnchor(ctx context.Context, q store.Queryer, id string) (CommentAnchorSpelling, bool, error) {
	write := CommentAnchorSpelling{id: id}
	var named bool
	var author []byte
	var createdAt time.Time
	var address string
	var cause int64
	switch err := q.QueryRow(ctx, `
		select (c.anchor->>'artifact_id')::uuid::text, c.node_kind is not null,
		       c.author, c.created_at, coalesce(anchor.ref_key, ''),
		       coalesce((
			select e.id from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key)
			      = coalesce(c.issue_key, c.artifact_id::text)
			  and e.type = 'comment.created'
			  and e.payload->>'id' = c.id::text
			order by e.id limit 1
		       ), $2)
		from comments c`+CommentStoreJoins+`
		where c.id = $1::uuid and `+store.LegacyAnchorSpelling("c.anchor")+`
	`, id, graphstore.NoEvent).Scan(&write.spelling, &named, &author, &createdAt, &address, &cause); {
	case errors.Is(err, pgx.ErrNoRows):
		return CommentAnchorSpelling{}, false, nil
	case err != nil:
		return CommentAnchorSpelling{}, false, fmt.Errorf("read the anchor spelling of comment %s: %w", id, err)
	}
	if named && address != "" {
		var actor model.Actor
		if err := json.Unmarshal(author, &actor); err != nil {
			return CommentAnchorSpelling{}, false, fmt.Errorf("read the author of comment %s: %w", id, err)
		}
		_, write.tuples = graphstore.CommentFacts(nil, id, actor, createdAt, cause, address, "", "", nil)
	}
	return write, true, nil
}

func (w CommentAnchorSpelling) Queue(b *store.WriteBatch) {
	graphstore.QueueWrite(b, nil, w.tuples)
	b.Queue("write a comment anchor's canonical document spelling", `
		update comments
		set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
		where id = $1::uuid and `+store.LegacyAnchorSpelling("anchor"), w.id, w.spelling)
}
