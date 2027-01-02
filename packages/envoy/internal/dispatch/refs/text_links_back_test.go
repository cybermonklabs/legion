package refs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (w *linkWorld) saveRandomly(ctx context.Context, random *rand.Rand) error {
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	text := w.texts[random.IntN(len(w.texts))]
	if err := w.hold(ctx, tx, text); err != nil {
		return err
	}
	for range 1 + random.IntN(3) {
		if err := w.saveLinks(ctx, tx, random, text); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (w *linkWorld) saveLinks(ctx context.Context, tx pgx.Tx, random *rand.Rand, text linkedText) error {
	rows, err := tx.Query(ctx, `select block_id, kind, to_kind, to_id from text_links_held($1, $2) where block_id <> '' order by md5(block_id || kind || to_id || $3::text)`,
		text.Kind, text.ID, fmt.Sprint(random.Int()))
	if err != nil {
		return err
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pair blockPair, err error) {
		var kind string
		if err = row.Scan(&pair.blockID, &kind, &pair.target.Kind, &pair.target.ID); err == nil {
			var declared bool
			if pair.kind, declared = graphstore.DeclaredLink(kind); !declared {
				err = fmt.Errorf("text_links holds a link of the kind %q", kind)
			}
		}
		return pair, err
	})
	if err != nil {
		return err
	}
	at := time.Date(2026, 12, 1, 0, 0, random.IntN(1_000_000), 0, time.UTC)
	targets := slices.Clone(linkTargets)
	random.Shuffle(len(targets), func(a, b int) { targets[a], targets[b] = targets[b], targets[a] })
	targets = targets[:random.IntN(len(targets))]
	switch random.IntN(5) {
	case 0, 1:
		links := make([]indexedLink, 0, len(targets))
		for _, target := range targets {
			pair := blockPair{blockID: fmt.Sprintf("b%d", 1+random.IntN(4)), kind: []graphstore.LinkKind{graphstore.LinkMentions, graphstore.LinkNeeds}[random.IntN(2)], target: Target{Kind: target[0], ID: target[1]}}
			if !slices.Contains(held, pair) {
				links = append(links, indexedLink{blockPair: pair, createdAt: at})
			}
		}
		var version *int
		if text.Kind == graphstore.KindArtifact {
			version = new(int)
			*version = 1 + random.IntN(5)
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queueTextLinks(b, text.Kind, text.ID, version, links, random.IntN(2) == 0)
			return nil
		})
	case 2:
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queueDroppedTextLinks(b, text.Kind, text.ID, held[:min(len(held), 1+random.IntN(3))])
			return nil
		})
	case 3:
		kinds, ids := make([]string, len(targets)), make([]string, len(targets))
		for index, target := range targets {
			kinds[index], ids[index] = target[0], target[1]
		}
		_, err := tx.Exec(ctx, settleWholeTextLinksStatement, text.Kind, text.ID, kinds, ids, at)
		return err
	}
	event, err := newEvent(ctx, tx, []string{"comment.created", "references.published"}[random.IntN(2)])
	if err != nil {
		return err
	}
	return Stamp(ctx, tx, text.Kind, text.ID, event)
}

// One server of this build and one of the build before save the same texts in turn, and the job runs beside them. Some
// commits of the build before have no time left to copy their text, so the next save of this build has to build it first.
//
// Controls: without the triggers on text_links, or with triggers on the old tables that also follow what those wrote,
// the comparison finds texts that differ. Without the build of an open text, the job undoes saves of this build.
func TestBothBuildsSaveTheSameTextsInTurn(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.likeServers = true
	w.mustRun(t)
	var race raceOfWrites
	saved := make(chan error, 2)
	for seed, save := range []func(context.Context, *rand.Rand) error{w.writeRandomly, w.saveRandomly} {
		go func() {
			random := rand.New(rand.NewPCG(10504, uint64(seed)))
			for range 300 {
				if err := race.goesOn(save(t.Context(), random)); err != nil {
					saved <- fmt.Errorf("a save of the build %d: %w", seed, err)
					return
				}
			}
			saved <- nil
		}()
	}
	for range cap(saved) {
		for ended := false; !ended; {
			select {
			case err := <-saved:
				if err != nil {
					t.Fatal(err)
				}
				ended = true
			default:
				if _, err := w.newJob().Step(t.Context()); err != nil {
					t.Fatalf("a step of the job beside the saves: %v", err)
				}
			}
		}
	}
	race.requireFewDeadlocks(t, "the saves of both builds")
	w.requireEqualAfterTheJob(t, "after the saves of both builds")
	if t.Failed() {
		for _, statement := range []string{
			`select 'new ' || from_id || ' ' || block_id || ' ' || kind || ' ' || to_id || ' ' || created_at || ' ' || coalesce(source_seq::text, '-') || ' ' || coalesce(source_event::text, '-') from text_links where from_kind = 'artifact' order by 1`,
			`select 'old ' || artifact_id || ' ' || block_id || ' ' || kind || ' ' || to_id || ' ' || created_at || ' ' || coalesce(source_seq::text, '-') || ' ' || coalesce(node_address, '-') from block_refs order by 1`,
			`select 'fact ' || seq || ' ' || from_id || ' ' || kind || ' ' || to_id || ' ' || at || ' ' || coalesce(legacy_source_seq::text, '-') || ' ' || source_event || ' ' || asserted from graph_tuples where from_kind = 'block' order by seq`,
		} {
			for _, line := range linesIn(t, w.database.Pool, statement) {
				t.Log("DEBUG", line)
			}
		}
	}
}
