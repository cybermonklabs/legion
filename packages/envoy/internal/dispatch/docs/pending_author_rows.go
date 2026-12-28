package docs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type pendingAuthor struct {
	actor          model.Actor
	writtenThrough persistence.Version
}

func pendingAuthorsOf(authors map[string]model.Actor, writtenThrough func(key string) persistence.Version) []pendingAuthor {
	pending := make([]pendingAuthor, 0, len(authors))
	for _, actor := range actorSlice(authors) {
		pending = append(pending, pendingAuthor{actor: actor, writtenThrough: writtenThrough(actorKey(actor))})
	}
	return pending
}

func pendingAuthorsAt(authors map[string]model.Actor, version persistence.Version) []pendingAuthor {
	return pendingAuthorsOf(authors, func(string) persistence.Version { return version })
}

func pendingAuthorsStatement(room string, authors []pendingAuthor) (writeStatement, error) {
	type row struct {
		key     string
		version persistence.Version
	}
	seen := make(map[row]struct{}, len(authors))
	kinds := make([]string, 0, len(authors))
	ids := make([]string, 0, len(authors))
	encoded := make([]string, 0, len(authors))
	versions := make([]int64, 0, len(authors))
	for _, author := range authors {
		pair := row{key: actorKey(author.actor), version: author.writtenThrough}
		if _, repeated := seen[pair]; repeated {
			return writeStatement{}, fmt.Errorf("record the document's pending authors: a %s author at update %d is named twice", author.actor.Kind, author.writtenThrough)
		}
		seen[pair] = struct{}{}
		raw, err := json.Marshal(author.actor)
		if err != nil {
			return writeStatement{}, fmt.Errorf("encode the document's pending authors: %w", err)
		}
		kinds = append(kinds, author.actor.Kind)
		ids = append(ids, author.actor.ID)
		encoded = append(encoded, string(raw))
		versions = append(versions, int64(author.writtenThrough))
	}
	return writeStatement{
		sql: `
		insert into doc_pending_authors (artifact_id, actor_kind, actor_id, actor, written_through)
		select $1::uuid, kind, id, actor, version
		from unnest($2::text[], $3::text[], $4::jsonb[], $5::bigint[]) as author(kind, id, actor, version)
		on conflict (artifact_id, actor_kind, actor_id, written_through) do update set actor = case
			when doc_pending_authors.actor @> '{"proven": true}'::jsonb then excluded.actor
			else excluded.actor - 'proven'
		end
	`,
		args: []any{room, kinds, ids, encoded, versions},
		what: "record the document's pending authors",
	}, nil
}

func queuePendingAuthors(ctx context.Context, tx pgx.Tx, plan *appendPlan, room string, authors []pendingAuthor) error {
	if len(authors) == 0 {
		return nil
	}
	statement, err := pendingAuthorsStatement(room, authors)
	if err != nil {
		return err
	}
	plan.add(statement)
	if ledger := queueFor(ctx, tx); ledger != nil {
		ledger.queuedAuthors(room, authors)
	}
	return nil
}

func upsertPendingAuthors(ctx context.Context, tx pgx.Tx, room string, authors []pendingAuthor) error {
	var plan appendPlan
	if err := queuePendingAuthors(ctx, tx, &plan, room, authors); err != nil {
		return err
	}
	return plan.send(ctx, tx)
}

func transactionPendingAuthors(ctx context.Context, tx pgx.Tx, room string) (map[string]model.Actor, error) {
	owed, err := readPendingAuthors(ctx, tx, room)
	if err != nil {
		return nil, err
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		mergeAuthors(owed, ledger.owedAuthors[room])
	}
	return owed, nil
}

func readPendingAuthors(ctx context.Context, q store.Queryer, room string) (map[string]model.Actor, error) {
	rows, err := q.Query(ctx, `
		select actor from doc_pending_authors where artifact_id = $1
	`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's pending authors: %w", err)
	}
	defer rows.Close()
	owed := make(map[string]model.Actor)
	for rows.Next() {
		var encoded []byte
		if err := rows.Scan(&encoded); err != nil {
			return nil, fmt.Errorf("read the document's pending authors: %w", err)
		}
		var actor model.Actor
		if err := json.Unmarshal(encoded, &actor); err != nil {
			return nil, fmt.Errorf("decode a pending author of the document: %w", err)
		}
		mergeAuthor(owed, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's pending authors: %w", err)
	}
	return owed, nil
}

func deletePendingAuthors(ctx context.Context, tx pgx.Tx, room string, authors []model.Actor) error {
	if len(authors) == 0 {
		return nil
	}
	kinds := make([]string, 0, len(authors))
	ids := make([]string, 0, len(authors))
	for _, actor := range authors {
		kinds = append(kinds, actor.Kind)
		ids = append(ids, actor.ID)
	}
	return writeExec(ctx, tx, "delete the document's listed pending authors", `
		delete from doc_pending_authors
		where artifact_id = $1 and (actor_kind, actor_id) in (select * from unnest($2::text[], $3::text[]))
	`, room, kinds, ids)
}

func deleteHeldPendingAuthors(ctx context.Context, tx pgx.Tx, room string, held heldUpdates) error {
	return writeExec(ctx, tx, "delete the pending authors an upload's room held", `
		delete from doc_pending_authors
		where artifact_id = $1 and (written_through <= $2 or written_through = any($3::bigint[]))
	`, room, held.through, held.since)
}
