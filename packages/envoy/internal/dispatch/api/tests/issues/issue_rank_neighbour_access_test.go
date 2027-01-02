//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const rankNeighbourRead = "select n.key, n.project_key, n.rank, n.created_at from issues n"
const rankNeighbourCheck = "select count(*) from issues n cross join writer"

type holdRankNeighbourRead struct {
	mu         sync.Mutex
	before     func()
	neighbours int
	atNeighbor int
	checked    int
	pairReads  int
}

func (h *holdRankNeighbourRead) arm(before func(), atNeighbor int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.before, h.neighbours, h.atNeighbor, h.checked = before, 0, atNeighbor, 0
}

func (h *holdRankNeighbourRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	before := h.before
	if strings.Contains(data.SQL, rankNeighbourCheck) {
		h.checked++
	}
	if strings.Contains(data.SQL, rankNeighbourRead) {
		h.neighbours++
		if keys, ok := data.Args[0].([]string); ok && len(keys) == 2 {
			h.pairReads++
		}
	}
	fire := before != nil && (h.atNeighbor == 0 && strings.Contains(data.SQL, rankNeighbourCheck) ||
		h.atNeighbor > 0 && h.neighbours == h.atNeighbor)
	if fire {
		h.before = nil
	}
	h.mu.Unlock()
	if fire {
		before()
	}
	return ctx
}

func (h *holdRankNeighbourRead) checkedNeighbours() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.checked
}

func (*holdRankNeighbourRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestARankMoveReadsItsNeighbourWithTheAccessOfItsTransaction revokes VAULT at the neighbour
// statement of the plan or allocation. The move must answer as a move beside an unknown issue
// and keep its rank. With access, an ordinary move lands and unordered neighbours are refused.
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
				if resp.Code == http.StatusOK {
					return resp.Code, "", ""
				}
				code, text := testserver.RefusalOf(t, resp)
				return resp.Code, code, text
			}
			rank := func() string {
				var rank string
				if err := database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, open[0]).Scan(&rank); err != nil {
					t.Fatalf("read the rank of %s: %v", open[0], err)
				}
				return rank
			}
			unknownStatus, unknownCode, unknownDetail := move(map[string]string{"before": "VAULT-999"})
			if unknownStatus != http.StatusBadRequest || unknownCode != "RANK_INPUT" || unknownDetail != "rank neighbor does not exist" {
				t.Fatalf("a move above VAULT-999 answers %d %s %q, want 400 RANK_INPUT rank neighbor does not exist", unknownStatus, unknownCode, unknownDetail)
			}
			neighbours := map[string]string{"before": vault[0]}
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
			probe.arm(hold, max(1, tc.atNeighbor))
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

func TestARankMoveChecksAccessBeforeRejectingAnInvalidBeforeNeighbour(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"blank", "self"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			probe := &holdRankNeighbourRead{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			moved := apitest.CreateListedIssues(t, handler, "OPEN", 1)[0]
			after := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			before := " \t "
			if form == "self" {
				before = moved
			}
			patch := func(after string) map[string]any {
				return map[string]any{"rank": map[string]string{"after": after, "before": before}}
			}
			requireRankPatchRefusal(t, handler, moved, patch(after), http.StatusBadRequest, "RANK_INPUT", "rank neighbor must name another issue")
			requireRankPatchRefusal(t, handler, moved, patch("VAULT-999"), http.StatusBadRequest, "RANK_INPUT", "rank neighbor does not exist")
			revoked := false
			probe.arm(func() {
				testserver.MakeMessageProjectPrivate(t, deps)
				revoked = true
			}, 0)
			requireRankPatchRefusal(t, handler, moved, patch(after), http.StatusBadRequest, "RANK_INPUT", "rank neighbor does not exist")
			if !revoked {
				t.Fatal("the request never reached the access check for its named neighbor")
			}
		})
	}
}

func TestARankMoveChecksRevokedAccessAfterItsLastRetry(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"visible", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			probe := &holdRankNeighbourRead{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			open := apitest.CreateListedIssues(t, handler, "OPEN", 2)
			after := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			for key, rank := range map[string]string{open[0]: "U", open[1]: "M", after: "F"} {
				apitest.SeedExec(t, database, "set the rank of "+key, `update issues set rank = $2 where key = $1`, key, rank)
			}
			attempt := 0
			revoked := false
			setBeforeRank := func(rank string) {
				apitest.SeedChange(t, database, "change the rank of the named before neighbor",
					`update issues set rank = $2 where key = $1`, open[1], rank)
			}
			var makeUnordered func()
			makeUnordered = func() {
				setBeforeRank("C")
				attempt++
				if attempt < 3 {
					probe.arm(func() {
						setBeforeRank("M")
						probe.arm(makeUnordered, 1)
					}, 1)
				} else if mode == "revoked" {
					probe.arm(func() {
						testserver.MakeMessageProjectPrivate(t, deps)
						revoked = true
					}, 0)
				}
			}
			probe.arm(makeUnordered, 2)
			patch := map[string]any{"rank": map[string]string{"after": after, "before": open[1]}}
			if mode == "revoked" {
				requireRankPatchRefusal(t, handler, open[0], patch, http.StatusBadRequest, "RANK_INPUT", "rank neighbor does not exist")
			} else {
				requireRankPatchRefusal(t, handler, open[0], patch, http.StatusConflict, "RANK_CONTENDED", "the issues around this move kept changing while it ran; nothing changed, so retry")
			}
			if attempt != 3 {
				t.Fatalf("the request reached %d allocation reads, want 3", attempt)
			}
			if probe.pairReads != 6 {
				t.Fatalf("planning and allocating used %d paired neighbor reads, want 6", probe.pairReads)
			}
			if mode == "revoked" && !revoked {
				t.Fatal("the request never checked the neighbours after its last retry")
			}
			var rank string
			if err := database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, open[0]).Scan(&rank); err != nil || rank != "U" {
				t.Fatalf("the refused move left rank %q, want U: %v", rank, err)
			}
		})
	}
}

func TestARankPlanChecksRevokedAccessBeforeAStaleSequence(t *testing.T) {
	t.Parallel()
	probe := &holdRankNeighbourRead{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
	moved := apitest.CreateListedIssues(t, handler, "OPEN", 1)[0]
	neighbour := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	var sequence int64
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, moved).Scan(&sequence); err != nil {
		t.Fatalf("read the sequence before changing %s: %v", moved, err)
	}
	apitest.WantStatus(t, "advance the issue sequence", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+moved, map[string]any{"title": "A newer title"}, "alice"), http.StatusOK)
	patch := map[string]any{"expected_sequence": sequence, "rank": map[string]string{"after": neighbour}}
	requireRankPatchRefusal(t, handler, moved, patch, http.StatusConflict, "ISSUE_CHANGED", "the issue changed since the sequence you read")
	revoked := false
	probe.arm(func() {
		testserver.MakeMessageProjectPrivate(t, deps)
		revoked = true
	}, 0)
	requireRankPatchRefusal(t, handler, moved, patch, http.StatusBadRequest, "RANK_INPUT", "rank neighbor does not exist")
	if checked := probe.checkedNeighbours(); !revoked || checked != 1 {
		t.Fatalf("the plan reached revocation %t and made %d live neighbor checks, want true and 1", revoked, checked)
	}
}

func TestARankMoveChecksRevokedAccessBeforeRejectingALockedSequence(t *testing.T) {
	t.Parallel()
	var afterLock func()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		AfterIssueLoad: func(context.Context, string) {
			if afterLock != nil {
				afterLock()
			}
		},
	})
	moved := apitest.CreateListedIssues(t, handler, "OPEN", 1)[0]
	neighbour := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	var sequence int64
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, moved).Scan(&sequence); err != nil {
		t.Fatalf("read the sequence before changing %s: %v", moved, err)
	}
	apitest.WantStatus(t, "advance the issue sequence", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+moved, map[string]any{"title": "A newer title"}, "alice"), http.StatusOK)
	patch := map[string]any{"expected_sequence": sequence, "rank": map[string]string{"after": neighbour}}
	requireRankPatchRefusal(t, handler, moved, patch, http.StatusConflict, "ISSUE_CHANGED", "the issue changed since the sequence you read")
	revoked := false
	afterLock = func() {
		testserver.MakeMessageProjectPrivate(t, deps)
		revoked = true
	}
	requireRankPatchRefusal(t, handler, moved, patch, http.StatusBadRequest, "RANK_INPUT", "rank neighbor does not exist")
	if !revoked {
		t.Fatal("the write never loaded the locked issue")
	}
}

func requireRankPatchRefusal(t *testing.T, handler http.Handler, moved string, patch map[string]any, status int, code, message string) {
	t.Helper()
	resp := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, patch, "bob")
	if resp.Code != status {
		t.Fatalf("PATCH %s with %v: status %d, want %d: %s", moved, patch, resp.Code, status, resp.Body.String())
	}
	if got, detail := testserver.RefusalOf(t, resp); got != code || detail != message {
		t.Fatalf("PATCH %s with %v: %s %q, want %s %q", moved, patch, got, detail, code, message)
	}
}
