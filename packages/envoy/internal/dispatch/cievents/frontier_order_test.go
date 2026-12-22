package cievents

import (
	"iter"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

const frontierOrderRepo = "owner/repo"

type frontierOrderRequest struct {
	object lanerepair.Object
	need   string
	reason string
}

func frontierOrderRun(id int64, head string) lanerepair.Object {
	return lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: frontierOrderRepo, HeadSHA: head, ID: id}
}

func frontierOrderRow(o lanerepair.Object, need, due int, neverRead, canHold bool) owed {
	return owed{object: o, need: need, due: time.Unix(int64(due), 0).UTC(), neverRead: neverRead, canHold: canHold, requests: 1}
}

// Assert against literal requests, and check those literals against the old pass. A page
// contains dueNeeds rows after its eligibility predicates, but before object and head winners.
func TestFrontierOrderSelectedRequests(t *testing.T) {
	later := frontierOrderRun(11, "later-head")
	later.Repo = "Owner/Repo"
	earlier := frontierOrderRun(11, "earlier-head")
	other := frontierOrderRun(12, "other-head")
	quietLoser := frontierOrderRun(20, "quiet-head")
	quietTwo := frontierOrderRun(2, "quiet-head")
	quietTen := frontierOrderRun(10, "quiet-head")
	statusA := lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: frontierOrderRepo, HeadSHA: "status-head", Name: "a"}
	statusZ := lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: frontierOrderRepo, HeadSHA: "status-head", Name: "Z"}
	listed := lanerepair.Object{Kind: lanerepair.SuiteRuns, Repo: frontierOrderRepo, HeadSHA: "listed-head", ID: 60, Attempt: 2}
	listing := frontierOrderRow(listed, 3, 2, true, false)
	listing.requests = 3
	receiptListing := listing
	receiptListing.requests = 2
	receipt := frontierOrderRun(51, "receipt-head")
	receiptOldHead := frontierOrderRun(51, "old-head")
	cheap := frontierOrderRun(52, "cheap-head")
	tail := frontierOrderRun(53, "tail-head")

	for _, tt := range []struct {
		name   string
		pages  [][]owed
		debts  map[lanerepair.Object]receiptDebt
		budget int
		want   []frontierOrderRequest
	}{
		{
			// Priority keeps need 4 because it is never-read, even though need 5 is due earlier.
			name: "earliest_due_object_reason_before_pass_priority",
			pages: [][]owed{{
				frontierOrderRow(later, 4, 3, true, false),
				frontierOrderRow(other, 4, 4, true, false),
				frontierOrderRow(earlier, 5, 2, false, false),
			}},
			budget: 2,
			want: []frontierOrderRequest{
				{other, "4", contracts.RepairUnresolved},
				{earlier, "5", contracts.RepairBodyOmitted},
			},
		},
		{
			// The oldest, never-read run cannot hold settlement. Among the two that can,
			// the printed key with ID 10 sorts before ID 2, despite the numeric order.
			name: "quiet_head_prefers_can_hold_then_bytewise_key",
			pages: [][]owed{{
				frontierOrderRow(quietLoser, 9, 1, true, false),
				frontierOrderRow(quietTwo, 9, 2, false, true),
				frontierOrderRow(quietTen, 9, 2, false, true),
			}},
			budget: 3,
			want:   []frontierOrderRequest{{quietTen, "9", contracts.RepairOverdue}},
		},
		{
			// A case-folding collation puts a before Z; bytewise order does not. Both
			// status names have ID zero at the same head and must retain distinct keys.
			name: "pass_ties_use_bytewise_status_context",
			pages: [][]owed{{frontierOrderRow(statusA, 5, 1, true, false), frontierOrderRow(statusZ, 5, 1, true, false)}},
			budget: 2,
			want: []frontierOrderRequest{
				{statusZ, "5", contracts.RepairBodyOmitted},
				{statusA, "5", contracts.RepairBodyOmitted},
			},
		},
		{
			// An already-claimed receipt covers the earlier need 5 at the later head.
			// dueNeeds omits it, not the newer need 4 at the other head for the same ID.
			// There is no new receipt read. A raw-page limit loses the alternate reason.
			name: "receipt_filtered_reason_leaves_alternate_on_next_page",
			pages: [][]owed{
				{frontierOrderRow(other, 4, 1, true, false)},
				{frontierOrderRow(earlier, 4, 2, true, false)},
			},
			budget: 2,
			want: []frontierOrderRequest{
				{other, "4", contracts.RepairUnresolved},
				{earlier, "4", contracts.RepairUnresolved},
			},
		},
		{
			// The entire second page loses to winners already seen. Advancing past it
			// is still necessary to find the winner on page three.
			name: "duplicate_only_page_does_not_end_walk",
			pages: [][]owed{
				{frontierOrderRow(earlier, 4, 1, true, false), frontierOrderRow(quietTen, 9, 2, true, true)},
				{frontierOrderRow(later, 5, 3, true, false), frontierOrderRow(quietLoser, 9, 4, true, false)},
				{frontierOrderRow(tail, 4, 5, true, false)},
			},
			budget: 3,
			want: []frontierOrderRequest{
				{earlier, "4", contracts.RepairUnresolved},
				{quietTen, "9", contracts.RepairOverdue},
				{tail, "4", contracts.RepairUnresolved},
			},
		},
		{
			// The listing cannot fit in the remaining two requests. The later cheap
			// request cannot pass it even though that request would fit.
			name: "oversize_listing_ends_budget_prefix",
			pages: [][]owed{{frontierOrderRow(other, 4, 1, true, false), listing, frontierOrderRow(tail, 4, 3, true, false)}},
			budget: 3,
			want:   []frontierOrderRequest{{other, "4", contracts.RepairUnresolved}},
		},
		{
			// The receipt reserves one request and wins the send for ID 51. Its old-head
			// ordinary winner still takes a slot in the prefix before being skipped:
			// otherwise the two-request listing would now fit, changing the pass.
			name: "receipt_reserves_budget_but_skip_does_not_backfill_prefix",
			pages: [][]owed{{
				frontierOrderRow(receiptOldHead, 5, 1, true, false),
				frontierOrderRow(cheap, 4, 1, true, false),
				receiptListing,
				frontierOrderRow(tail, 4, 3, true, false),
			}},
			debts:  map[lanerepair.Object]receiptDebt{owed{object: receipt}.key(): {object: receipt}},
			budget: 4,
			want: []frontierOrderRequest{
				{receipt, "11", contracts.RepairOverdue},
				{cheap, "4", contracts.RepairUnresolved},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := frontierOrderLegacyRequests(tt.pages, tt.debts, tt.budget); !slices.Equal(got, tt.want) {
				t.Fatalf("legacy request order = %+v, want %+v", got, tt.want)
			}
			var got []frontierOrderRequest
			if frontierSQLRed("order") {
				got = frontierOrderWrongRequests(slices.Values(tt.pages), tt.debts, tt.budget)
			} else {
				got = frontierOrderProductRequests(t, tt.pages, tt.debts, tt.budget)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("frontier request order = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func frontierOrderLegacyRequests(pages [][]owed, debts map[lanerepair.Object]receiptDebt, budget int) []frontierOrderRequest {
	return frontierOrderRequests(withinBudget(choose(slices.Concat(pages...)), budget-len(debts)), debts)
}

// The red control picks the first eligible row and stops after one raw page.
func frontierOrderWrongRequests(pages iter.Seq[[]owed], debts map[lanerepair.Object]receiptDebt, budget int) []frontierOrderRequest {
	seen := make(map[lanerepair.Object]bool)
	quiet := make(map[[2]string]bool)
	var candidates []owed
	for page := range pages {
		for _, n := range page {
			key := n.key()
			if _, skip := debts[key]; skip || seen[key] {
				continue
			}
			seen[key] = true
			if n.need == 9 {
				head := [2]string{key.Repo, n.object.HeadSHA}
				if quiet[head] {
					continue
				}
				quiet[head] = true
			}
			candidates = append(candidates, n)
		}
		break
	}
	return frontierOrderRequests(withinBudget(choose(candidates), budget-len(debts)), debts)
}

// Seed the materialized reasons directly here: the SQL fixtures test their projection
// from facts. Read one winner per keyset page to exercise the real cursor and prefix.
func frontierOrderProductRequests(t *testing.T, pages [][]owed, debts map[lanerepair.Object]receiptDebt, budget int) []frontierOrderRequest {
	t.Helper()
	w := newWorld(t)
	seen := make(map[[2]string]bool)
	for _, n := range slices.Concat(pages...) {
		head := [2]string{n.key().Repo, n.object.HeadSHA}
		if !seen[head] {
			w.openHead(head[0], len(seen)+1, head[1])
			seen[head] = true
		}
	}
	frontierSQLPrepare(t, w, DefaultWaits, time.Unix(60, 0))
	tx := frontierSQLBegin(t, w, "")
	for _, n := range slices.Concat(pages...) {
		o := n.object
		frontierSQLExec(t, tx, `insert into ci_repair_frontier (kind, object_id, object_name, repo, head_sha, suite_id,
			attempt, need, origin, can_hold, requests, retry, due, ready_at, live)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $9, $9, true)`,
			o.Kind, o.ID, o.Name, o.Repo, o.HeadSHA, n.suiteID, o.Attempt, n.need, n.due, n.canHold, n.requests, !n.neverRead)
	}
	at := time.Unix(60, 0).UTC()
	f := frontierSnapshot{tx, at, at}
	chosen, _, err := f.prefix(t.Context(), budget-len(debts), 1)
	if err != nil {
		t.Fatal(err)
	}
	frontierSQLCommit(t, tx)
	return frontierOrderRequests(chosen, debts)
}

// Project the selected reads to what the pass sends. Fixtures use at most one proved receipt
// because readDue does not order receipts within their priority group.
func frontierOrderRequests(prefix []owed, debts map[lanerepair.Object]receiptDebt) []frontierOrderRequest {
	var requests []frontierOrderRequest
	for _, debt := range debts {
		requests = append(requests, frontierOrderRequest{debt.object, receiptNeed, contracts.RepairOverdue})
	}
	for _, n := range prefix {
		if _, skip := debts[n.key()]; skip {
			continue
		}
		reason, ok := reasons[n.need]
		if !ok {
			reason = contracts.RepairOverdue
		}
		requests = append(requests, frontierOrderRequest{n.object, strconv.Itoa(n.need), reason})
	}
	return requests
}
