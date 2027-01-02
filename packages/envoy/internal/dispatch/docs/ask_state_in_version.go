package docs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// answerCommitSlack is how long before its time a version can lack an answer that was given: the version takes its text
// before the transaction of the answer commits.
const answerCommitSlack = time.Minute

// savedText is the text of a version as it is stored, with the time of the version.
type savedText struct {
	versionRendering
	at time.Time
}

// holds says that the version holds rendering, a text of its document.
func (v latestVersionRow) holds(ctx context.Context, q store.Queryer, artifactID, rendering string) (bool, error) {
	saved := savedText{versionRendering: versionRendering{markdown: v.markdown, stamp: v.rendererVersion, declared: v.schemaVersion}, at: v.CreatedAt}
	return saved.holdsText(ctx, q, artifactID, rendering, saved.same)
}

// same says that stored, a text of the renderer that wrote the version, reads as rendering.
func (v versionRendering) same(stored, rendering string) bool {
	return holdsRendering(stored, v.stamp, v.declared, rendering)
}

func (v versionRendering) sameUnder(schema pmdoc.Schema) func(stored, rendering string) bool {
	return func(stored, rendering string) bool {
		return holdsRenderingUnder(schema, stored, v.stamp, v.declared, v.digest, rendering)
	}
}

// holdsText compares rendering with the text of the version by same. A text that differs in nothing but the state of
// its questions counts as held, unless a question changed its state after the version was saved.
func (v savedText) holdsText(ctx context.Context, q store.Queryer, artifactID, rendering string, same func(stored, rendering string) bool) (bool, error) {
	if same(v.markdown, rendering) {
		return true, nil
	}
	if !sameBesideAskState(v.markdown, rendering, same) {
		return false, nil
	}
	// kept for one release: stored-ask-state
	changed, err := v.askStateChanged(ctx, q, artifactID)
	return !changed, err
}

// sameBesideAskState compares two texts without the state that Dispatch writes into the opening line of a question: the
// state is the question's own, and not every version holds it.
func sameBesideAskState(stored, rendering string, same func(stored, rendering string) bool) bool {
	bareStored, bareRendering := pmdoc.WithoutAskState(stored), pmdoc.WithoutAskState(rendering)
	return (bareStored != stored || bareRendering != rendering) && same(bareStored, bareRendering)
}

// kept for one release: stored-ask-state
func (v savedText) askStateChanged(ctx context.Context, q store.Queryer, artifactID string) (changed bool, err error) {
	if pmdoc.AdmitDeclared(v.declared, v.markdown) != nil {
		return true, nil
	}
	tree, err := pmdoc.ParseRendering(v.markdown)
	if err != nil {
		return true, nil
	}
	nodes, distinct := askNodes(tree)
	if !distinct {
		return true, nil
	}
	current, err := readAsksOfNodes(ctx, q, artifactID, nodes)
	return len(current.changedSince(nodes, v.at)) > 0, err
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

// askIsOpen answers, for a question of a document, whether the stored question is open. A question that Dispatch has
// not stored yet is.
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

// changedSince is the questions of a version's nodes whose state changed after the version was saved at at. Where the
// version records a state, that state says so. Where it records none, the time of the answer does. A copy takes the
// state of its source in a save of its own, at any time after the answer, so a copy without one counts as changed.
//
// kept for one release: stored-ask-state
func (shown versionAsks) changedSince(nodes map[string]*pmdoc.Node, at time.Time) map[string]bool {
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
		moved := document != "" || endedAfter(ask, at.Add(-answerCommitSlack))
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

// kept for one release: stored-ask-state
func endedAfter(ask asks.Ask, at time.Time) bool {
	switch {
	case ask.Answer != nil:
		return ask.Answer.At.After(at)
	case ask.Resolution != nil:
		return ask.Resolution.At.After(at)
	}
	return false
}
