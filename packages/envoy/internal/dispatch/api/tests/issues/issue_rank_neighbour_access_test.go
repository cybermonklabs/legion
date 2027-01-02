//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const rankNeighbourRead = "select n.key, n.project_key, n.rank, n.created_at from issues n"

type holdRankNeighbourRead struct {
	mu         sync.Mutex
	before     func()
	resolve    int
	atNeighbor bool
}

func (h *holdRankNeighbourRead) arm(before func(), atNeighbor bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.before, h.resolve, h.atNeighbor = before, 0, atNeighbor
}

func (h *holdRankNeighbourRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	before := h.before
	if before != nil && strings.Contains(data.SQL, access.VisibleProjectsSQL) {
		h.resolve++
	}
	fire := before != nil && ((h.resolve > 1 && !h.atNeighbor) || strings.Contains(data.SQL, rankNeighbourRead))
	if fire {
		h.before = nil
	}
	h.mu.Unlock()
	if fire {
		before()
	}
	return ctx
}

func (*holdRankNeighbourRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestARankMoveReadsItsNeighbourWithTheAccessOfItsTransaction moves an issue of OPEN above an issue
// of VAULT as bob, and makes VAULT private after the request read what bob sees: at the next read of
// what he sees, or else at the read of the neighbour, and, in the cases at the neighbour read, after
// the write transaction read what he sees. The move is then refused as a move above an issue no one
// holds, and the moved issue keeps its rank. Without the change of access the move lands.
func TestARankMoveReadsItsNeighbourWithTheAccessOfItsTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		revoked    bool
		atNeighbor bool
	}{
		{name: "a neighbour its mover still sees"},
		{name: "a neighbour of a project made private", revoked: true},
		{name: "a neighbour its mover still sees at the neighbour read", atNeighbor: true},
		{name: "a neighbour of a project made private at the neighbour read", revoked: true, atNeighbor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &holdRankNeighbourRead{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			open := apitest.CreateListedIssues(t, handler, "OPEN", 2)
			vault := apitest.CreateListedIssues(t, handler, "VAULT", 2)
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			move := func(neighbour string) (int, string, string) {
				resp := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+open[0], map[string]any{
					"rank": map[string]string{"before": neighbour},
				}, "bob")
				return resp.Code, apitest.ResponseCode(t, resp), resp.Body.String()
			}
			rank := func() string {
				var rank string
				if err := database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, open[0]).Scan(&rank); err != nil {
					t.Fatalf("read the rank of %s: %v", open[0], err)
				}
				return rank
			}
			unknownStatus, unknownCode, unknownBody := move("VAULT-999")
			if unknownStatus != http.StatusBadRequest || !strings.Contains(unknownBody, "rank neighbor does not exist") {
				t.Fatalf("a move above VAULT-999 answers %d %s, want 400 rank neighbor does not exist", unknownStatus, unknownBody)
			}
			before := rank()
			held := false
			hold := func() {
				held = true
				if tc.revoked {
					testserver.MakeMessageProjectPrivate(t, deps)
				}
			}
			probe.arm(hold, tc.atNeighbor)
			status, code, body := move(vault[1])
			if !held {
				t.Fatalf("the move of %s above %s read neither what bob sees again nor its neighbour", open[0], vault[1])
			}
			if !tc.revoked {
				if status != http.StatusOK || rank() == before {
					t.Errorf("the move of %s above %s answers %d %s and leaves its rank %q, want 200 and a new rank", open[0], vault[1], status, body, before)
				}
				return
			}
			if status != unknownStatus || code != unknownCode || !strings.Contains(body, "rank neighbor does not exist") {
				t.Errorf("the move of %s above %s of a project made private answers %d %s %s, want the refusal of a move above VAULT-999: %d %s %s",
					open[0], vault[1], status, code, body, unknownStatus, unknownCode, unknownBody)
			}
			if after := rank(); after != before {
				t.Errorf("the refused move of %s gives it the rank %q, want its rank %q", open[0], after, before)
			}
		})
	}
}
