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

func (v latestVersionRow) holds(rendering string) bool {
	return versionRendering{markdown: v.markdown, stamp: v.rendererVersion, declared: v.schemaVersion}.holdsText(rendering)
}

func (v versionRendering) holdsText(rendering string) bool {
	return sameBesideAskState(v.markdown, rendering, v.same)
}

func (v versionRendering) holdsTextUnder(schema pmdoc.Schema, rendering string) bool {
	return sameBesideAskState(v.markdown, rendering, func(stored, rendering string) bool {
		return holdsRenderingUnder(schema, stored, v.stamp, v.declared, v.digest, rendering)
	})
}

func (v versionRendering) same(stored, rendering string) bool {
	return holdsRendering(stored, v.stamp, v.declared, rendering)
}

func sameBesideAskState(stored, rendering string, same func(stored, rendering string) bool) bool {
	if same(stored, rendering) {
		return true
	}
	bareStored, bareRendering := pmdoc.WithoutAskState(stored), pmdoc.WithoutAskState(rendering)
	return (bareStored != stored || bareRendering != rendering) && same(bareStored, bareRendering)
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

func endedAfter(ask asks.Ask, at time.Time) bool {
	switch {
	case ask.Answer != nil:
		return ask.Answer.At.After(at)
	case ask.Resolution != nil:
		return ask.Resolution.At.After(at)
	}
	return false
}
