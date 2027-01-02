package docs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type moveMappings struct {
	Generation     int64
	Deletes        int64
	Present        bool
	Correspondence moveCorrespondence
}

func readMoveMappings(ctx context.Context, q store.Queryer, room string) (moveMappings, error) {
	var history moveMappings
	var encoded []byte
	if err := q.QueryRow(ctx, `
		select coalesce(s.generation, 0), coalesce(d.delete_count, 0),
			case when s.move_checkpoint_head is not null and s.move_checkpoint is not null
				and s.move_generation = s.generation and s.move_deletes = coalesce(d.delete_count, 0)
			then coalesce(s.move_correspondence, '{}'::jsonb) end
		from artifacts a
		left join doc_room_state s on s.artifact_id = a.id
		left join artifact_deletions d on d.artifact_id = a.id
		where a.id = $1 and a.kind = 'doc' and d.deleted_at is null
	`, room).Scan(&history.Generation, &history.Deletes, &encoded); err != nil {
		return moveMappings{}, fmt.Errorf("read a document's move mappings: %w", err)
	}
	history.Present = encoded != nil
	if history.Present {
		if err := json.Unmarshal(encoded, &history.Correspondence); err != nil {
			return moveMappings{}, fmt.Errorf("decode a document's move mappings: %w", err)
		}
	}
	return history, nil
}
