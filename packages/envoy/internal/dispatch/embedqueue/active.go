package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// activeIdentity returns the embedder identity that the queue of the embeddings store's vector
// set works for in every server process, the one row of embedder_active (migration
// 20261101030538), deciding it first when it must. Two processes, of one build or of two builds a
// release runs side by side, may be configured with different embedders; each one's coverage pass
// of that set drops every vector another identity made in embeddings, so without one identity
// they would drop each other's vectors in turn for as long as both serve.
//
// Only a queue of the embeddings store's set asks (Deps.embedderActive). A set of the new store
// (embedding_set_rows) fixes its identity in the catalog, so no identity step empties it or embeds
// it again, whichever identity is active here: Dispatch keeps every set that a configured embedder
// names, the next set while it fills and the moved set once the closing setup makes it the current
// one (RC4 of dispatch://INFRA-5538).
//
// The rule, read over the live server_processes rows (processes.Live, embedder_identity):
//   - the active identity stays active while any live process carries it, so a process that
//     restarts, or a release that rolls one process after another, keeps it;
//   - when none does, the identity of the earliest-started live process that carries one becomes
//     active, and when no live process carries one (every live process of a build before the
//     column or one that runs with no embedder - search off, DISPATCH_TEST_EMBEDDER_OFF, or an
//     embedder that could not be built - or none live at all), the identity of the process that
//     looks, own;
//   - with no row yet, the first process to look records own.
//
// The insert and the change are each a compare-and-set, so of two processes that look at once one
// writes and the other reads what it wrote on its next turn of the loop. The two agree because
// each looks only once its own row is live (cmd/dispatch starts the queue after joinRegistry): the
// identity a looker writes is then one a live process carries, which every other looker keeps.
// Two processes that looked before they registered, with different embedders and no live carrier,
// would each make its own identity active in turn and drop the other's vectors.
func activeIdentity(ctx context.Context, pool *store.Pool, own string) (string, error) {
	for range 3 {
		var active string
		err := pool.QueryRow(ctx, `select identity from embedder_active`).Scan(&active)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := pool.Exec(ctx, `insert into embedder_active (identity) values ($1) on conflict (one) do nothing`, own); err != nil {
				return "", fmt.Errorf("record the active embedder identity: %w", err)
			}
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read the active embedder identity: %w", err)
		}
		live, err := processes.Live(ctx, pool)
		if err != nil {
			return "", err
		}
		successor := ""
		for _, process := range live {
			if process.EmbedderIdentity == active {
				return active, nil
			}
			if successor == "" && process.EmbedderIdentity != "" {
				successor = process.EmbedderIdentity
			}
		}
		if successor == "" {
			successor = own
		}
		if successor == active {
			return active, nil
		}
		tag, err := pool.Exec(ctx, `update embedder_active set identity = $2, since = now() where identity = $1`, active, successor)
		if err != nil {
			return "", fmt.Errorf("change the active embedder identity: %w", err)
		}
		if tag.RowsAffected() == 1 {
			slog.Info("dispatch embedqueue: the active embedder identity changed: no live server process carried the one before",
				"before", active, "active", successor)
			return successor, nil
		}
	}
	return "", errors.New("decide the active embedder identity: it changed under every read")
}

// embedderActive reports whether this process's embedder has the active identity
// (activeIdentity), and which identity is active. Only then does it drop and re-admit other
// identities' rows (Cover), embed queue rows (ProcessBatch) and reserve tokens: a process whose
// identity is not active leaves every row to the process whose identity is.
//
// embedder_active is the embeddings store's, the one store whose rows several identities' vectors
// can share. A queue of a set of the new store (Deps.Set) decides nothing from it and writes none
// of it: the set fixes its identity, so its embedder is that set's active one, and any process
// configured with it embeds it. Such a queue reads embedder_active for one thing, the token
// bucket its identity draws from (reserveTokens).
func (d Deps) embedderActive(ctx context.Context) (bool, string, error) {
	own := d.Embedder.Identity()
	if d.Set.Store != vectorsets.EmbeddingsStore {
		return true, own, nil
	}
	active, err := activeIdentity(ctx, d.Store.Pool, own)
	if err != nil {
		return false, "", err
	}
	return active == own, active, nil
}
