package mergewindow_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/modelreplay"
)

// The model's files: the scripted runs and the conflict-only sample beside this test, the model's own
// full sample, and the model's saved race. Main paths are relative to the repository root, as
// modelreplay.RunOptions takes them; the race is read from this package's directory. modelStartModule is the
// scripted run of the model's start alone, whose rank control the saved race takes (modelStartControl).
const (
	modelScenarioDir = "packages/envoy/internal/dispatch/mergewindow/testdata/"
	modelChecksFile  = "tests/models/merge-window/merge_window_checks.qnt"
	modelRacePath    = "../../../../../tests/models/merge-window/traces/accepted-race.itf.json"
	modelStartModule = "modelStart"
)

// Each replay module has its own source file, so Quint parses only the instance it runs.
var modelScenarioFiles = map[string]string{
	"conflictOnlyWindow":           modelScenarioDir + "conflict_only_window.qnt",
	"modelStart":                   modelScenarioDir + "model_start.qnt",
	"staleStackRead":               modelScenarioDir + "stale_stack_read.qnt",
	"tiedTopsAtSharedHead":         modelScenarioDir + "tied_tops_at_shared_head.qnt",
	"sharedHeadStackJoin":          modelScenarioDir + "shared_head_stack_join.qnt",
	"tiedTopsInAStack":             modelScenarioDir + "tied_tops_in_a_stack.qnt",
	"creationBeforeKey":            modelScenarioDir + "creation_before_key.qnt",
	"failedHolderCheck":            modelScenarioDir + "failed_holder_check.qnt",
	"queuedEntry":                  modelScenarioDir + "queued_entry.qnt",
	"queuedAliasHeld":              modelScenarioDir + "queued_alias_held.qnt",
	"issueReadRefused":             modelScenarioDir + "issue_read_refused.qnt",
	"checksReadRefused":            modelScenarioDir + "checks_read_refused.qnt",
	"reviewsReadRefused":           modelScenarioDir + "reviews_read_refused.qnt",
	"conflictAnswerRefused":        modelScenarioDir + "conflict_answer_refused.qnt",
	"sharedHeadOwnUnreadChecks":    modelScenarioDir + "shared_head_own_unread_checks.qnt",
	"sharedHeadOwnUnreadRank":      modelScenarioDir + "shared_head_own_unread_rank.qnt",
	"boardBeforePriority":          modelScenarioDir + "board_before_priority.qnt",
	"boardOrderInProject":          modelScenarioDir + "board_order_in_project.qnt",
	"crossProjectRankGap":          modelScenarioDir + "cross_project_rank_gap.qnt",
	"blockedByRaised":              modelScenarioDir + "blocked_by_raised.qnt",
	"readGapRecovery":              modelScenarioDir + "read_gap_recovery.qnt",
	"neverReadRecovery":            modelScenarioDir + "never_read_recovery.qnt",
	"capLayerWait":                 modelScenarioDir + "cap_layer_wait.qnt",
	"baseConflictHolderCleared":    modelScenarioDir + "base_conflict_holder_cleared.qnt",
	"baseConflictQueuedHolder":     modelScenarioDir + "base_conflict_queued_holder.qnt",
	"baseConflictLostObservation":  modelScenarioDir + "base_conflict_lost_observation.qnt",
	"baseConflictSettlesReadiness": modelScenarioDir + "base_conflict_settles_readiness.qnt",
	"pushedHeadChecksUnread":       modelScenarioDir + "pushed_head_checks_unread.qnt",
	"optionalCapThenRequired":      modelScenarioDir + "optional_cap_then_required.qnt",
}

// modelSampled is the replay sample of the model's full step (conflictOnlyWindow): the seed of
// tests/models/merge-window's ci simulate stage, 64 behaviours, and that stage's 30 steps.
// modelFullSampled samples that stage's module (merge_window_full) at the same bounds: the
// denominator of the actions the replay sample must take.
var (
	modelSampled = modelreplay.RunOptions{
		Main: modelScenarioFiles["conflictOnlyWindow"], Module: "conflictOnlyWindow", Seed: "6540", Traces: 64, Samples: 64, Steps: 30,
	}
	modelFullSampled = modelreplay.RunOptions{
		Main: modelChecksFile, Module: "merge_window_full", Seed: "6540", Traces: 64, Samples: 64, Steps: 30,
	}
)

// modelReach is a state a scripted run exists to reach, which the replay must compare: what it is, and
// the post that shows it.
type modelReach struct {
	reaches string
	reached func(modelPost) bool
}

// modelScenario is one scripted module beside this test: the steps it takes, and the
// states it exists to reach. Sampled traces need not reach these states.
//
// sharedHeadStackJoin reaches the shared-head stack-mate exclusion (window.go joinsStack, the model's
// excluded in judgeIn), then removes the join so the former stack mate holds the head.
// Two cases remain unbound: a head held when every top is held, apart from one held when any is
// (tiedTopsAtSharedHead holds both its tops); and a FactsHead other than the Head, which no model
// action writes.
type modelScenario struct {
	module string
	steps  int
	reach  []modelReach
}

var modelStackJoinScenario = modelScenario{"sharedHeadStackJoin", 3, []modelReach{
	{"head 4 passes for #3 and #4, excluding #2, whose read stack lands #3 at their shared head despite its conflict with #4", func(p modelPost) bool {
		holder, layer, alias := p.facts.prs[2], p.facts.prs[3], p.facts.prs[4]
		return p.head == 4 && len(p.members) == 2 && holder.status == "open" && layer.status == "open" && alias.status == "open" &&
			holder.baseRef == layer.headRef && holder.stack == 1 && holder.stackKnown && layer.stackKnown &&
			layer.head == p.head && alias.head == p.head && holder.head != p.head && p.facts.conflicts[[2]int{p.head, holder.head}] &&
			holder.rank.known && alias.rank.known && holder.rank.boardRank == "U" && alias.rank.boardRank == "V" &&
			holder.rank.priority < alias.rank.priority && slices.Contains(holder.approvals, holder.head) && slices.Contains(alias.approvals, alias.head) &&
			p.passes && p.members[3].kind == "free" && len(p.members[3].holders) == 0 &&
			p.members[4].kind == "free" && len(p.members[4].holders) == 0
	}},
	{"head 4 fails for #3 and #4, held by #2 after its stack no longer lands #3", func(p modelPost) bool {
		holder, layer, alias := p.facts.prs[2], p.facts.prs[3], p.facts.prs[4]
		return p.head == 4 && len(p.members) == 2 && holder.baseRef == modelTrunk && holder.stack == 0 &&
			layer.head == p.head && alias.head == p.head && p.facts.conflicts[[2]int{p.head, holder.head}] &&
			!p.passes && p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2}) &&
			p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
	}},
}}

// creationBeforeKeyFacts checks the scripted pair's facts, not its model-computed verdicts.
func creationBeforeKeyFacts(f modelFacts) bool {
	first, later := f.prs[2], f.prs[3]
	firstCreated, firstErr := modelCreatedAt(first.rank.issueKey)
	laterCreated, laterErr := modelCreatedAt(later.rank.issueKey)
	return firstErr == nil && laterErr == nil && firstCreated.Before(laterCreated) &&
		strings.Compare(first.rank.issueKey, later.rank.issueKey) > 0 &&
		first.rank.issueKey == "ACME-2" && later.rank.issueKey == "ACME-10" &&
		first.rank.known && later.rank.known && first.rank.hasIssue && later.rank.hasIssue &&
		first.rank.project == later.rank.project && first.rank.priority == later.rank.priority && first.rank.boardRank == later.rank.boardRank &&
		first.head == 2 && later.head == 3 && first.status == "open" && later.status == "open" &&
		!first.draft && !later.draft && !first.queued && !later.queued && !first.baseConflict && !later.baseConflict &&
		first.factsHead == first.head && later.factsHead == later.head && len(first.unread) == 0 && len(later.unread) == 0 &&
		first.checksHead == first.head && later.checksHead == later.head &&
		first.checkResult(modelRequired) == modelPassed && later.checkResult(modelRequired) == modelPassed &&
		slices.Contains(first.approvals, first.head) && slices.Contains(later.approvals, later.head) &&
		f.conflicts[[2]int{first.head, later.head}] && f.conflicts[[2]int{later.head, first.head}]
}

var modelScenarios = []modelScenario{
	{"staleStackRead", 3, []modelReach{{"head 2 Not judged while #2's stack read is refused", func(p modelPost) bool {
		pr, ok := p.facts.prs[2]
		return p.head == 2 && ok && !pr.stackKnown && p.members[2].kind == "not-judged"
	}}}},
	{"tiedTopsAtSharedHead", 1, []modelReach{{"head 3, the tied tops #3 and #4, held by #1 and #2", func(p modelPost) bool {
		if p.head != 3 || len(p.members) != 2 {
			return false
		}
		for _, m := range p.members {
			if m.kind != "held" || !slices.Equal(m.holders, []int{1, 2}) {
				return false
			}
		}
		return true
	}}}},
	{"tiedTopsInAStack", 1, []modelReach{{"#3 free at the ranks #4 lends it, though its change conflicts with heads 1 and 2", func(p modelPost) bool {
		upper, ok := p.facts.prs[4]
		return p.head == 3 && ok && upper.baseRef == "p3" && p.facts.conflicts[[2]int{3, 1}] && p.facts.conflicts[[2]int{3, 2}] &&
			p.members[3].kind == "free"
	}}}},
	modelStackJoinScenario,
	{"failedHolderCheck", 2, []modelReach{{"#4 free while #2, approved at its head, has a failed required check there", func(p modelPost) bool {
		holder, ok := p.facts.prs[2]
		return p.head == 4 && ok && holder.checksHead == holder.head && holder.checkResults[modelRequired] == "failed" &&
			p.members[4].kind == "free"
	}}}},
	{"queuedEntry", 2, []modelReach{
		{"head 2's verdict queued", func(p modelPost) bool { return p.head == 2 && p.members[2].kind == "queued" }},
		{"#3 held by the queued #2, of another project at its priority and board place, which does not rank above it (R25)", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[3]
			return p.head == 3 && holder.queued && holder.rank.project != held.rank.project && holder.rank.priority == held.rank.priority &&
				holder.rank.boardRank == held.rank.boardRank && p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2})
		}},
	}},
	{"queuedAliasHeld", 1, []modelReach{{"head 3 passing while #3 is queued there and its alias #4 is held by #1", func(p modelPost) bool {
		return p.head == 3 && p.passes && p.members[3].kind == "queued" && p.members[4].kind == "held" &&
			slices.Equal(p.members[4].holders, []int{1})
	}}}},
	{"issueReadRefused", 2, []modelReach{{"#4 Not judged on #2's issue alone", func(p modelPost) bool {
		return p.head == 4 && p.members[4].kind == "not-judged" && slices.Equal(p.members[4].unread, []string{"issue"})
	}}}},
	{"checksReadRefused", 2, []modelReach{
		{"head 2 Not judged on #2's own checks alone (R8)", func(p modelPost) bool {
			return p.head == 2 && p.members[2].kind == "not-judged" && slices.Equal(p.members[2].unread, []string{"checks"})
		}},
		{"#4 Not judged on #2's state alone", func(p modelPost) bool {
			return p.head == 4 && p.members[4].kind == "not-judged" && slices.Equal(p.members[4].unread, []string{"state"})
		}},
	}},
	{"reviewsReadRefused", 2, []modelReach{{"head 2 Not judged on #2's own reviews alone while their read is refused (R8)", func(p modelPost) bool {
		pr, ok := p.facts.prs[2]
		return p.head == 2 && ok && slices.Contains(pr.unread, "reviews") && p.members[2].kind == "not-judged" &&
			slices.Equal(p.members[2].unread, []string{"reviews"})
	}}}},
	{"conflictAnswerRefused", 2, []modelReach{{"#4 Not judged on its conflict with #2 alone", func(p modelPost) bool {
		return p.head == 4 && p.members[4].kind == "not-judged" && slices.Equal(p.members[4].unread, []string{"conflict"})
	}}}},
	{"sharedHeadOwnUnreadChecks", 1, []modelReach{{"head 2 failing, #3 Not judged on its own checks beside the free top #2 (R8)", func(p modelPost) bool {
		return p.head == 2 && !p.passes && p.members[2].kind == "free" && p.members[3].kind == "not-judged" &&
			slices.Equal(p.members[3].unread, []string{"checks"})
	}}}},
	{"sharedHeadOwnUnreadRank", 1, []modelReach{{"head 2 failing, #4 Not judged on its own issue beside the free top #2 (R8)", func(p modelPost) bool {
		return p.head == 2 && !p.passes && p.members[2].kind == "free" && p.members[4].kind == "not-judged" &&
			slices.Equal(p.members[4].unread, []string{"issue"})
	}}}},
	{"boardBeforePriority", 1, []modelReach{{"#2 free though #1 of its project, approved at its head, ranks above it by priority: #2's board place is earlier (R1 at version 41)", func(p modelPost) bool {
		other, free := p.facts.prs[1], p.facts.prs[2]
		return p.head == 2 && other.rank.project == free.rank.project && other.rank.priority < free.rank.priority &&
			other.rank.boardRank > free.rank.boardRank && slices.Contains(other.approvals, other.head) && p.members[2].kind == "free"
	}}}},
	{"boardOrderInProject", 1, []modelReach{{"#4 held by #2 of its project at its priority, above it by board rank", func(p modelPost) bool {
		holder, held := p.facts.prs[2], p.facts.prs[4]
		return p.head == 4 && holder.rank.project == held.rank.project && holder.rank.priority == held.rank.priority &&
			holder.rank.boardRank < held.rank.boardRank && p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
	}}}},
	{"creationBeforeKey", 1, []modelReach{
		{"head 2 free while #2's issue was created before #3's despite its later key, at equal project, priority and board rank, with current approvals and conflicts in both directions", func(p modelPost) bool {
			return p.head == 2 && creationBeforeKeyFacts(p.facts) && len(p.members) == 1 &&
				p.passes && p.members[2].kind == "free" && len(p.members[2].holders) == 0
		}},
		{"head 3 held by #2, created first despite its later key, at equal project, priority and board rank, with current approvals and conflicts in both directions", func(p modelPost) bool {
			return p.head == 3 && creationBeforeKeyFacts(p.facts) && len(p.members) == 1 &&
				!p.passes && p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2})
		}},
	}},
	{"crossProjectRankGap", 4, []modelReach{
		{"#3 held by ready #2, of another project at its priority and an earlier board place (R1, one board order)", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[3]
			return p.head == 3 && holder.rank.project != held.rank.project && holder.rank.priority == held.rank.priority &&
				holder.rank.boardRank == "U" && held.rank.boardRank == "V" && p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2})
		}},
		{"#3 free once #2's required check has failed, a state after that hold", func(p modelPost) bool {
			return p.head == 3 && p.facts.prs[3].rank.boardRank == "V" && p.facts.prs[2].checkResults[modelRequired] == "failed" &&
				p.members[3].kind == "free"
		}},
	}},
	{"blockedByRaised", 3, []modelReach{{"#4 free at the rank of #1's issue, whose start prerequisite #4's issue is, though its change conflicts with ready #2 of its project at an earlier board place (R19)", func(p modelPost) bool {
		prerequisite, dependant := p.facts.prs[4], p.facts.prs[1]
		return p.head == 4 && slices.Contains(prerequisite.rank.blocks, dependant.rank.issueKey) && !prerequisite.rank.finished &&
			p.facts.conflicts[[2]int{4, 2}] && p.facts.prs[2].rank.boardRank < prerequisite.rank.boardRank && p.members[4].kind == "free"
	}}}},
	{"readGapRecovery", 7, []modelReach{
		{"#4 still held by #2 at the complete-read boundary", func(p modelPost) bool {
			return p.head == 4 && p.facts.everRead && p.facts.readAge == modelReadGap && !p.passes &&
				p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
		}},
		{"#4 giving way past the complete-read boundary despite a queue cap", func(p modelPost) bool {
			return p.head == 4 && p.facts.everRead && p.facts.readAge == modelReadGap+1 && p.facts.enforcedCap() == 1 &&
				p.passes && p.members[4].kind == "gives-way" && slices.Equal(p.members[4].unread, []string{"repository"})
		}},
		{"#4 held by #2 again after the complete read is renewed under the cap", func(p modelPost) bool {
			return p.head == 4 && p.facts.everRead && p.facts.readAge == 0 && p.facts.enforcedCap() == 1 && !p.passes &&
				p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
		}},
	}},
	{"neverReadRecovery", 6, []modelReach{
		{"head 2 Not judged on the repository before its first complete read, within the gap", func(p modelPost) bool {
			return p.head == 2 && !p.facts.everRead && p.facts.readAge == 0 && !p.passes &&
				p.members[2].kind == "not-judged" && slices.Equal(p.members[2].unread, []string{"repository"})
		}},
		{"head 2 still Not judged on the repository at the never-read boundary", func(p modelPost) bool {
			return p.head == 2 && !p.facts.everRead && p.facts.readAge == modelReadGap && !p.passes &&
				p.members[2].kind == "not-judged" && slices.Equal(p.members[2].unread, []string{"repository"})
		}},
		{"head 2 giving way past the never-read boundary", func(p modelPost) bool {
			return p.head == 2 && !p.facts.everRead && p.facts.readAge == modelReadGap+1 && p.passes &&
				p.members[2].kind == "gives-way" && slices.Equal(p.members[2].unread, []string{"repository"})
		}},
		{"head 2 free after the first complete repository read", func(p modelPost) bool {
			return p.head == 2 && p.facts.everRead && p.facts.readAge == 0 && p.passes && p.members[2].kind == "free"
		}},
	}},
	{"capLayerWait", 1, []modelReach{
		{"#2 waiting for its unapproved lower layer #1 under the queue cap", func(p modelPost) bool {
			return p.head == 2 && p.facts.enforcedCap() == 1 && p.facts.readAge == 0 && p.facts.everRead &&
				p.facts.prs[2].baseRef == "p1" && len(p.facts.prs[1].approvals) == 0 && !p.passes &&
				p.members[2].kind == "waits-for-layer" && p.members[2].lowerLayer == 1
		}},
		{"#3 taking the queue cap's place while #2 waits for its lower layer", func(p modelPost) bool {
			return p.head == 3 && p.facts.enforcedCap() == 1 && p.facts.prs[2].baseRef == "p1" &&
				len(p.facts.prs[1].approvals) == 0 && p.passes && p.members[3].kind == "free"
		}},
	}},
	{"optionalCapThenRequired", 5, []modelReach{
		{"#3 free outside a configured full optional queue", func(p modelPost) bool {
			return p.head == 3 && p.facts.queueCap == 1 && !p.facts.windowRequired &&
				p.facts.prs[1].queued && p.facts.prs[2].queued && p.passes && p.members[3].kind == "free"
		}},
		{"#4 still held by the queued #1 while the cap is optional", func(p modelPost) bool {
			return p.head == 4 && p.facts.queueCap == 1 && !p.facts.windowRequired && !p.passes &&
				p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{1})
		}},
		{"#3 waiting for the cap after the base requires merge-window", func(p modelPost) bool {
			return p.head == 3 && p.facts.enforcedCap() == 1 && !p.passes && p.members[3].kind == "waits-for-cap"
		}},
	}},
	{"baseConflictHolderCleared", 5, []modelReach{
		{"#4 free while #2, of its project and priority at an earlier board place and approved at its head, conflicts with the base, so #2 holds nothing", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[4]
			return p.head == 4 && holder.baseConflict && !holder.queued && slices.Contains(holder.approvals, holder.head) &&
				holder.rank.project == held.rank.project && holder.rank.priority == held.rank.priority && holder.rank.boardRank < held.rank.boardRank &&
				p.facts.conflicts[[2]int{4, holder.head}] && p.members[4].kind == "free"
		}},
		{"head 2 free while #2 conflicts with the base", func(p modelPost) bool {
			return p.head == 2 && p.facts.prs[2].baseConflict && p.members[2].kind == "free"
		}},
		{"#4 held by #2 again once #2's base conflict is cleared, after #3's check failed", func(p modelPost) bool {
			return p.head == 4 && !p.facts.prs[2].baseConflict && p.facts.prs[3].checkResult(modelRequired) == modelFailed &&
				p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
		}},
	}},
	{"baseConflictQueuedHolder", 3, []modelReach{
		{"head 2's verdict queued and passing while #2 conflicts with the base", func(p modelPost) bool {
			pr := p.facts.prs[2]
			return p.head == 2 && pr.queued && pr.baseConflict && p.passes && p.members[2].kind == "queued"
		}},
		{"#3 held by the queued #2, which conflicts with the base and does not rank above it (R25)", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[3]
			return p.head == 3 && holder.queued && holder.baseConflict && holder.rank.project != held.rank.project &&
				holder.rank.priority == held.rank.priority && holder.rank.boardRank == held.rank.boardRank &&
				p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2})
		}},
		{"#4 held by the queued #2, which conflicts with the base", func(p modelPost) bool {
			holder := p.facts.prs[2]
			return p.head == 4 && holder.queued && holder.baseConflict && p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
		}},
	}},
	{"baseConflictLostObservation", 5, []modelReach{
		{"#4 held by #2 on Dispatch's records after #3's failed check, which #2's lost base conflict did not reach", func(p modelPost) bool {
			return p.head == 4 && !p.facts.prs[2].baseConflict && p.facts.prs[3].checkResult(modelRequired) == modelFailed &&
				p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
		}},
		{"#4 free once the reconcile reads #2's base conflict", func(p modelPost) bool {
			return p.head == 4 && p.facts.prs[2].baseConflict && p.facts.prs[3].checkResult(modelRequired) == modelFailed &&
				p.members[4].kind == "free"
		}},
	}},
	{"baseConflictSettlesReadiness", 1, []modelReach{
		{"#4 free though its change conflicts with the head of #2, of its project and priority at an earlier board place, which stands approved there, unqueued, with its required check running and its approval at head 2 behind a conflict-resolving merge: #2's base conflict settles it not ready", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[4]
			return p.head == 4 && holder.baseConflict && !holder.queued && slices.Contains(holder.approvals, holder.head) &&
				holder.checksHead == holder.head && holder.checkResult(modelRequired) == modelRunning &&
				slices.Contains(holder.carriedFrom, 2) && slices.Contains(holder.resolvedFrom, 2) &&
				holder.rank.project == held.rank.project && holder.rank.priority == held.rank.priority && holder.rank.boardRank < held.rank.boardRank &&
				p.facts.conflicts[[2]int{4, holder.head}] && p.members[4].kind == "free"
		}},
		{"#2 free at its head while its base conflict settles its readiness", func(p modelPost) bool {
			pr := p.facts.prs[2]
			return p.head == pr.head && pr.baseConflict && slices.Contains(pr.resolvedFrom, 2) &&
				pr.checkResult(modelRequired) == modelRunning && p.members[2].kind == "free"
		}},
	}},
	{"pushedHeadChecksUnread", 5, []modelReach{
		{"#4 Not judged on #2's state alone, before any checks event or reconcile, while #2, of its project and priority at an earlier board place, stands at its pushed head by its carried approval with its checks read only at its older head 2", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[4]
			return p.head == 4 && holder.head != 2 && holder.checksHead == 2 && slices.Equal(holder.approvals, []int{2}) &&
				slices.Contains(holder.carriedFrom, 2) && !slices.Contains(holder.resolvedFrom, 2) && !holder.queued &&
				holder.rank.project == held.rank.project && holder.rank.priority == held.rank.priority && holder.rank.boardRank < held.rank.boardRank &&
				p.facts.conflicts[[2]int{4, holder.head}] && p.members[4].kind == "not-judged" && len(p.members[4].holders) == 0 &&
				slices.Equal(p.members[4].unread, []string{"state"})
		}},
		{"#2 Not judged at its pushed head on its own checks alone, read only at its older head 2 (R8)", func(p modelPost) bool {
			pr := p.facts.prs[2]
			return p.head == pr.head && pr.head != 2 && pr.checksHead == 2 && slices.Contains(pr.carriedFrom, 2) &&
				p.members[2].kind == "not-judged" && len(p.members[2].holders) == 0 && slices.Equal(p.members[2].unread, []string{"checks"})
		}},
		{"#4 held by #2 once the reconcile and a passing check read #2's checks at its pushed head", func(p modelPost) bool {
			holder := p.facts.prs[2]
			return p.head == 4 && holder.head != 2 && holder.checksHead == holder.head && holder.checkResult(modelRequired) == modelPassed &&
				slices.Contains(holder.carriedFrom, 2) && p.facts.conflicts[[2]int{4, holder.head}] &&
				p.members[4].kind == "held" && slices.Equal(p.members[4].holders, []int{2})
		}},
	}},
}

// TestVerdictAgreesWithTheModel replays the merge-window model's traces (tests/models/merge-window)
// against the window's verdict function. In every state, each head
// the model posts a verdict for is judged again by Needed and Evaluate on the facts that verdict was
// computed from, with the conflict worker's answers taken from those facts, and the two must agree:
// the same heads, the same pull requests at each, each one's kind, conflict holders, unread facts,
// wait for the queue cap and lower layer waited for, and the conclusion. The traces are the scripted
// runs in testdata (modelScenarioFiles), the model's saved race, and a seeded sample of the model's step
// (conflictOnlyWindow), which TestConflictOnlySampleTakesEveryNonOrderEvent holds to the model.
//
// Verification v33, c-conformance: every comparison of every state runs. A difference the window's code gives
// because of one of its four retained old-rank gaps is a known failure of the rank while those gaps remain on
// the base: it ranks two projects' issues of one priority equal, it orders by priority before board rank, it ranks two
// issues at one board place equal where the one board order ranks them by creation time, then key, and it ranks an
// unfinished blocked_by prerequisite at its own board rank. The code gives there the verdict of the rank control, the
// model's own rule under the code's rank (merge_window.qnt, rankControlAt), and the control's three rules between the
// code's and the model's name the gap (rankCause). The replay counts each gap's failures apart, never as agreement,
// logs each, goes on through the state and the trace, and states in its log that full conformance stays FAIL while
// one remains. Any other semantic difference fails the test after every valid independent state has been compared;
// malformed records and evaluation errors still fail immediately. The allowance closes itself: a probe of the base's
// CompareRank (rankProbe) finds whether it has the one board order, and on a base that has it every difference the
// code's rank causes fails as any other does (classify, allowance).
// The queue cap's and the read gap's states are compared as every other: the replay maps the model's cap, read age
// and repository never read into the code's inputs (modelSnapshot), and its verdicts of the cap, the layer wait and
// the give-way into the code's (modelKinds, modelWaitFields); it compares the run the code keeps at each head
// (headView) and its admission list (compareAdmissions) with what the model's verdicts imply. A head's conflict with
// the base is compared as every other fact: the code reads GitHub's answer as PullRequest.Conflicting, which Ready
// reads before the reviews, the approval carry and the checks, and the replay maps the model's baseConflict to it
// (modelSnapshot). Raw status and blocked_by facts use the same canonical rank kernel as the live loader.
// Checks the model holds read at a head other than the pull request's head are compared as every other fact:
// the loader joins the checks record on the head, so the replay maps them to no checks fact at the head (modelSnapshot),
// and Ready and the model's readiness alike leave the checks unread. At the head, the replay maps each check's
// result and each approval's clean-carry proof, including running or missing checks and resolving merges.
//
// The scripted runs and the saved race run at once, beside the sample's Quint run (replayGroup), and the sampled
// traces' replays as parallel subtests. Each replay counts on its own; once every one has ended, the test adds the
// counts up in the order a run of them one after another takes them, and logs and requires the totals.
func TestVerdictAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	group := newReplayGroup(t)
	defer group.wait()
	sampling := group.hold() // first, before the scripted runs take slots: the sampled replays wait for the sample alone
	defer sampling()
	quint := modelreplay.Quint(t)
	var counts []*modelReplayCount // each replay's own, in the order a run of them one after another takes them
	newCount := func() *modelReplayCount {
		c := newModelReplayCount()
		c.rank.keep = true
		counts = append(counts, c)
		return c
	}
	for _, s := range modelScenarios {
		count := newCount()
		group.run(s.module, func(t *testing.T) {
			replayModelScenario(t, quint, s, count)
		})
	}
	race := newCount()
	group.run("accepted-race", func(t *testing.T) {
		replayModelVerdicts(t, readSavedTrace(t, modelRacePath), race, nil, modelStartControl(t, quint), nil)
	})
	t.Logf("Quint replay main=%s, module=%s, seed=%s, traces=%d, samples=%d, steps=%d",
		modelSampled.Main, modelSampled.Module, modelSampled.Seed, modelSampled.Traces, modelSampled.Samples, modelSampled.Steps)
	traces := sampledTraces(t, quint, modelSampled)
	sampling()
	for _, trace := range traces {
		count := newCount()
		t.Run(trace.Name, func(t *testing.T) {
			t.Parallel()
			replayModelVerdicts(t, trace, count, nil, nil, nil)
		})
	}
	t.Cleanup(func() {
		total := newModelReplayCount()
		for _, c := range counts {
			total.merge(t, c)
		}
		total.require(t)
	})
}

// TestStackJoinAgreesWithTheModel runs the shared-head stack scenario alone, without the full replay's
// sample or its coverage requirements. The planted code-stack-join-skipped fault uses this narrow check;
// TestVerdictAgreesWithTheModel also replays the same scenario and includes it in its totals.
func TestStackJoinAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	count := newModelReplayCount()
	replayModelScenario(t, modelreplay.Quint(t), modelStackJoinScenario, count)
	count.summary(t, "stack join replay")
}

// replayModelScenario compares every state of s and requires each state the script exists to reach.
func replayModelScenario(t *testing.T, quint modelreplay.QuintRunner, s modelScenario, count *modelReplayCount) {
	t.Helper()
	trace := scriptedTrace(t, quint, modelScenarioFiles[s.module], s.module, s.steps)
	reached := make([]bool, len(s.reach))
	replayModelVerdicts(t, trace, count, func(p modelPost) {
		for k, r := range s.reach {
			reached[k] = reached[k] || r.reached(p)
		}
	}, nil, s.reach)
	for k, r := range s.reach {
		if !reached[k] {
			t.Errorf("the scripted run %s compared no state where %s", s.module, r.reaches)
		}
	}
}

// replaySlots bounds the replays this package's model replay tests run at once (replayGroup), each a Quint run or a
// harness's run of its own, by go test's -parallel: one bound for every such test, as for parallel tests.
var replaySlots = sync.OnceValue(func() chan struct{} {
	return make(chan struct{}, flag.Lookup("test.parallel").Value.(flag.Getter).Get().(int))
})

// replayGroup runs a test's replays at once, each a subtest of the test, while a slot of replaySlots is free. Each
// runs in a goroutine of the test's function, not as a parallel subtest, which would wait for that function to
// return, so a Quint run of the function's own (hold) runs beside them. A replay it runs must therefore not call
// t.Parallel, and the function defers wait, so that it returns, also past a Fatal, only once every replay has ended
// (testing.T.Run).
type replayGroup struct {
	t    *testing.T
	runs sync.WaitGroup
}

func newReplayGroup(t *testing.T) *replayGroup { return &replayGroup{t: t} }

// run runs f as the test's subtest name once a slot is free.
func (g *replayGroup) run(name string, f func(t *testing.T)) {
	g.runs.Go(func() {
		replaySlots() <- struct{}{}
		defer func() { <-replaySlots() }()
		g.t.Run(name, f)
	})
}

// hold takes a slot for work in the test's own goroutine until release, which may be called more than once.
func (g *replayGroup) hold() (release func()) {
	replaySlots() <- struct{}{}
	return sync.OnceFunc(func() { <-replaySlots() })
}

// wait waits for every replay run started.
func (g *replayGroup) wait() { g.runs.Wait() }

// scriptedTrace requires one complete run of module, including its start state.
func scriptedTrace(t *testing.T, quint modelreplay.QuintRunner, main, module string, steps int) modelreplay.Trace {
	t.Helper()
	traces := quint.Run(t, modelreplay.RunOptions{Main: main, Module: module, Seed: "6540", Traces: 1, Samples: 1, Steps: steps})
	if len(traces) != 1 || len(traces[0].States) != steps+1 {
		t.Fatalf("the scripted run %s gave %d traces; want one of %d states", module, len(traces), steps+1)
	}
	return traces[0]
}

// sampledTraces is the sample opts names, each trace whole: as many traces as it asks for, each of its
// steps and one state more. The model's stutter keeps a step enabled in every state, so a shorter
// trace is one Quint cut short, which the replay would read as a pass for the states it lacks.
func sampledTraces(t *testing.T, quint modelreplay.QuintRunner, opts modelreplay.RunOptions) []modelreplay.Trace {
	t.Helper()
	traces := quint.Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("the sample %s of %s gave %d traces; want %d", opts.Module, opts.Main, len(traces), opts.Traces)
	}
	for _, trace := range traces {
		if len(trace.States) != opts.Steps+1 {
			t.Fatalf("the sampled trace %s has %d states; want %d, its %d steps and its start", trace.Name, len(trace.States), opts.Steps+1, opts.Steps)
		}
	}
	return traces
}

// readSavedTrace reads a trace the model directory keeps, from this package's directory.
func readSavedTrace(t *testing.T, path string) modelreplay.Trace {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	trace, err := modelreplay.ReadITF(file)
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatalf("model replay unavailable: %s: %v", path, err)
	}
	trace.Name = filepath.Base(path)
	return trace
}

// modelSample is what a sample of the model took: how many of its behaviours took each environment
// event the states count (each event the model declares, EVENTS), and how many took each action.
type modelSample struct {
	behaviours, states int
	events, actions    map[string]int
}

// sampleTaken reads every state of the sample opts names: the events each behaviour took from its
// states' counts, never from a list of the test's own, and the actions from each state's action.
// A state the replay cannot read fails t.
func sampleTaken(t *testing.T, quint modelreplay.QuintRunner, opts modelreplay.RunOptions) modelSample {
	t.Helper()
	s := modelSample{events: map[string]int{}, actions: map[string]int{}}
	for _, trace := range sampledTraces(t, quint, opts) {
		var name string
		for _, v := range trace.Vars {
			if v == "state" || strings.HasSuffix(v, "::state") {
				name = v
			}
		}
		if name == "" {
			t.Fatalf("could not compare: %s has no model state among its variables %v", trace.Name, trace.Vars)
		}
		s.behaviours++
		last := map[string]int{}
		took := map[string]bool{}
		for _, state := range trace.States {
			d := &modelDecoder{}
			r, ok := state.Vars[name].(modelreplay.Record)
			if !ok {
				t.Fatalf("%s state %d (%s): the model's state is %T, not a record", trace.Name, state.Index, state.Action, state.Vars[name])
			}
			d.record(r["facts"], "state.facts", modelFactsFields)
			clear(last)
			for _, e := range d.entries(r["counts"], "state.counts") {
				last[d.text(e.Key, "a key of state.counts")] = d.integer(e.Value, "a count of state.counts")
			}
			if d.err != nil {
				t.Fatalf("%s state %d (%s): read the model's state: %v", trace.Name, state.Index, state.Action, d.err)
			}
			s.states++
			took[state.Action] = true
		}
		for event, n := range last {
			if _, ok := s.events[event]; !ok {
				s.events[event] = 0
			}
			if n > 0 {
				s.events[event]++
			}
		}
		for action := range took {
			s.actions[action]++
		}
	}
	t.Logf("sample %s of %s, seed %s: %d behaviours, %d states; behaviours that took each environment event the model counts: %v; behaviours that took each action: %v",
		opts.Module, opts.Main, opts.Seed, s.behaviours, s.states, s.events, s.actions)
	if len(s.events) == 0 {
		t.Fatal("could not compare: the sample's states count no environment event")
	}
	return s
}

// TestSampleTakesEveryEvent holds the model's full sample (modelFullSampled, merge_window_full at the
// ci simulate stage's seed and steps) to the model's environment: every environment event the model
// declares and counts (EVENTS) is taken in some sampled behaviour. It is the denominator
// TestConflictOnlySampleTakesEveryNonOrderEvent reads the replay sample against: an action this
// sample never takes is one neither test could see the replay sample leave out.
func TestSampleTakesEveryEvent(t *testing.T) {
	t.Parallel()
	full := sampleTaken(t, modelreplay.Quint(t), modelFullSampled)
	for _, event := range sortedKeys(full.events) {
		if full.events[event] == 0 {
			t.Errorf("the full sample never took the model's environment event %q: no sampled behaviour reaches it", event)
		}
	}
}

// TestConflictOnlySampleTakesEveryNonOrderEvent holds the sample TestVerdictAgreesWithTheModel replays
// (modelSampled, the same seeded run) to the model. Each state counts the environment events its
// behaviour took, one for each event the model declares (EVENTS), and the test reads the events from
// those counts, never from a list of its own: every event must be taken in some sampled behaviour.
// The actions are held to the full model's sample of the same seed and bounds (modelFullSampled):
// every action it takes must be taken here too. A step the model adds is then sampled by the replay,
// or this test names it.
func TestConflictOnlySampleTakesEveryNonOrderEvent(t *testing.T) {
	t.Parallel()
	quint := modelreplay.Quint(t)
	sample := sampleTaken(t, quint, modelSampled)
	full := sampleTaken(t, quint, modelFullSampled)
	for _, event := range sortedKeys(sample.events) {
		if sample.events[event] == 0 {
			t.Errorf("the conflict-only sample never took the model's environment event %q: no sampled behaviour reaches it", event)
		}
	}
	for _, action := range sortedKeys(full.actions) {
		if sample.actions[action] == 0 {
			t.Errorf("the full model's sample took the action %q in %d behaviours, and the conflict-only sample in none", action, full.actions[action])
		}
	}
}

// modelVars names a trace's model state and, in a run of a replay module of this package (testdata), its rankControl:
// the rank control of the posts an evaluation of the state before writes (merge_window.qnt, rankControlOf), and at the
// start that of the start's posts (rankControlAt).
type modelVars struct{ state, control string }

func modelVarsOf(t *testing.T, trace modelreplay.Trace) modelVars {
	t.Helper()
	var v modelVars
	for _, name := range trace.Vars {
		switch {
		case name == "state" || strings.HasSuffix(name, "::state"):
			if v.state != "" {
				t.Fatalf("%s has two model states, %s and %s", trace.Name, v.state, name)
			}
			v.state = name
		case name == "rankControl" || strings.HasSuffix(name, "::rankControl"):
			v.control = name
		}
	}
	if v.state == "" {
		t.Fatalf("%s has no model state among its variables %v", trace.Name, trace.Vars)
	}
	return v
}

// modelStartControl is the rank control of the model's start, as the scripted run modelStartModule records it. The
// saved race records no rankControl of its own and takes no evaluation, so each of its states posts on the start's
// facts, and the replay reads this control for them (rankControls.of holds it to those facts).
func modelStartControl(t *testing.T, quint modelreplay.QuintRunner) *modelControl {
	t.Helper()
	trace := scriptedTrace(t, quint, modelScenarioFiles[modelStartModule], modelStartModule, 1)
	vars := modelVarsOf(t, trace)
	if vars.control == "" {
		t.Fatalf("the scripted run %s records no rankControl among its variables %v", modelStartModule, trace.Vars)
	}
	start, err := readControl(trace.States[0], vars.control)
	if err == nil && start == nil {
		err = errors.New("the start records no rank control")
	}
	if err != nil {
		t.Fatalf("read the start of %s: %v", modelStartModule, err)
	}
	return start
}

// readControl is the rank control state records in the variable name: nil where the trace records none (name "") or
// the state records none present, with the error of a control that could not be read. It is read apart from the
// state's posts, since a replay needs it only where the posts are new (rankControls.of).
func readControl(state modelreplay.State, name string) (*modelControl, error) {
	if name == "" {
		return nil, nil
	}
	d := &modelDecoder{}
	c := d.control(state.Vars[name], name)
	if d.err != nil {
		return nil, d.err
	}
	return c, nil
}

// rankControls finds the rank control of a state's posts (Verification v33). A replay module records, in each state,
// the control of the facts an evaluation of the state before posts (merge_window.qnt, rankControlOf), and at the start
// that of the start's posts. A state's posts are new where the state's own control names their facts; a state that
// posts the last posts' facts, stale posts, keeps the last control; and last starts as the control of a trace that
// records none (the saved race). A control serves only posts on its own facts, so no control is read for posts it was
// not computed for, and posts with none fail.
type rankControls struct{ last *modelControl }

func (r *rankControls) of(facts modelFacts, own *modelControl, ownErr error) (*modelControl, error) {
	switch {
	case own != nil && reflect.DeepEqual(own.facts, facts):
		r.last = own
	case r.last != nil && reflect.DeepEqual(r.last.facts, facts):
	case ownErr != nil:
		return nil, fmt.Errorf("read the rank control of the posts: %w", ownErr)
	default:
		return nil, errors.New("no rank control names the facts the posts were computed from: neither the state's own, of the facts an evaluation of the state before posts, nor the last posts'")
	}
	return r.last, nil
}

// modelVerdictDifference marks a semantic comparison that has no structured member disagreement.
// Plain structural and evaluation errors must still stop the replay, even beside a semantic difference.
type modelVerdictDifference struct{ error }

func (d modelVerdictDifference) Unwrap() error { return d.error }

func onlyModelVerdictDifferences(err error) bool {
	switch e := err.(type) {
	case *modelreplay.Disagreement, modelVerdictDifference:
		return true
	case interface{ Unwrap() []error }:
		for _, each := range e.Unwrap() {
			if !onlyModelVerdictDifferences(each) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return onlyModelVerdictDifferences(e.Unwrap())
	default:
		return false
	}
}

// replayModelVerdicts compares every state of trace that posts a verdict with the verdict function: every head and
// every pull request of the state, on the facts its posts were computed from, and against the rank control of those
// facts (rankControls): the trace's own rankControl, or, for a trace that records none (the saved race), start, the
// control of the model's start. A known failure of the rank (compareModelHead) is counted apart by its gap, logged
// once, and the replay goes on through the state and the trace (Verification v33, c-conformance). Every other semantic
// difference is reported at the end with its original state; malformed records and evaluation errors fail immediately.
// A trace in which no state posts a verdict fails too.
// seen, when set, is given each post compared with no difference but a known failure. reach is the scripted run's:
// each disagreement at a head names, as its fact reach, the 1-based place of each reach that head's post is.
func replayModelVerdicts(t *testing.T, trace modelreplay.Trace, count *modelReplayCount, seen func(modelPost), start *modelControl, reach []modelReach) {
	t.Helper()
	vars := modelVarsOf(t, trace)
	if vars.control == "" && start == nil {
		t.Fatalf("%s records no rankControl, so the replay has no rank control for its posts", trace.Name)
	}
	controls := rankControls{last: start}
	posted := 0
	type difference struct {
		state  int
		action string
		err    error
	}
	var differences []difference
	defer func() {
		for _, difference := range differences {
			for _, d := range modelreplay.Disagreements(difference.err) {
				fields := map[string]string{"test": t.Name(), "state": strconv.Itoa(difference.state), "action": difference.action, "kind": d.Kind}
				for name, value := range d.Facts {
					if _, taken := fields[name]; !taken {
						fields[name] = value
					}
				}
				line, _ := json.Marshal(fields)
				t.Logf("%s%s", modelreplay.DisagreementPrefix, line)
			}
			t.Errorf("state %d (%s): %v", difference.state, difference.action, difference.err)
		}
	}()
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		d := &modelDecoder{}
		posts := d.posts(state.Vars[vars.state])
		if d.err != nil {
			return fmt.Errorf("read the model's state: %w", d.err)
		}
		if len(posts) == 0 {
			return nil
		}
		posted++
		facts := posts[0].facts
		for _, p := range posts[1:] {
			if !reflect.DeepEqual(p.facts, facts) {
				return fmt.Errorf("heads %d and %d carry verdicts of different facts, which one evaluation does not post", posts[0].head, p.head)
			}
		}
		own, ownErr := readControl(state, vars.control)
		control, err := controls.of(facts, own, ownErr)
		if err != nil {
			return err
		}
		known, err := compareModelPosts(posts, facts, control, count, seen)
		for _, k := range known {
			count.rank.log(t, fmt.Sprintf("%+v|%s", facts, k), fmt.Sprintf("%s state %d (%s): %s", trace.Name, state.Index, state.Action, k))
		}
		if err != nil {
			disagreements := modelreplay.Disagreements(err)
			for _, p := range posts {
				var places []int
				for k, r := range reach {
					if r.reached(p) {
						places = append(places, k+1)
					}
				}
				for _, d := range disagreements {
					if d.Facts["head"] == strconv.Itoa(p.head) {
						tagReached(d, places)
					}
				}
			}
			if !onlyModelVerdictDifferences(err) {
				return err
			}
			differences = append(differences, difference{state.Index, state.Action, err})
			return nil
		}
		count.states++
		return nil
	})
	if posted == 0 {
		t.Fatalf("could not compare: no state of %s posts a verdict", trace.Name)
	}
}

// compareModelPosts compares every verdict the model posts in one state, all on the facts given, with the code's
// (codeEvaluation) and the rank control's (compareJudged), and the code's admission list with the one the posts
// imply (compareAdmissions). One evaluation posts every head (merge_window.qnt, evaluateWith and startState), so the
// posts of a state share their facts. It answers each known failure of the rank, and an error naming every other
// difference. Semantic differences are marked for continuation; structural and evaluation errors are not.
func compareModelPosts(posts []modelPost, facts modelFacts, control *modelControl, count *modelReplayCount, seen func(modelPost)) ([]string, error) {
	evaluation, err := codeEvaluation(facts)
	if err != nil {
		return nil, err
	}
	judged, err := byModelHead(evaluation.Heads)
	if err != nil {
		return nil, err
	}
	known, err := compareJudged(posts, control, judged, count, seen)
	admitted, differences, invalid := compareAdmissions(posts, control, evaluation.Admissions, count)
	known = append(known, admitted...)
	if invalid != nil {
		err = errors.Join(err, invalid)
	}
	if len(differences) > 0 {
		err = errors.Join(err, modelVerdictDifference{errors.New(strings.Join(differences, "; "))})
	}
	return known, err
}

// codeEvaluation is the window's evaluation of the model's facts f: Evaluate of f's snapshot, with the conflict
// worker's answer to every question Needed asks of it taken from f.
func codeEvaluation(f modelFacts) (mergewindow.Evaluation, error) {
	snapshot, err := modelSnapshot(f)
	if err != nil {
		return mergewindow.Evaluation{}, err
	}
	answers, err := modelAnswers(snapshot, f)
	if err != nil {
		return mergewindow.Evaluation{}, err
	}
	return mergewindow.Evaluate(snapshot, answers), nil
}

// codeVerdicts is the window's verdict of each head on the model's facts f, by model head (codeEvaluation).
func codeVerdicts(f modelFacts) (map[int]mergewindow.HeadVerdict, error) {
	evaluation, err := codeEvaluation(f)
	if err != nil {
		return nil, err
	}
	return byModelHead(evaluation.Heads)
}

// byModelHead is the code's head verdicts, by model head.
func byModelHead(heads []mergewindow.HeadVerdict) (map[int]mergewindow.HeadVerdict, error) {
	judged := map[int]mergewindow.HeadVerdict{}
	for _, v := range heads {
		head, ok := modelCommitOf(v.Head)
		if !ok {
			return nil, fmt.Errorf("the code judged %q, which is no model head", v.Head)
		}
		judged[head] = v
	}
	return judged, nil
}

// compareJudged compares judged, the code's verdict of each head, with posts, the model's verdicts of one state, and
// with control, the rank control of their facts: the code must judge exactly the heads the model posts, and then every
// head is compared (compareModelHead), also after one holds a known failure of the rank. It answers each known failure,
// and an error naming every other difference of the state.
func compareJudged(posts []modelPost, control *modelControl, judged map[int]mergewindow.HeadVerdict, count *modelReplayCount, seen func(modelPost)) ([]string, error) {
	want := make([]int, 0, len(posts))
	for _, p := range posts {
		want = append(want, p.head)
	}
	if got := sortedKeys(judged); !slices.Equal(want, got) {
		count.rank.count(differs, "")
		return nil, fmt.Errorf("the model posts verdicts at heads %v, and the code judges heads %v", want, got)
	}
	var known []string
	var differences []error
	for _, p := range posts {
		cv, ok := control.at(p)
		if !ok {
			count.rank.count(differs, "")
			differences = append(differences, fmt.Errorf("head %d: the rank control has no verdict here", p.head))
			continue
		}
		k, d := compareModelHead(p, cv, judged[p.head], count)
		count.heads++
		count.on(p.facts)
		count.post(p)
		for _, s := range k {
			known = append(known, fmt.Sprintf("head %d: %s", p.head, s))
		}
		for _, difference := range d {
			differences = append(differences, fmt.Errorf("head %d: %w", p.head, difference))
		}
		if len(d) == 0 && seen != nil {
			seen(p)
		}
	}
	return known, errors.Join(differences...)
}

// tagReached names the scripted run's reached states in one disagreement.
// Each place is the 1-based index of a reach of the compared model state or post.
func tagReached(d *modelreplay.Disagreement, places []int) {
	if len(places) == 0 {
		return
	}
	words := make([]string, len(places))
	for i, place := range places {
		words[i] = strconv.Itoa(place)
	}
	d.Facts["reach"] = strings.Join(words, ",")
}

// modelKinds is the model's name of each verdict kind the window gives a pull request, and the one table of those
// names: the model calls the code's WaitsForCap, WaitsForLayer and GivesWay waits-for-cap, waits-for-layer and
// gives-way (README, "Trace contract for the Go replays"). The model has no ConflictsWithBase (README, "Record
// coverage and gaps") and no merge group, so the code's verdict of either kind matches no model verdict.
var modelKinds = map[mergewindow.VerdictKind]string{
	mergewindow.Free: "free", mergewindow.Held: "held", mergewindow.NotJudged: "not-judged", mergewindow.Queued: "queued",
	mergewindow.WaitsForCap: "waits-for-cap", mergewindow.WaitsForLayer: "waits-for-layer", mergewindow.GivesWay: "gives-way",
}

// compareModelHead compares the code's verdict of one head with the model's post there, comparison by comparison: the
// pull requests at it, each one's verdict (memberView), and the head's check (headView). Each comparison agrees; or it
// is a known failure of the rank, where the model's answer differs and the code gives the rank control's, the head's
// verdict under the code's rank, counted under the gap it comes from (classify); or it differs. It answers each known
// failure and each difference, and counts each comparison. The pull requests at the head are never a known failure,
// since no rank decides which pull requests a head's verdict judges.
func compareModelHead(want modelPost, control controlVerdicts, got mergewindow.HeadVerdict, count *modelReplayCount) (known []string, differences []error) {
	members := map[int]mergewindow.PullRequestVerdict{}
	for _, v := range got.PullRequests {
		if _, twice := members[v.Number]; twice {
			differences = append(differences, fmt.Errorf("the code gives #%d two verdicts", v.Number))
		}
		members[v.Number] = v
	}
	numbers := sortedKeys(want.members)
	if got := sortedKeys(members); !slices.Equal(numbers, got) {
		count.rank.count(differs, "")
		return known, append(differences, fmt.Errorf("the model judges pull requests %v here, and the code %v", numbers, got))
	}
	for _, n := range numbers {
		model, err := modelView(want.members[n])
		if err != nil {
			count.rank.count(differs, "")
			differences = append(differences, fmt.Errorf("#%d: %v", n, err))
			continue
		}
		code, err := codeView(members[n])
		if err != nil {
			count.rank.count(differs, "")
			differences = append(differences, fmt.Errorf("#%d: %v", n, err))
			continue
		}
		ctl, hasControl := answersOf(control, func(v modelVerdict) (memberView, bool) {
			m, ok := v.members[n]
			if !ok {
				return memberView{}, false
			}
			view, err := modelView(m)
			return view, err == nil
		})
		o, gap := classify(model, code, ctl, hasControl, memberView.equal, count.rank.base)
		count.rank.count(o, gap)
		switch o {
		case agreed:
			count.member(want.members[n], want.facts)
		case knownRankFailure:
			known = append(known, fmt.Sprintf("#%d: a known failure of the rank (%s): the model says %s; the code says %s, the rank control's verdict (%q)",
				n, gap, model, code, members[n].Unread))
		default:
			says := "has no verdict of it"
			if hasControl {
				says = "says " + ctl.code.String()
			}
			differences = append(differences, modelreplay.Disagree(fmt.Errorf("#%d: the model says %s; the code says %s (%q); the rank control %s%s",
				n, model, code, members[n].Unread, says, closedGap(gap)),
				"verdict", "head", strconv.Itoa(want.head), "pr", strconv.Itoa(n), "model", model.kind, "code", code.kind))
		}
	}
	check := headView{passes: got.Conclusion == "success", kept: got.Kept}
	heads, _ := answersOf(control, func(v modelVerdict) (headView, bool) { return headView{passes: v.passes}, true })
	o, gap := classify(headView{passes: want.passes}, check, heads, true, func(a, b headView) bool { return a == b }, count.rank.base)
	count.rank.count(o, gap)
	switch o {
	case knownRankFailure:
		known = append(known, fmt.Sprintf("a known failure of the rank (%s): the model's verdict passes is %t, and the code's conclusion is %q, the rank control's",
			gap, want.passes, got.Conclusion))
	case differs:
		kept := ""
		if got.Kept {
			kept = ", and it keeps the run published there, which no model verdict keeps"
		}
		differences = append(differences, modelVerdictDifference{fmt.Errorf("the model's verdict passes is %t, and the code's conclusion is %q%s%s", want.passes, got.Conclusion, kept, closedGap(gap))})
	}
	return known, differences
}

// headView is a head's check as the model and the code can both say it: whether it passes, and whether the code keeps
// the run published there as it is (HeadVerdict.Kept). A keep needs a pull request the recorded queue names whose
// queue move waits for a read, with a run published at its head (queuecap.go, keptAsRecorded: queuePlaceUnread and
// Snapshot.Published). The model has no unread queue place (README, "Record coverage and gaps"), so it keeps no run:
// its verdict and the rank control's are each kept false, and modelSnapshot marks no queue place unread and
// publishes no run.
type headView struct{ passes, kept bool }

// memberView is one pull request's verdict as the model and the code can both say it: its kind,
// conflict holders as a set of numbers (the code keeps one per holder and layer head), and unread
// facts by category, each sorted; and what it waits on under the queue cap: a place, by the queue's
// length, its cap and how many wait above it (Wait), or a layer below it (LowerLayer), zero otherwise.
type memberView struct {
	kind       string
	holders    []int
	unread     []string
	wait       mergewindow.CapWait
	lowerLayer int
}

func (a memberView) equal(b memberView) bool {
	return a.kind == b.kind && slices.Equal(a.holders, b.holders) &&
		slices.Equal(a.unread, b.unread) && reflect.DeepEqual(a.wait, b.wait) && a.lowerLayer == b.lowerLayer
}

func (a memberView) String() string {
	s := fmt.Sprintf("%s, held by %v, unread %v", a.kind, a.holders, a.unread)
	if !reflect.DeepEqual(a.wait, mergewindow.CapWait{}) {
		s += fmt.Sprintf(", waiting on a queue of %d entries, its cap %d, with %d above", a.wait.Length, a.wait.Cap, a.wait.Above)
	}
	if a.lowerLayer != 0 {
		s += fmt.Sprintf(", waiting for the layer #%d", a.lowerLayer)
	}
	return s
}

// modelView is the model's verdict m of one pull request as a memberView.
func modelView(m modelMember) (memberView, error) {
	unread, err := modelUnreadCategories(m.unread)
	if err != nil {
		return memberView{}, err
	}
	return memberView{kind: m.kind, holders: m.holders, unread: unread,
		wait: m.wait, lowerLayer: m.lowerLayer}, nil
}

// codeView is the code's verdict v of one pull request as a memberView.
func codeView(v mergewindow.PullRequestVerdict) (memberView, error) {
	kind, ok := modelKinds[v.Kind]
	if !ok {
		return memberView{}, fmt.Errorf("the code's verdict kind %d is no kind of the model", v.Kind)
	}
	// Taken, Given and Needed describe rendered summary text, which the model does not compare.
	view := memberView{kind: kind, lowerLayer: v.LowerLayer,
		wait: mergewindow.CapWait{Length: v.Wait.Length, Cap: v.Wait.Cap, Above: v.Wait.Above}}
	for _, h := range v.Holders {
		if !slices.Contains(view.holders, h.Number) {
			view.holders = append(view.holders, h.Number)
		}
	}
	slices.Sort(view.holders)
	unread, err := codeUnreadCategories(v.Unread)
	if err != nil {
		return memberView{}, err
	}
	view.unread = unread
	return view, nil
}

// admissionWant is the admission list's entries at one head that a model verdict there implies: the kind of each pull
// request listed, by number, in the model's names (modelKinds). maybe is where the model's verdict cannot say whether
// the cap judged the head, so the list may hold each of those entries, or none of them.
type admissionWant struct {
	kinds map[int]string
	maybe bool
}

// modelAdmissions is the admission list's entries at head that the model's verdict members there imply, on facts f.
// The list holds each pull request every rule of the window but the queue cap frees (mergewindow.Evaluation), as the
// model's cap takes them (merge_window.qnt, capIn): at a head where an open request is queued (queuedAt), each subject
// not queued, which takes a place first whatever its verdict, listed free, since that head's check passes for the
// stay; and at a head the cap judges (capCandidate: every other rule frees each subject at it), each subject, with the
// verdict the cap gives it, free where the repository has no cap. The cap changes no other head's verdict, and gives
// every subject at a head it judges one verdict: so a head whose subjects are each free, or each wait for the cap or
// for a layer, is one it judges, and a head with a subject held, given way, or Not judged on a fact other than a rank
// is not. A head whose subjects are each Not judged on a rank alone, under a cap, is either: the cap's, where every
// other rule frees the head and a rank it takes places at was not read (capUnreadAt), or another rule's. The model's
// verdict cannot tell the two apart (maybe).
func modelAdmissions(f modelFacts, head int, members map[int]modelMember) admissionWant {
	want := admissionWant{kinds: map[int]string{}}
	queued := false
	for _, p := range f.prs {
		queued = queued || p.status == "open" && p.head == head && p.queued
	}
	if queued {
		for n := range members {
			if !f.prs[n].queued {
				want.kinds[n] = "free"
			}
		}
		return want
	}
	judged, rankOnly := true, f.enforcedCap() > 0
	for _, m := range members {
		judged = judged && (m.kind == "free" || m.kind == "waits-for-cap" || m.kind == "waits-for-layer")
		rankOnly = rankOnly && m.kind == "not-judged" && len(m.holders) == 0 && len(m.unread) > 0 &&
			!slices.ContainsFunc(m.unread, func(u string) bool { return u != "rank" && u != "issue" && u != "blocked-by" })
	}
	switch {
	case judged:
		for n, m := range members {
			want.kinds[n] = m.kind
		}
	case rankOnly:
		for n := range members {
			want.kinds[n] = "not-judged"
		}
		want.maybe = true
	}
	return want
}

// allows is whether got, the code's entries at the head by number, are entries w allows.
func (w admissionWant) allows(got map[int]string) bool {
	return maps.Equal(w.kinds, got) || w.maybe && len(got) == 0
}

func (w admissionWant) String() string {
	if w.maybe {
		return fmt.Sprintf("%v or none", w.kinds)
	}
	return fmt.Sprint(w.kinds)
}

func (w admissionWant) equal(o admissionWant) bool {
	return w.maybe == o.maybe && maps.Equal(w.kinds, o.kinds)
}

// compareAdmissions compares the code's admission list with the entries the model's posts imply (modelAdmissions),
// head by head, as compareModelHead compares a verdict: a head's entries agree; or they are a known failure of the
// rank, where the code lists what the rank control's verdict there implies, counted under the gap it comes from; or
// they differ. An entry at a head the model posts no verdict at, a pull request listed twice, a kind the model does
// not name, and a time of readiness (Since), of which the model records none (README, "The queue cap and the read
// gap"), each differ too. The list's order and its text (Reason, Rank, Readiness) are not compared: the model has no
// admission list (README, "The queue cap and the read gap"), and its verdicts imply only which pull requests the list
// holds, and each one's kind. It answers each known failure and each semantic difference, returns structural errors
// separately, and counts each head (admissionTally).
func compareAdmissions(posts []modelPost, control *modelControl, admissions []mergewindow.Admission, count *modelReplayCount) (known, differences []string, err error) {
	listed := map[int]map[int]string{}
	for _, a := range admissions {
		head, ok := modelCommitOf(a.Head)
		kind, named := modelKinds[a.Kind]
		switch {
		case !ok:
			err = errors.Join(err, fmt.Errorf("the admission list: the code lists #%d at %q, which is no model head", a.Number, a.Head))
			continue
		case !named:
			err = errors.Join(err, fmt.Errorf("head %d: the admission list: the code lists #%d as the kind %d, which is no kind of the model", head, a.Number, a.Kind))
			continue
		case !a.Since.IsZero():
			err = errors.Join(err, fmt.Errorf("head %d: the admission list: the code lists #%d ready since %s, and the model records no time of readiness",
				head, a.Number, a.Since.Format(time.RFC3339)))
		}
		if listed[head] == nil {
			listed[head] = map[int]string{}
		}
		if _, twice := listed[head][a.Number]; twice {
			err = errors.Join(err, fmt.Errorf("head %d: the admission list: the code lists #%d twice", head, a.Number))
		}
		listed[head][a.Number] = kind
	}
	posted := map[int]bool{}
	for _, p := range posts {
		posted[p.head] = true
		got := listed[p.head]
		if got == nil {
			got = map[int]string{}
		}
		want := modelAdmissions(p.facts, p.head, p.members)
		cv, hasControl := control.at(p)
		ctl, _ := answersOf(cv, func(v modelVerdict) (admissionWant, bool) { return modelAdmissions(p.facts, p.head, v.members), true })
		count.admissions.compared++
		switch {
		case want.allows(got) && want.maybe:
			count.admissions.undecided++
		case want.allows(got):
			count.admissions.agreed++
		case hasControl && ctl.code.allows(got) && count.rank.base.oneRank:
			count.admissions.differed++
			differences = append(differences, fmt.Sprintf("head %d: the admission list: the model's verdict lists %s; the code lists %v%s",
				p.head, want, got, closedGap(rankCause(ctl, admissionWant.equal))))
		case hasControl && ctl.code.allows(got):
			gap := rankCause(ctl, admissionWant.equal)
			count.admissions.known[gap]++
			known = append(known, fmt.Sprintf("head %d: the admission list: a known failure of the rank (%s): the model's verdict lists %s; the code lists %v, as the rank control's verdict does",
				p.head, gap, want, got))
		default:
			count.admissions.differed++
			differences = append(differences, fmt.Sprintf("head %d: the admission list: the model's verdict lists %s; the code lists %v", p.head, want, got))
		}
	}
	for _, head := range sortedKeys(listed) {
		if !posted[head] {
			err = errors.Join(err, fmt.Errorf("the admission list: the code lists %v at head %d, where the model posts no verdict", listed[head], head))
		}
	}
	return known, differences, err
}

// rankOutcome is how one comparison of the code with the model came out (Verification v33).
type rankOutcome int

const (
	// agreed: the code gives the model's answer.
	agreed rankOutcome = iota
	// knownRankFailure: the code gives the rank control's answer, the model's own rule under the code's rank, where
	// the model's answer differs: a failure that one of the code's four rank gaps causes, and never an agreement. It
	// is one only on a base whose CompareRank lacks the one board order (rankBase).
	knownRankFailure
	// differs: the code gives another answer, which fails the replay.
	differs
)

// rankAnswers is one comparison's answer under each rule of the rank control (merge_window.qnt, rankControlAt): the
// code's rank (code), the code's with two projects' issues of one priority in one board order (oneOrder), the model's
// rule with no blocked_by rule and two issues at one board place equal (ownBoard), and the model's rule with no
// blocked_by rule (ownRank).
type rankAnswers[T any] struct{ code, oneOrder, ownBoard, ownRank T }

// answersOf is the answer view gives under each rule of the control c, and whether it gives one under each.
func answersOf[T any](c controlVerdicts, view func(modelVerdict) (T, bool)) (rankAnswers[T], bool) {
	code, okCode := view(c.code)
	oneOrder, okOneOrder := view(c.oneOrder)
	ownBoard, okOwnBoard := view(c.ownBoard)
	ownRank, okOwnRank := view(c.ownRank)
	return rankAnswers[T]{code: code, oneOrder: oneOrder, ownBoard: ownBoard, ownRank: ownRank},
		okCode && okOneOrder && okOwnBoard && okOwnRank
}

// classify is the outcome of one comparison: the code's answer against the model's, then against the rank control's
// where there is one (hasControl), and the gap of a known failure (rankCause). A difference is a known failure only
// where the code gives the code rule's answer, and the control differs from the model only by the rank, so a
// difference the rank does not cause, where the control's answer is the model's, always differs, also in a head or a
// state that holds a known failure. On a base whose CompareRank has the one board order (base.oneRank), a
// difference the code's old rank would cause differs too, with the gap it would have been a known failure of: the
// allowance of known failures holds only while the base keeps the old rank.
func classify[T any](model, code T, control rankAnswers[T], hasControl bool, equal func(a, b T) bool, base rankBase) (rankOutcome, rankGap) {
	switch {
	case equal(code, model):
		return agreed, ""
	case hasControl && equal(code, control.code) && base.oneRank:
		return differs, rankCause(control, equal)
	case hasControl && equal(code, control.code):
		return knownRankFailure, rankCause(control, equal)
	}
	return differs, ""
}

// rankCause is the gap of the window's code a known failure comes from (Verification v33, c-conformance): the first
// rule of the rank control, from the code's toward the model's, whose answer differs from the rule's before it. Ranking
// two projects' issues of one priority in one board order (oneOrder) first, then board rank before priority
// (ownBoard), then two issues at one board place by creation time, then key (ownRank); where none changes the code's
// answer, the model's blocked_by rule, which its rule alone has, does. So each known failure names one gap.
func rankCause[T any](control rankAnswers[T], equal func(a, b T) bool) rankGap {
	switch {
	case !equal(control.oneOrder, control.code):
		return crossProjectGap
	case !equal(control.ownBoard, control.oneOrder):
		return priorityGap
	case !equal(control.ownRank, control.ownBoard):
		return boardTieGap
	}
	return blockedByGap
}

// rankGap is which of the window's code's four rank gaps a known failure is of (Verification v33, c-conformance): the
// model ranks two projects' issues of one priority apart where the code ranks them equal; it orders two issues by board
// rank where the code orders them by priority first; it orders two issues at one board place by creation time, then
// key, where the code ranks them equal; or it ranks an unfinished blocked_by prerequisite up to the issue it blocks,
// or leaves that rank unread where its blocked_by facts were not read, where the code ranks it at its own board rank.
type rankGap string

const (
	crossProjectGap rankGap = "two projects' issues of one priority ranked equal"
	priorityGap     rankGap = "priority ordered before board rank"
	boardTieGap     rankGap = "two issues at one board place ranked equal"
	blockedByGap    rankGap = "no blocked_by prerequisite ranked up to the issue it blocks"
)

// rankGaps is every gap, in the order a report names them.
var rankGaps = []rankGap{crossProjectGap, priorityGap, boardTieGap, blockedByGap}

// rankTally counts each comparison a replay makes (Verification v33): it agreed; or it is a known failure of one of the
// four rank gaps, which never counts as agreement; or it differs otherwise, which fails the replay. logged holds each
// known failure logged, so stale posts compared again in later states log it once. A tally that keeps its known
// failures (keep), one replay's among replays that run at once, logs none: kept holds each in the order the replay
// met it, and merge logs them, so a test logs each known failure once, where a run of its replays one after another
// would. base is the base's CompareRank as the probe found it (rankBase): on a base with the one board order no
// difference is a known failure (classify, allowance).
type rankTally struct {
	compared, agreed, differed int
	known                      map[rankGap]int
	logged                     map[string]bool
	keep                       bool
	kept                       []keptFailure
	base                       rankBase
}

// keptFailure is a known failure a tally kept: the key it is logged once by, and its line.
type keptFailure struct{ key, line string }

// newRankTally is a tally on the base this test runs on (baseRank).
func newRankTally() rankTally { return newRankTallyOn(baseRank()) }

// newRankTallyOn is a tally on the base the probe found as base.
func newRankTallyOn(base rankBase) rankTally {
	return rankTally{known: map[rankGap]int{}, logged: map[string]bool{}, base: base}
}

// count counts one comparison's outcome, a known failure under gap.
func (r *rankTally) count(o rankOutcome, gap rankGap) {
	r.compared++
	switch o {
	case agreed:
		r.agreed++
	case knownRankFailure:
		r.known[gap]++
	default:
		r.differed++
	}
}

// log logs line, a known failure, the first time the replay meets it by key; a tally that keeps its known failures
// keeps it instead.
func (r *rankTally) log(t *testing.T, key, line string) {
	t.Helper()
	if r.logged[key] {
		return
	}
	r.logged[key] = true
	if r.keep {
		r.kept = append(r.kept, keptFailure{key: key, line: line})
		return
	}
	t.Log(line)
}

// merge adds o, the tally of a replay that ran apart from r's, to r, and logs each known failure o kept that r has
// not logged, in the order o met them. A test that merges its replays' tallies in the order it starts them logs the
// lines a run of them one after another logs.
func (r *rankTally) merge(t *testing.T, o *rankTally) {
	t.Helper()
	r.compared += o.compared
	r.agreed += o.agreed
	r.differed += o.differed
	for gap, n := range o.known {
		r.known[gap] += n
	}
	for _, k := range o.kept {
		r.log(t, k.key, k.line)
	}
}

func (r *rankTally) knownFailures() int {
	n := 0
	for _, k := range r.known {
		n += k
	}
	return n
}

// knownByGap is each gap's known failures of known, in rankGaps' order, for a log line.
func knownByGap(known map[rankGap]int) string {
	parts := make([]string, 0, len(rankGaps))
	for _, gap := range rankGaps {
		parts = append(parts, fmt.Sprintf("%d where %s", known[gap], gap))
	}
	return strings.Join(parts, ", ")
}

// report logs what's denominators (Verification v33): every comparison, those that agreed, the known failures, a line
// for each rank gap's, and the comparisons that differed otherwise; the base the probe found; and the full result,
// which stays FAIL while a known failure remains, since a PASS of the test covers every comparison but the known
// failures, and claims no more. On a base with the one board order a known failure fails the test (allowance).
func (r *rankTally) report(t *testing.T, what string) {
	t.Helper()
	t.Logf("%s: %d comparisons: %d agree with the model; %d are known failures of the rank, none of them counted as agreement (%s); %d differ otherwise",
		what, r.compared, r.agreed, r.knownFailures(), knownByGap(r.known), r.differed)
	for _, gap := range rankGaps {
		t.Logf("%s, known failures where %s: %d", what, gap, r.known[gap])
	}
	t.Logf("%s, the base: %s", what, r.base.found)
	if err := r.allowance(); err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if n := r.knownFailures(); n > 0 {
		t.Logf("%s, full conformance: FAIL: %d comparisons give the rank control's verdict, not the model's, while the base's CompareRank keeps the old rank; this test's result covers every other comparison and claims no full conformance (Verification v33)",
			what, n)
		return
	}
	t.Logf("%s, full conformance: not claimed: this run compared no known failure of the rank, and the test covers only what Verification v33 scopes it to", what)
}

// allowance is an error where the tally counts a known failure of the rank on a base whose CompareRank has
// the one board order: the allowance of known failures holds only while the base keeps the old rank, so there each
// is a failure. classify gives none there; this holds every tally to it, however its known failures were counted.
func (r *rankTally) allowance() error {
	if n := r.knownFailures(); n > 0 && r.base.oneRank {
		return fmt.Errorf("%d comparisons are counted as known failures of the rank (%s), and the base's CompareRank has the one board order, so each is a failure", n, knownByGap(r.known))
	}
	return nil
}

// closedGap is what a difference adds where the code gives the rank control's answer on a base with the one board
// order (classify): the gap it would be a known failure of on a base with the old rank, and that it is a failure here.
func closedGap(gap rankGap) string {
	if gap == "" {
		return ""
	}
	return fmt.Sprintf("; the code gives the rank control's answer, a known failure of the rank (%s) on the old rank, and a failure on this base, whose CompareRank has the one board order", gap)
}

// rankBase is the base's CompareRank as rankProbe found it when the test ran: whether it has the one board order,
// ordering two issues at one board place by creation time, the earlier above, then by key (oneRank),
// and what the probe wrote and found, for the log (found). The replays' allowance of known rank failures holds only
// on a base without it. On a base with that order a difference the code's old rank would cause is a failure
// (classify, allowance).
type rankBase struct {
	oneRank bool
	found   string
}

// baseRank is rankProbe's answer for the base this test binary was built from, found once.
var baseRank = sync.OnceValue(rankProbe)

// rankProbe asks the base's CompareRank to order two issues of one project at one priority and one board place:
// one created an hour before another whose key is earlier in byte order, and two created at one time. The base has the
// one rank where the one created first ranks above, and, created at one time, the earlier key does, each both ways
// round. It builds each DeliveryRank by reflection (writeOwnRank), so it compiles against a DeliveryRank that holds
// the board rank alone (a base with the old comparator) and against one that holds an own rank with its creation
// time too (after it, Ranked): the key, the board rank and the creation time go into whichever fields the base has.
func rankProbe() rankBase {
	early := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	var wrote []string
	at := func(key string, created time.Time) mergewindow.DeliveryRank {
		r := mergewindow.DeliveryRank{Known: true, HasIssue: true}
		wrote = writeOwnRank(reflect.ValueOf(&r).Elem(), key, "PROBE", "m", created, "")
		return r
	}
	above := func(a, b mergewindow.DeliveryRank) bool {
		return mergewindow.CompareRank(a, b) == mergewindow.Above && mergewindow.CompareRank(b, a) == mergewindow.Below
	}
	byCreation := above(at("PROBE-2", early), at("PROBE-1", late))
	byKey := above(at("PROBE-1", early), at("PROBE-2", early))
	b := rankBase{oneRank: byCreation && byKey}
	rank := "the old rank, so a difference its rank gaps cause is a known failure of the rank"
	if b.oneRank {
		rank = "the one board order, so no difference is a known failure of the rank"
	}
	b.found = fmt.Sprintf("the probe wrote DeliveryRank's %s for two issues of one project and priority at one board place; CompareRank ranks the one created first above one with an earlier key: %t, and of two created at one time the earlier key above: %t; the base's CompareRank has %s",
		strings.Join(wrote, ", "), byCreation, byKey, rank)
	return b
}

// writeOwnRank writes an issue's own rank, its key, project, board rank and creation time, into v, a DeliveryRank or an
// IssueFacts of the base, and answers the fields it wrote, each by its path under v: each field of v, and of each
// struct v holds, by its name on either base: the key into IssueKey or Issue, the project into Project, the board rank
// into BoardRank, Board or Rank, each a string, and the creation time into a time.Time CreatedAt. A field v does not
// have takes nothing, so where the base's type holds no creation time, the issue gets none.
func writeOwnRank(v reflect.Value, key, project, board string, created time.Time, path string) []string {
	var wrote []string
	for i := range v.NumField() {
		field, f := v.Type().Field(i), v.Field(i)
		if !field.IsExported() {
			continue
		}
		name := path + field.Name
		switch {
		case f.Type() == reflect.TypeFor[time.Time]():
			if field.Name != "CreatedAt" {
				continue
			}
			f.Set(reflect.ValueOf(created))
		case f.Kind() == reflect.String:
			switch field.Name {
			case "IssueKey", "Issue":
				f.SetString(key)
			case "Project":
				f.SetString(project)
			case "BoardRank", "Board", "Rank":
				f.SetString(board)
			default:
				continue
			}
		case f.Kind() == reflect.Struct:
			wrote = append(wrote, writeOwnRank(f, key, project, board, created, name+".")...)
			continue
		default:
			continue
		}
		wrote = append(wrote, name)
	}
	return wrote
}

// codeUnreadCategories is the category of each unread fact the code names, each once, sorted. The
// model names facts by category (README, "Record coverage and gaps"); the code names them in the text
// its check run shows, which judge, Ready and BuildSnapshot write. A subject's own readiness fact that
// was not read is the text Ready gives it (ready.go, approvalReadiness: "the state of #n at <head>",
// "the reviews of #n", "the checks of #n at <head>"), which judge adds to the subject's own unread
// facts (window.go, judge: unread.add(w.readiness[i].Unread)); each is the category of its first
// words, as the model's own unread readiness fact is (modelUnreadCategories).
// A repository the window cannot judge as a whole is the model's one fact `repository`: one
// never read completely, "GitHub not read yet", or one whose last complete read is older than
// GitHubReadBound, "GitHub not read since <time>" (snapshot.go, notReadYet and giveWay), which judge names
// for each subject not queued (window.go, judge: unread: []string{w.s.Unread}).
func codeUnreadCategories(facts []string) ([]string, error) {
	var categories []string
	for _, fact := range facts {
		var category string
		switch {
		case strings.HasPrefix(fact, "the stack of #"):
			category = "stack"
		case strings.HasPrefix(fact, "the state of #"):
			category = "state"
		case strings.HasPrefix(fact, "the conflict of #"):
			category = "conflict"
		case strings.HasPrefix(fact, "the Dispatch issue of #"):
			category = "issue"
		case strings.HasPrefix(fact, "the delivery rank of the Dispatch issue of #"):
			switch {
			case strings.Contains(fact, "model unread issue"):
				category = "issue"
			default:
				category = "blocked-by"
			}
			if strings.Contains(fact, "model unread blocked-by") && !slices.Contains(categories, "blocked-by") {
				categories = append(categories, "blocked-by")
			}
		case strings.HasPrefix(fact, "the reviews of #"):
			category = "reviews"
		case strings.HasPrefix(fact, "the checks of #"):
			category = "checks"
		case fact == "GitHub not read yet", strings.HasPrefix(fact, "GitHub not read since "):
			category = "repository"
		default:
			return nil, fmt.Errorf("the code names the unread fact %q, which no category of the model names", fact)
		}
		if !slices.Contains(categories, category) {
			categories = append(categories, category)
		}
	}
	slices.Sort(categories)
	return categories, nil
}

// modelUnreadCategories names each model unread category once. Failed issue-link and own-rank
// reads both name issue uncertainty; dependency-source failures and cycles remain blocked-by.
func modelUnreadCategories(facts []string) ([]string, error) {
	var categories []string
	for _, fact := range facts {
		category := fact
		switch fact {
		case "stack", "state", "conflict", "issue", "blocked-by", "reviews", "checks", "repository":
		case "rank":
			category = "issue"
		default:
			return nil, fmt.Errorf("the model names the unread fact %q, which the replay does not map", fact)
		}
		if !slices.Contains(categories, category) {
			categories = append(categories, category)
		}
	}
	slices.Sort(categories)
	return categories, nil
}

// The model's trunk and its one required check: TRUNK and REQUIRED in merge_window.qnt.
const (
	modelTrunk    = "main"
	modelRequired = "ci-ok"
)

// modelNoPriority is the model's priority of an issue with no priority: 5, after every priority it
// assigns (merge_window.qnt, noPriority; README, "Record coverage and gaps").
const modelNoPriority = 5

// The model's read gap (READ_GAP): READ_GAP read gaps are GitHubReadBound, so an age of READ_GAP is at the bound and
// one past it gives way (R8).
const modelReadGap = 1

// The results a check can have at the model's checks head (merge_window.qnt, CHECK_RESULTS; the window's spec at
// version 41, R2). Ready requires every required check passed; a running or missing check is not passed.
const (
	modelPassed  = "passed"
	modelFailed  = "failed"
	modelRunning = "running"
	modelMissing = "missing"
)

// checksWith is the check names with result at p's checks head, sorted.
func (p modelPull) checksWith(result string) []string {
	var names []string
	for name, got := range p.checkResults {
		if got == result {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// checkResult is check name's result at p's checks head: a check p's record does not name has not run there
// (merge_window.qnt, checkResult).
func (p modelPull) checkResult(name string) string {
	if r, ok := p.checkResults[name]; ok {
		return r
	}
	return modelMissing
}

// modelNow is the time the replay builds its snapshots at, which the model's read age counts back from
// (modelSnapshot).
var modelNow = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

// modelCreationOrigin fixes CREATED's zero at the original seven-key mapping's origin.
// Appending keys leaves every existing creation timestamp unchanged.
var modelCreationOrigin = modelNow.Add(-7 * time.Hour)

// modelIssueKeys is every issue key of the model, in creation order (merge_window.qnt, CREATED).
// ACME-10 was created last despite sorting before ACME-2 in byte order.
var modelIssueKeys = []string{"", "A", "ACME-1", "ACME-2", "ACME-3", "B", "EXAMPLE-1", "ACME-10"}

// modelCreatedAt is when the model's issue key was created: an hour apart from modelCreationOrigin,
// in modelIssueKeys' order, at or before modelNow. Two issues at one board place rank by creation time, then key.
// Their keys never decide because each creation time is distinct.
// A key the model's CREATED does not order has none.
func modelCreatedAt(key string) (time.Time, error) {
	i := slices.Index(modelIssueKeys, key)
	if i < 0 {
		return time.Time{}, fmt.Errorf("the model names the issue key %q, which merge_window.qnt's CREATED does not order", key)
	}
	return modelCreationOrigin.Add(time.Duration(i) * time.Hour), nil
}

// modelCommitPrefix begins the SHA the replay gives each model commit: heads, approved commits and
// checks heads.
const modelCommitPrefix = "model-commit-"

func modelCommit(c int) string { return modelCommitPrefix + strconv.Itoa(c) }

func modelCommitOf(sha string) (int, bool) {
	rest, ok := strings.CutPrefix(sha, modelCommitPrefix)
	if !ok {
		return 0, false
	}
	c, err := strconv.Atoi(rest)
	return c, err == nil
}

// modelPullUnread is the production name of each unread fact the model keeps on a pull request.
var modelPullUnread = map[string]string{"reviews": mergewindow.UnreadReviews, "checks": mergewindow.UnreadChecks}

// modelSnapshot maps every model issue's raw facts, including issues of closed or landed pull
// requests, through the canonical delivery-rank resolver. Model blocks are inverted into the
// dependent issue's BlockedBy; finished is the issue's status, not its pull request's status.
// No native stack lending is applied here: the production window lends along its landing runs.
// Only open pull requests are snapshot subjects. Approval proofs, checks at the current head,
// stale stack reads, the complete-read clock and queue order retain their production mapping.
// The configured cap is projected through QueueCaps.Apply using the recorded required-window gate.
func modelSnapshot(f modelFacts) (mergewindow.Snapshot, error) {
	now := modelNow
	read := now.Add(-time.Duration(f.readAge) * mergewindow.GitHubReadBound / modelReadGap)
	in := mergewindow.SnapshotInput{
		Repo: "acme/widgets", DefaultBranch: modelTrunk, BaseSHA: "model-base-" + strconv.Itoa(f.base),
		RequiredChecks: []string{modelRequired}, Issues: map[string]mergewindow.IssueFacts{},
	}
	if f.windowRequired {
		in.RequiredChecks = append(in.RequiredChecks, mergewindow.CheckRunName)
	}
	if f.everRead {
		in.ReadAt, in.QueueReadAt = &read, &read
	}
	raw := map[string]deliveryrank.Fact{}
	priorities := map[string]*int{}
	records := map[string]modelRank{}
	for _, n := range sortedKeys(f.prs) {
		p, r := f.prs[n], f.prs[n].rank
		if p.number != n {
			return mergewindow.Snapshot{}, fmt.Errorf("the model's pull request %d is numbered %d", n, p.number)
		}
		if p.status != "open" && p.status != "closed" && p.status != "landed" {
			return mergewindow.Snapshot{}, fmt.Errorf("#%d has the status %q, which the model does not declare", n, p.status)
		}
		if !r.known && r.unread != "rank" && r.unread != "issue" && r.unread != "blocked-by" {
			return mergewindow.Snapshot{}, fmt.Errorf("#%d's rank has the unmapped unread fact %q", n, r.unread)
		}
		if !r.hasIssue {
			continue
		}
		if r.issueKey == "" {
			return mergewindow.Snapshot{}, fmt.Errorf("#%d's rank has an issue with no key", n)
		}
		r.blocks = slices.Clone(r.blocks)
		slices.Sort(r.blocks)
		r.blocks = slices.Compact(r.blocks)
		if r.known {
			r.unread = ""
		}
		if previous, held := records[r.issueKey]; held && !reflect.DeepEqual(previous, r) {
			return mergewindow.Snapshot{}, fmt.Errorf("the model gives issue %s inconsistent raw facts", r.issueKey)
		}
		records[r.issueKey] = r
		created, err := modelCreatedAt(r.issueKey)
		if err != nil {
			return mergewindow.Snapshot{}, err
		}
		status := "in_progress"
		if r.finished {
			status = "done"
		}
		raw[r.issueKey] = deliveryrank.Fact{
			Own:    deliveryrank.Base{Issue: r.issueKey, Project: r.project, Board: r.boardRank, CreatedAt: created},
			Status: status, BlockedBy: []string{}, Unread: r.unread,
		}
		if r.priority != modelNoPriority {
			priority := r.priority
			priorities[r.issueKey] = &priority
		}
	}
	for key, r := range records {
		for _, dependent := range r.blocks {
			fact, held := raw[dependent]
			if !held {
				// The model's complete issue universe is the issues its PRS carry, even
				// closed ones. A key outside it has no issue facts and lends no rank.
				continue
			}
			fact.BlockedBy = append(fact.BlockedBy, key)
			raw[dependent] = fact
		}
	}
	for _, n := range sortedKeys(f.prs) {
		if p := f.prs[n]; p.queued {
			in.Queue = append(in.Queue, mergewindow.QueueEntry{Number: n, Position: len(in.Queue) + 1, Head: modelCommit(p.head)})
		}
	}
	for _, n := range sortedKeys(f.prs) {
		p := f.prs[n]
		if p.status != "open" {
			continue
		}
		pr := mergewindow.PullRequest{
			Number: n, Head: modelCommit(p.head), FactsHead: modelCommit(p.factsHead), HeadRef: p.headRef, BaseRef: p.baseRef,
			Draft: p.draft, Queued: p.queued, Conflicting: p.baseConflict, StackKnown: true,
		}
		if p.checksHead != 0 && p.checksHead == p.head {
			pr.ChecksHead = modelCommit(p.checksHead)
			pr.PassedChecks, pr.RunningChecks, pr.FailedChecks = p.checksWith(modelPassed), p.checksWith(modelRunning), p.checksWith(modelFailed)
		}
		for _, c := range p.approvals {
			// The snapshot path calls Ready without the evaluator. The model's carriedFrom is its
			// base-merge suffix proof, including resolutions, as ready_test.go supplies Approval.Proof.
			ready := c == p.head || slices.Contains(p.carriedFrom, c)
			pr.Approvals = append(pr.Approvals, mergewindow.Approval{
				Reviewer: "model", Commit: modelCommit(c), Proof: mergewindow.Readiness{Ready: ready},
			})
		}
		if p.stack != 0 {
			pr.Stack = &mergewindow.StackPlace{Number: p.stack, Trunk: modelTrunk}
		}
		for _, fact := range p.unread {
			name, ok := modelPullUnread[fact]
			if !ok {
				return mergewindow.Snapshot{}, fmt.Errorf("#%d has the unread fact %q, which the replay does not map", n, fact)
			}
			pr.Unread = append(pr.Unread, name)
		}
		if !p.stackKnown {
			pr.Unread = append(pr.Unread, mergewindow.UnreadStack)
		}
		in.PullRequests = append(in.PullRequests, mergewindow.SnapshotPullRequest{PullRequest: pr})
		row := &in.PullRequests[len(in.PullRequests)-1]
		r := p.rank
		if r.hasIssue {
			row.IssueKey, row.CheckedAt = r.issueKey, &now
		} else if r.known {
			row.CheckedAt = &now
		}
	}
	keys := mergewindow.IssueKeys(in.PullRequests)
	var ranks deliveryrank.Each
	if len(keys) <= deliveryrank.MaxCandidates {
		var err error
		ranks, err = deliveryrank.RankEach(keys, raw, func(string, bool) bool { return true })
		if err != nil {
			return mergewindow.Snapshot{}, err
		}
	}
	in.Issues = mergewindow.RankedIssues(keys, ranks, priorities)
	// Preserve source categories after the kernel has decided which ranks are unread.
	// This walk labels failures only; it neither ranks issues nor changes the resolver's answer.
	for key, refusal := range ranks.Unread {
		if refusal.Code == deliveryrank.RankInputMissing {
			continue
		}
		issue := in.Issues[key]
		categories := map[string]bool{}
		if refusal.Code == deliveryrank.RankBound {
			categories["blocked-by"] = true
		}
		seen := map[string]bool{}
		for next := []string{key}; len(next) > 0; {
			source := next[len(next)-1]
			next = next[:len(next)-1]
			if seen[source] {
				continue
			}
			seen[source] = true
			fact := raw[source]
			switch fact.Unread {
			case "rank", "issue":
				categories["issue"] = true
			case "blocked-by":
				categories["blocked-by"] = true
			}
			if fact.Status == "done" {
				continue
			}
			for dependent, other := range raw {
				if other.Status != "done" && slices.Contains(other.BlockedBy, source) {
					next = append(next, dependent)
				}
			}
		}
		if len(categories) == 0 && refusal.Code == deliveryrank.RankInputUnread {
			categories["issue"] = true
		}
		for _, category := range []string{"issue", "blocked-by"} {
			if categories[category] {
				issue.Unread += "; model unread " + category
			}
		}
		in.Issues[key] = issue
	}
	s := mergewindow.BuildSnapshot(in, now)
	if !f.everRead {
		s = mergewindow.GiveWayUnreadSince(s, read, now)
	}
	if f.queueCap > 0 {
		s = mergewindow.QueueCaps{s.Repo: f.queueCap}.Apply(s)
	}
	return s, nil
}

// modelAnswers is the conflict worker's answer to every question Needed asks of s, from the model's
// facts f: an error where the model holds the pair's answer unread, a conflict where its relation has
// the pair, and clean otherwise. The model's answer for a layer does not depend on the layer below it
// (README, "Record coverage and gaps"), so Below is not read.
func modelAnswers(s mergewindow.Snapshot, f modelFacts) (mergewindow.Answers, error) {
	a := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		head, headOK := modelCommitOf(q.Head)
		protected, protectedOK := modelCommitOf(q.Protected)
		if !headOK || !protectedOK {
			return nil, fmt.Errorf("the code asks about %q and %q, which are no model heads", q.Head, q.Protected)
		}
		pair := [2]int{head, protected}
		answer := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
		switch {
		case f.unreadConflicts[pair]:
			answer.Verdict, answer.Error = conflicts.VerdictError, "the model's answer for this pair was not read"
		case f.conflicts[pair]:
			answer.Verdict, answer.Files = conflicts.VerdictConflict, []string{"model.txt"}
		}
		a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = answer
	}
	return a, nil
}

// modelUnreadKinds is every category of unread fact the verdict replay must compare (codeUnreadCategories).
var modelUnreadKinds = []string{"checks", "conflict", "issue", "reviews", "stack", "state"}

// modelReplayCount counts what the replay compared, so a run that compared nothing of a kind fails.
// states and heads count comparisons: a state repeats the posts of the last evaluation until the next
// one, and every trace starts with the start's posts, so the same post is compared in many states.
// members, kinds, holders, queueHeld and unread count the pull request verdicts that agreed with the
// model; a known failure of the rank counts in none of them (Verification v33). distinct holds each post
// compared once, by its head, its facts and its verdict, and the distinct counts are of those posts' pull
// request verdicts. queueHeld counts the agreed pull request verdicts that name a holder queued in the
// facts the verdict was judged on, which R25 holds at any rank. capped, pastGap and neverRead count the
// head verdicts compared on facts with a queue cap, with a read age past the read gap, and of a
// repository never read completely; baseConflicted counts those compared on facts where an open pull request outside
// the queue conflicts with the base, which Ready refuses, and queuedBaseConflicted those where one in the queue does,
// which stays ready. rank tallies every comparison: agreed, a known failure of the rank, or another difference
// (rankTally); admissions tallies the admission list's (compareAdmissions). A replay that runs at once with
// others counts on its own, and merge adds every field of it to the test's.
type modelReplayCount struct {
	states, heads, members, holders, queueHeld int
	capped, pastGap, neverRead                 int
	baseConflicted, queuedBaseConflicted       int
	kinds, unread                              map[string]int // agreed pull request verdicts by kind, and naming each unread category
	distinct                                   map[string]modelPost
	distinctKinds                              map[string]int
	distinctUnread                             map[string]int
	rank                                       rankTally
	admissions                                 admissionTally
}

// admissionTally counts the admission list's comparisons, one for each head compared (compareAdmissions): those
// that agree with the entries the model's verdict implies; those where the model's verdict cannot say whether the
// cap judged the head and the code's entries are one of the two it allows (admissionWant.maybe), counted apart from
// agreement; the known failures of the rank, by gap; and those that differ otherwise.
type admissionTally struct {
	compared, agreed, undecided, differed int
	known                                 map[rankGap]int
}

func (a *admissionTally) add(b admissionTally) {
	a.compared += b.compared
	a.agreed += b.agreed
	a.undecided += b.undecided
	for gap, n := range b.known {
		a.known[gap] += n
	}
	a.differed += b.differed
}

func (a *admissionTally) knownFailures() int {
	n := 0
	for _, k := range a.known {
		n += k
	}
	return n
}

func newModelReplayCount() *modelReplayCount {
	return &modelReplayCount{kinds: map[string]int{}, unread: map[string]int{}, distinct: map[string]modelPost{},
		distinctKinds: map[string]int{}, distinctUnread: map[string]int{}, rank: newRankTally(),
		admissions: admissionTally{known: map[rankGap]int{}}}
}

// member counts one pull request verdict that agreed with the model, judged on facts f.
func (c *modelReplayCount) member(v modelMember, f modelFacts) {
	c.members++
	c.kinds[v.kind]++
	if len(v.holders) > 0 {
		c.holders++
	}
	if slices.ContainsFunc(v.holders, func(q int) bool { return f.prs[q].queued }) {
		c.queueHeld++
	}
	categories, _ := modelUnreadCategories(v.unread)
	for _, category := range categories {
		c.unread[category]++
	}
}

// on counts a head verdict compared on facts f by the facts of the queue cap, the read gap and the base conflict.
func (c *modelReplayCount) on(f modelFacts) {
	if f.enforcedCap() > 0 {
		c.capped++
	}
	if f.readAge > modelReadGap {
		c.pastGap++
	}
	if !f.everRead {
		c.neverRead++
	}
	outside, queued := false, false
	for _, p := range f.prs {
		if p.status == "open" && p.baseConflict {
			outside, queued = outside || !p.queued, queued || p.queued
		}
	}
	if outside {
		c.baseConflicted++
	}
	if queued {
		c.queuedBaseConflicted++
	}
}

// post counts p, a post compared, once for each distinct post.
func (c *modelReplayCount) post(p modelPost) {
	c.distinctPost(fmt.Sprintf("%d %+v %+v %t", p.head, p.facts, p.members, p.passes), p)
}

// distinctPost counts p, the post of key, unless a post of key is counted already.
func (c *modelReplayCount) distinctPost(key string, p modelPost) {
	if _, ok := c.distinct[key]; ok {
		return
	}
	c.distinct[key] = p
	for _, n := range sortedKeys(p.members) {
		m := p.members[n]
		c.distinctKinds[m.kind]++
		categories, _ := modelUnreadCategories(m.unread)
		for _, category := range categories {
			c.distinctUnread[category]++
		}
	}
}

// merge adds o, the count of a replay that ran apart from c's, to c: every count, each distinct post of o's that c
// has not counted, the admission list's tally, and the rank's, whose known failures it logs (rankTally.merge).
func (c *modelReplayCount) merge(t *testing.T, o *modelReplayCount) {
	t.Helper()
	c.states += o.states
	c.heads += o.heads
	c.members += o.members
	c.holders += o.holders
	c.queueHeld += o.queueHeld
	c.capped += o.capped
	c.pastGap += o.pastGap
	c.neverRead += o.neverRead
	c.baseConflicted += o.baseConflicted
	c.queuedBaseConflicted += o.queuedBaseConflicted
	for kind, n := range o.kinds {
		c.kinds[kind] += n
	}
	for category, n := range o.unread {
		c.unread[category] += n
	}
	for key, p := range o.distinct {
		c.distinctPost(key, p)
	}
	c.admissions.add(o.admissions)
	c.rank.merge(t, &o.rank)
}

// summary logs what the replay compared, and its denominators and full result (rankTally.report).
func (c *modelReplayCount) summary(t *testing.T, what string) {
	t.Helper()
	t.Logf("%s compared %d states and %d head verdicts; %d pull request verdicts agreed with the model, by kind %v: %d naming a holder, %d naming a queued holder, naming each unread category %v",
		what, c.states, c.heads, c.members, c.kinds, c.holders, c.queueHeld, c.unread)
	t.Logf("of them, %d distinct posts, whose pull request verdicts are by kind %v, naming each unread category %v",
		len(c.distinct), c.distinctKinds, c.distinctUnread)
	t.Logf("%s, the queue cap and the read gap: %d head verdicts compared on facts with a queue cap, %d past the read gap, %d of a repository never read; pull request verdicts that agreed with the model: waits-for-cap %d, waits-for-layer %d, gives-way %d; of the distinct posts' pull request verdicts: waits-for-cap %d, waits-for-layer %d, gives-way %d",
		what, c.capped, c.pastGap, c.neverRead, c.kinds["waits-for-cap"], c.kinds["waits-for-layer"], c.kinds["gives-way"],
		c.distinctKinds["waits-for-cap"], c.distinctKinds["waits-for-layer"], c.distinctKinds["gives-way"])
	t.Logf("%s, the base conflict: %d head verdicts compared on facts where an open pull request outside the queue conflicts with the base, %d where one in the queue does",
		what, c.baseConflicted, c.queuedBaseConflicted)
	a := c.admissions
	t.Logf("%s, the admission list: %d heads compared: %d agree with the entries the model's verdict implies; %d where the model's verdict cannot say whether the cap judged the head, each Not judged on a rank alone, and the code lists all or none of them; %d are known failures of the rank (%s); %d differ otherwise",
		what, a.compared, a.agreed, a.undecided, a.knownFailures(), knownByGap(a.known), a.differed)
	if n := a.knownFailures(); n > 0 && c.rank.base.oneRank {
		t.Errorf("%s, the admission list: %d heads are counted as known failures of the rank (%s), and the base's CompareRank has the one board order, so each is a failure",
			what, n, knownByGap(a.known))
	}
	c.rank.report(t, what)
}

// require fails the test unless the replay agreed with the model on a verdict of each kind, one naming a
// holder, one held by a queued entry, and one naming an unread fact of each category, and compared the
// cap, past-gap, never-read and base-conflict facts: a replay that compared none could not have failed on them.
func (c *modelReplayCount) require(t *testing.T) {
	t.Helper()
	c.summary(t, "the verdict replay")
	for _, kind := range []string{"free", "held", "not-judged", "queued", "waits-for-cap", "waits-for-layer", "gives-way"} {
		if c.kinds[kind] == 0 {
			t.Errorf("could not compare: the replay agreed on no %s verdict", kind)
		}
	}
	for what, n := range map[string]int{"a queue cap": c.capped, "a read age past the gap": c.pastGap, "a repository never read": c.neverRead,
		"an open pull request outside the queue that conflicts with the base": c.baseConflicted,
		"a queued pull request that conflicts with the base":                  c.queuedBaseConflicted} {
		if n == 0 {
			t.Errorf("could not compare: the replay compared no head verdict on facts with %s", what)
		}
	}
	if c.holders == 0 {
		t.Error("could not compare: the replay agreed on no verdict that names a holder")
	}
	if c.queueHeld == 0 {
		t.Error("could not compare: the replay agreed on no verdict held by an entry already in the merge queue (R25)")
	}
	for _, category := range modelUnreadKinds {
		if c.unread[category] == 0 {
			t.Errorf("could not compare: the replay agreed on no verdict with %s unread", category)
		}
	}
}

// The model's records, as merge_window.qnt declares them, that the replay reads.
type (
	modelRank struct {
		known     bool
		unread    string
		hasIssue  bool
		issueKey  string
		project   string
		boardRank string
		priority  int
		blocks    []string
		finished  bool
	}
	modelPull struct {
		number       int
		head         int
		factsHead    int
		checksHead   int
		stack        int
		headRef      string
		baseRef      string
		status       string
		draft        bool
		queued       bool
		stackKnown   bool
		baseConflict bool
		approvals    []int
		carriedFrom  []int
		resolvedFrom []int
		checkResults map[string]string
		unread       []string
		rank         modelRank
	}
	modelFacts struct {
		prs             map[int]modelPull
		conflicts       map[[2]int]bool
		unreadConflicts map[[2]int]bool
		base            int
		queueCap        int
		windowRequired  bool
		readAge         int
		everRead        bool
	}
	modelMember struct {
		kind       string
		holders    []int
		unread     []string
		wait       mergewindow.CapWait
		lowerLayer int
	}
	// modelPost is a verdict the model posted at head, and the facts it was computed from.
	modelPost struct {
		head    int
		facts   modelFacts
		members map[int]modelMember
		passes  bool
	}
	// modelVerdict is a head's verdict as the model records it (HeadVerdict): each pull request's, and whether the head
	// passes.
	modelVerdict struct {
		members map[int]modelMember
		passes  bool
	}
	// modelControl is the rank control of the posts on facts (merge_window.qnt, rankControlAt): the verdicts the model's
	// own definitions give there, at each head a subject is at, under each of the rank control's rules (controlVerdicts).
	// A difference from a post is a known failure of the rank only where the code gives the code rule's verdict
	// (classify).
	modelControl struct {
		facts                             modelFacts
		code, oneOrder, ownBoard, ownRank map[int]modelVerdict
	}
	// controlVerdicts is a head's verdict under each rule of the rank control: the retained old comparator
	// (code), the code's with two projects' issues of one priority in one board order
	// (oneOrder), the model's rule with no blocked_by rule and two issues at one board place equal (ownBoard), and the
	// model's rule with no blocked_by rule (ownRank).
	controlVerdicts struct{ code, oneOrder, ownBoard, ownRank modelVerdict }
)

// at supplies a counterfactual only for the exact facts used by this post, and only where each rule gives one.
func (c *modelControl) at(p modelPost) (controlVerdicts, bool) {
	if c == nil || !reflect.DeepEqual(c.facts, p.facts) {
		return controlVerdicts{}, false
	}
	code, okCode := c.code[p.head]
	oneOrder, okOneOrder := c.oneOrder[p.head]
	ownBoard, okOwnBoard := c.ownBoard[p.head]
	ownRank, okOwnRank := c.ownRank[p.head]
	return controlVerdicts{code: code, oneOrder: oneOrder, ownBoard: ownBoard, ownRank: ownRank},
		okCode && okOneOrder && okOwnBoard && okOwnRank
}

// The fields of each record the replay reads, every field merge_window.qnt declares: a record with
// another field fails the replay, so a fact the model adds cannot pass unread. The fields of the
// queue cap and the read gap (facts' queueCap, windowRequired, readAge and everRead; a verdict's wait and
// lowerLayer) are read, the facts into the code's inputs (modelSnapshot) and the verdict's into the
// code's verdict (modelWaitFields), and compared. The base-conflict, conflict-resolving-merge, check-result
// and blocked_by fields are strict too: modelSnapshot maps the readiness inputs, and the rank control keeps
// the base's missing blocked_by rule separate from readiness.
// A rank control (rankControl) is merge_window.qnt's RankControl.
var (
	modelPostedFields  = []string{"present", "head", "facts", "verdict"}
	modelVerdictFields = []string{"members", "passes"}
	modelMemberFields  = []string{"number", "kind", "holders", "unread", "wait", "lowerLayer"}
	modelFactsFields   = []string{"prs", "conflicts", "unreadConflicts", "base", "queueCap", "windowRequired", "readAge", "everRead"}
	modelPullFields    = []string{"number", "head", "factsHead", "headRef", "baseRef", "draft", "queued", "status", "baseConflict", "approvals", "carriedFrom", "resolvedFrom", "checkResults", "checksHead", "stack", "stackKnown", "rank", "unread"}
	modelRankFields    = []string{"known", "unread", "hasIssue", "issueKey", "project", "priority", "boardRank", "blocks", "finished"}
	modelControlFields = []string{"present", "facts", "code", "oneOrder", "ownBoard", "ownRank"}
)

// modelWaitFields is each field of a verdict's wait for the queue cap, by the model's name (merge_window.qnt,
// CapWait = { length, cap, above }), and the field of the code's CapWait it is (PullRequestVerdict.Wait): the
// fields the decoder reads, and the one table of their names. A verdict's lowerLayer is the code's LowerLayer.
var modelWaitFields = map[string]func(*mergewindow.CapWait) *int{
	"length": func(w *mergewindow.CapWait) *int { return &w.Length },
	"cap":    func(w *mergewindow.CapWait) *int { return &w.Cap },
	"above":  func(w *mergewindow.CapWait) *int { return &w.Above },
}

// modelDecoder reads the model's records out of the values modelreplay decoded, keeping the first
// value that is not the shape merge_window.qnt declares.
type modelDecoder struct{ err error }

func (d *modelDecoder) failf(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf(format, args...)
	}
}

// posts is every verdict the state v posted that is present, by head.
func (d *modelDecoder) posts(v modelreplay.Value) []modelPost {
	state, ok := v.(modelreplay.Record)
	if !ok {
		d.failf("state: want a record, got %T", v)
		return nil
	}
	var posts []modelPost
	for _, e := range d.entries(state["posted"], "state.posted") {
		head := d.integer(e.Key, "a key of state.posted")
		path := "state.posted[" + strconv.Itoa(head) + "]"
		posted := d.record(e.Value, path, modelPostedFields)
		if !d.flag(posted["present"], path+".present") {
			continue
		}
		if at := d.integer(posted["head"], path+".head"); at != head {
			d.failf("%s.head is %d", path, at)
		}
		verdict := d.verdict(posted["verdict"], path+".verdict")
		posts = append(posts, modelPost{head: head, facts: d.facts(posted["facts"], path+".facts"), members: verdict.members, passes: verdict.passes})
	}
	slices.SortFunc(posts, func(a, b modelPost) int { return cmp.Compare(a.head, b.head) })
	return posts
}

// verdict is the head verdict v at path: each member's verdict by number, and whether the head passes. A member's
// kind is one of the seven the model declares (modelKinds names each), and its wait for the queue cap is read field
// by field into the code's CapWait (modelWaitFields).
func (d *modelDecoder) verdict(v modelreplay.Value, path string) modelVerdict {
	r := d.record(v, path, modelVerdictFields)
	out := modelVerdict{members: map[int]modelMember{}, passes: d.flag(r["passes"], path+".passes")}
	for _, m := range d.entries(r["members"], path+".members") {
		n := d.integer(m.Key, "a key of "+path+".members")
		mpath := path + ".members[" + strconv.Itoa(n) + "]"
		member := d.record(m.Value, mpath, modelMemberFields)
		if number := d.integer(member["number"], mpath+".number"); number != n {
			d.failf("%s.number is %d", mpath, number)
		}
		kind := d.text(member["kind"], mpath+".kind")
		switch kind {
		case "free", "held", "not-judged", "queued", "waits-for-cap", "waits-for-layer", "gives-way":
		default:
			d.failf("%s.kind is %q, which the model does not declare", mpath, kind)
		}
		names := sortedKeys(modelWaitFields)
		fields := d.record(member["wait"], mpath+".wait", names)
		var wait mergewindow.CapWait
		for _, name := range names {
			*modelWaitFields[name](&wait) = d.integer(fields[name], mpath+".wait."+name)
		}
		out.members[n] = modelMember{kind: kind, holders: d.ints(member["holders"], mpath+".holders"),
			unread: d.texts(member["unread"], mpath+".unread"), wait: wait, lowerLayer: d.integer(member["lowerLayer"], mpath+".lowerLayer")}
	}
	return out
}

// control is the rank control v at path (merge_window.qnt, RankControl), or nil where it is not present: a state that
// owes no evaluation records none. It reads the verdicts of each of the control's rules.
func (d *modelDecoder) control(v modelreplay.Value, path string) *modelControl {
	r := d.record(v, path, modelControlFields)
	if !d.flag(r["present"], path+".present") {
		return nil
	}
	verdicts := func(name string) map[int]modelVerdict {
		out := map[int]modelVerdict{}
		for _, e := range d.entries(r[name], path+"."+name) {
			head := d.integer(e.Key, "a key of "+path+"."+name)
			out[head] = d.verdict(e.Value, path+"."+name+"["+strconv.Itoa(head)+"]")
		}
		return out
	}
	return &modelControl{facts: d.facts(r["facts"], path+".facts"), code: verdicts("code"), oneOrder: verdicts("oneOrder"),
		ownBoard: verdicts("ownBoard"), ownRank: verdicts("ownRank")}
}

// facts is the facts v, their queue cap and read age among them. Their cap is none (0) or a number of places, and
// their read age a count of read gaps.
func (d *modelDecoder) facts(v modelreplay.Value, path string) modelFacts {
	r := d.record(v, path, modelFactsFields)
	f := modelFacts{prs: map[int]modelPull{}, conflicts: d.pairs(r["conflicts"], path+".conflicts"),
		unreadConflicts: d.pairs(r["unreadConflicts"], path+".unreadConflicts"), base: d.integer(r["base"], path+".base"),
		queueCap: d.integer(r["queueCap"], path+".queueCap"), readAge: d.integer(r["readAge"], path+".readAge"),
		windowRequired: d.flag(r["windowRequired"], path+".windowRequired"),
		everRead:       d.flag(r["everRead"], path+".everRead")}
	if f.queueCap < 0 {
		d.failf("%s.queueCap is %d, which is no cap: the model's are 0, for none, and a number of places", path, f.queueCap)
	}
	if f.readAge < 0 {
		d.failf("%s.readAge is %d, which counts no read gaps", path, f.readAge)
	}
	for _, e := range d.entries(r["prs"], path+".prs") {
		n := d.integer(e.Key, "a key of "+path+".prs")
		f.prs[n] = d.pull(e.Value, path+".prs["+strconv.Itoa(n)+"]")
	}
	return f
}

func (f modelFacts) enforcedCap() int {
	if f.windowRequired {
		return f.queueCap
	}
	return 0
}

func (d *modelDecoder) pull(v modelreplay.Value, path string) modelPull {
	r := d.record(v, path, modelPullFields)
	rank := d.record(r["rank"], path+".rank", modelRankFields)
	p := modelPull{
		number: d.integer(r["number"], path+".number"), head: d.integer(r["head"], path+".head"),
		factsHead: d.integer(r["factsHead"], path+".factsHead"), checksHead: d.integer(r["checksHead"], path+".checksHead"),
		stack: d.integer(r["stack"], path+".stack"), headRef: d.text(r["headRef"], path+".headRef"),
		baseRef: d.text(r["baseRef"], path+".baseRef"), status: d.text(r["status"], path+".status"),
		draft: d.flag(r["draft"], path+".draft"), queued: d.flag(r["queued"], path+".queued"),
		baseConflict: d.flag(r["baseConflict"], path+".baseConflict"), resolvedFrom: d.ints(r["resolvedFrom"], path+".resolvedFrom"),
		stackKnown: d.flag(r["stackKnown"], path+".stackKnown"), approvals: d.ints(r["approvals"], path+".approvals"),
		carriedFrom: d.ints(r["carriedFrom"], path+".carriedFrom"), checkResults: d.results(r["checkResults"], path+".checkResults"),
		unread: d.texts(r["unread"], path+".unread"),
		rank: modelRank{
			known: d.flag(rank["known"], path+".rank.known"), unread: d.text(rank["unread"], path+".rank.unread"),
			hasIssue: d.flag(rank["hasIssue"], path+".rank.hasIssue"), issueKey: d.text(rank["issueKey"], path+".rank.issueKey"),
			project: d.text(rank["project"], path+".rank.project"), boardRank: d.text(rank["boardRank"], path+".rank.boardRank"),
			priority: d.integer(rank["priority"], path+".rank.priority"), blocks: d.texts(rank["blocks"], path+".rank.blocks"),
			finished: d.flag(rank["finished"], path+".rank.finished"),
		},
	}
	return p
}

// results is the map v of check names to results at path, each one of the model's four (merge_window.qnt,
// CHECK_RESULTS).
func (d *modelDecoder) results(v modelreplay.Value, path string) map[string]string {
	out := map[string]string{}
	for _, e := range d.entries(v, path) {
		name := d.text(e.Key, "a key of "+path)
		result := d.text(e.Value, path+"["+name+"]")
		switch result {
		case modelPassed, modelFailed, modelRunning, modelMissing:
		default:
			d.failf("%s[%s] is %q, which is no check result of the model", path, name, result)
		}
		out[name] = result
	}
	return out
}

// record is v as a record with exactly the fields names.
func (d *modelDecoder) record(v modelreplay.Value, path string, names []string) modelreplay.Record {
	r, ok := v.(modelreplay.Record)
	if !ok {
		d.failf("%s: want a record, got %T", path, v)
		return nil
	}
	for _, name := range names {
		if _, ok := r[name]; !ok {
			d.failf("%s has no field %q", path, name)
		}
	}
	if len(r) != len(names) {
		var other []string
		for name := range r {
			if !slices.Contains(names, name) {
				other = append(other, name)
			}
		}
		slices.Sort(other)
		d.failf("%s has the fields %v, which the replay does not read", path, other)
	}
	return r
}

func (d *modelDecoder) entries(v modelreplay.Value, path string) modelreplay.Map {
	m, ok := v.(modelreplay.Map)
	if !ok {
		d.failf("%s: want a map, got %T", path, v)
	}
	return m
}

func (d *modelDecoder) integer(v modelreplay.Value, path string) int {
	n, ok := v.(*big.Int)
	if !ok || !n.IsInt64() || int64(int(n.Int64())) != n.Int64() {
		d.failf("%s: want an int, got %T %v", path, v, v)
		return 0
	}
	return int(n.Int64())
}

func (d *modelDecoder) text(v modelreplay.Value, path string) string {
	s, ok := v.(string)
	if !ok {
		d.failf("%s: want a string, got %T", path, v)
	}
	return s
}

func (d *modelDecoder) flag(v modelreplay.Value, path string) bool {
	b, ok := v.(bool)
	if !ok {
		d.failf("%s: want a bool, got %T", path, v)
	}
	return b
}

func (d *modelDecoder) set(v modelreplay.Value, path string) modelreplay.Set {
	s, ok := v.(modelreplay.Set)
	if !ok {
		d.failf("%s: want a set, got %T", path, v)
	}
	return s
}

// ints is the set v of ints, sorted.
func (d *modelDecoder) ints(v modelreplay.Value, path string) []int {
	s := d.set(v, path)
	out := make([]int, 0, len(s))
	for _, x := range s {
		out = append(out, d.integer(x, "an element of "+path))
	}
	slices.Sort(out)
	return out
}

// intList is the list v of ints, in its original order.
func (d *modelDecoder) intList(v modelreplay.Value, path string) []int {
	values, ok := v.(modelreplay.List)
	if !ok {
		d.failf("%s: want a list, got %T", path, v)
	}
	ns := make([]int, len(values))
	for k, n := range values {
		ns[k] = d.integer(n, fmt.Sprintf("%s[%d]", path, k))
	}
	return ns
}

// texts is the set v of strings, sorted.
func (d *modelDecoder) texts(v modelreplay.Value, path string) []string {
	s := d.set(v, path)
	out := make([]string, 0, len(s))
	for _, x := range s {
		out = append(out, d.text(x, "an element of "+path))
	}
	slices.Sort(out)
	return out
}

// pairs is the set v of (int, int) tuples.
func (d *modelDecoder) pairs(v modelreplay.Value, path string) map[[2]int]bool {
	out := map[[2]int]bool{}
	for _, x := range d.set(v, path) {
		t, ok := x.(modelreplay.Tuple)
		if !ok || len(t) != 2 {
			d.failf("an element of %s: want a pair, got %T %v", path, x, x)
			continue
		}
		out[[2]int{d.integer(t[0], "a pair of "+path), d.integer(t[1], "a pair of "+path)}] = true
	}
	return out
}

// sortedKeys is m's keys, sorted.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
