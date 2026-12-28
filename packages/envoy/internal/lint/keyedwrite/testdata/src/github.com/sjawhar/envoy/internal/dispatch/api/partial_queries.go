package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"
)

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/partial-queries", Handler: (*server).partialQueries})

type partialRead struct{ conditions string }

func (p partialRead) prefix() string { return "update notes set seen = true" }

func (p partialRead) clause() string { return p.conditions }

func partialPrefix() string { return "update notes set seen = true" }

func seenNotes(statement string) string { return statement + " where seen" }

func (s *server) partialQueries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := partialRead{conditions: r.Header.Get("q")}
	_ = s.pool.Query(ctx, p.prefix()+" where id = $1")
	joined := p.prefix() + " where id = $1"
	_ = s.pool.Query(ctx, joined)
	plain := partialPrefix() + " where id = $1"
	_ = s.pool.Query(ctx, plain)
	alone := p.prefix()
	_ = s.pool.Query(ctx, alone)
	blank := "\n\t" + p.prefix() + " where id = $1"
	_ = s.pool.Query(ctx, blank)
	_ = s.pool.Query(ctx, seenNotes(p.prefix()))
	verb := "select id from notes"
	if p.conditions != "" {
		verb = p.prefix()
	}
	either := verb + " where id = $1"
	_ = s.pool.Query(ctx, either)
	filtered := "select id from notes where " + p.clause() + " order by id"
	_ = s.pool.Query(ctx, filtered)
	grouped := "select id from notes where " + (p.clause() + " and seen")
	_ = s.pool.Query(ctx, grouped)
	var batch pgx.Batch
	batch.Queue(p.prefix() + " where id = $1")
	_ = s.pool.SendBatchInOneTrip(ctx, &batch)
	moved := "\nWITH incoming as (select 1) " + p.prefix()
	_ = s.pool.Query(ctx, moved)
	joinedTail := seenNotes("with incoming as (select 1) " + p.clause())
	_ = s.pool.Query(ctx, joinedTail)
	whole := "with incoming as (select 1) " + partialPrefix()
	_ = s.pool.Query(ctx, whole)
	read := "with incoming as (select 1) select id from notes"
	_ = s.pool.Query(ctx, read)
}
