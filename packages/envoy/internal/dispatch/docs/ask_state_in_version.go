package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (v latestVersionRow) reading() *versionReading {
	return &versionReading{Stored: v.stored()}
}

func (v latestVersionRow) holds(rendering string) bool {
	return v.reading().holds(rendering)
}

// kept for one release: stored-ask-state
func (r *versionReading) owesAskState(ctx context.Context, tx pgx.Tx, artifactID, rendering string) (bool, error) {
	if r.holdsWithAskState(rendering) {
		return false, nil
	}
	if r.Admit() != nil {
		return true, nil
	}
	tree, err := pmdoc.ParseRendering(r.Text)
	if err != nil {
		return true, nil
	}
	nodes, distinct := askNodes(tree)
	if !distinct {
		return true, nil
	}
	current, err := readVersionAsks(ctx, tx, artifactID, nodes)
	return len(current.changedSince(nodes)) > 0, err
}

func readAsksOfNodes(ctx context.Context, q store.Queryer, artifactID string, nodes map[string]*pmdoc.Node) (read versionAsks, err error) {
	if tx, inside := q.(pgx.Tx); inside {
		return readVersionAsks(ctx, tx, artifactID, nodes)
	}
	pool, pooled := q.(*store.Pool)
	if !pooled {
		return versionAsks{}, fmt.Errorf("read the questions of %s: %T is neither a transaction nor the pool", artifactID, q)
	}
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		read, err = readVersionAsks(ctx, tx, artifactID, nodes)
		return err
	})
	return read, err
}

func (s *Service) askIsOpen(ctx context.Context, artifactID string) func(ask *pmdoc.Node) (bool, error) {
	return func(ask *pmdoc.Node) (bool, error) {
		read, err := readAsksOfNodes(ctx, s.queryFrom(ctx), artifactID, map[string]*pmdoc.Node{ask.ID(): ask})
		if err != nil {
			return false, err
		}
		if stored, held := read.rows[ask.ID()]; held {
			return stored.State == asks.StateOpen, nil
		}
		source, copied := read.sources[ask.ID()]
		return !copied || source.ask.State == asks.StateOpen, nil
	}
}

// kept for one release: stored-ask-state
func (shown versionAsks) changedSince(nodes map[string]*pmdoc.Node) map[string]bool {
	var changed map[string]bool
	for id, node := range nodes {
		ask, held := shown.rows[id]
		document := ""
		if !held {
			source, copied := shown.sources[id]
			if !copied {
				continue
			}
			ask, document = source.ask, source.document
		}
		recorded := attributesOf(node)
		withoutUnkeptAskAttributes(recorded)
		moved := document != "" || ask.State != asks.StateOpen
		if holdsKeptAskAttribute(recorded) {
			moved = !showsItsAsksState(recorded, ask, onItsNode(ask, shown.answers), document)
		}
		if moved {
			if changed == nil {
				changed = map[string]bool{}
			}
			changed[id] = true
		}
	}
	return changed
}
