//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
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
	neighbours int
	atNeighbor int
}

func (h *holdRankNeighbourRead) arm(before func(), atNeighbor int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.before, h.resolve, h.neighbours, h.atNeighbor = before, 0, 0, atNeighbor
}

func (h *holdRankNeighbourRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	before := h.before
	if before != nil && strings.Contains(data.SQL, access.VisibleProjectsSQL) {
		h.resolve++
	}
	if before != nil && strings.Contains(data.SQL, rankNeighbourRead) {
		h.neighbours++
	}
	fire := before != nil && (h.atNeighbor == 0 && (h.resolve > 1 || h.neighbours > 0) || h.atNeighbor > 0 && h.neighbours == h.atNeighbor)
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

// TestARankMoveReadsItsNeighbourWithTheAccessOfItsTransaction moves an issue of OPEN among issues of
// VAULT as bob, and makes VAULT private after the request read what bob sees: at the next read of what
// he sees or else at the read of a neighbour; at the neighbour read of the allocation, after his write
// transaction read what he sees; or, for a move between two neighbours out of order, at the first
// neighbour read of the plan. The move is then refused as a move beside an issue no one holds, with the
// status, code and text of a move above VAULT-999, and the moved issue keeps its rank. Without the
// change of access the move lands, or the move out of order answers that its neighbours are not ordered.
func TestARankMoveReadsItsNeighbourWithTheAccessOfItsTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		revoked    bool
		atNeighbor int
		unordered  bool
	}{
		{name: "a neighbour its mover still sees"},
		{name: "a neighbour of a project made private", revoked: true},
		{name: "a neighbour its mover still sees at the allocation", atNeighbor: 2},
		{name: "a neighbour of a project made private at the allocation", revoked: true, atNeighbor: 2},
		{name: "neighbours out of order of a project made private at the plan", revoked: true, atNeighbor: 1, unordered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &holdRankNeighbourRead{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			open := apitest.CreateListedIssues(t, handler, "OPEN", 2)
			vault := apitest.CreateListedIssues(t, handler, "VAULT", 2)
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			move := func(neighbours map[string]string) (int, string, string) {
				resp := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+open[0], map[string]any{"rank": neighbours}, "bob")
				var problem struct {
					Detail string `json:"detail"`
				}
				if resp.Code != http.StatusOK {
					if err := json.Unmarshal(resp.Body.Bytes(), &problem); err != nil {
						t.Fatalf("decode the refusal %s: %v", resp.Body.String(), err)
					}
				}
				return resp.Code, apitest.ResponseCode(t, resp), problem.Detail
			}
			rank := func() string {
				var rank string
				if err := database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, open[0]).Scan(&rank); err != nil {
					t.Fatalf("read the rank of %s: %v", open[0], err)
				}
				return rank
			}
			unknownStatus, unknownCode, unknownDetail := move(map[string]string{"before": "VAULT-999"})
			if unknownStatus != http.StatusBadRequest || unknownDetail != "rank neighbor does not exist" {
				t.Fatalf("a move above VAULT-999 answers %d %s %q, want 400 rank neighbor does not exist", unknownStatus, unknownCode, unknownDetail)
			}
			neighbours := map[string]string{"before": vault[1]}
			if tc.unordered {
				neighbours = map[string]string{"after": vault[1], "before": vault[0]}
				if status, code, detail := move(neighbours); status != http.StatusBadRequest || detail != "rank neighbors are not ordered" {
					t.Fatalf("the move of %s between %v answers %d %s %q, want 400 rank neighbors are not ordered", open[0], neighbours, status, code, detail)
				}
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
			status, code, detail := move(neighbours)
			if !held {
				t.Fatalf("the move of %s beside %v never reached the read it waits for", open[0], neighbours)
			}
			if !tc.revoked {
				if status != http.StatusOK || rank() == before {
					t.Errorf("the move of %s beside %v answers %d %s %q and leaves its rank %q, want 200 and a new rank", open[0], neighbours, status, code, detail, before)
				}
				return
			}
			if status != unknownStatus || code != unknownCode || detail != unknownDetail {
				t.Errorf("the move of %s beside %v of a project made private answers %d %s %q, want the refusal of a move above VAULT-999: %d %s %q",
					open[0], neighbours, status, code, detail, unknownStatus, unknownCode, unknownDetail)
			}
			if after := rank(); after != before {
				t.Errorf("the refused move of %s gives it the rank %q, want its rank %q", open[0], after, before)
			}
		})
	}
}
