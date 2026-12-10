package graphstore

// Temporary instrumentation, never committed: a bounded trace of the
// write-path map resolver on selected planted fixtures. Each hook the resolver
// calls is a method of a nil *mapTrace unless TestWritePathMapTrace attaches
// one, so the analysis runs as it does without the trace.

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/tools/go/ssa"
)

// mapTraceActive is the trace newMapDependencyInvocations attaches; it is nil
// outside TestWritePathMapTrace. mapTraceUsed keeps a process to one fixture.
var (
	mapTraceActive *mapTrace
	mapTraceUsed   bool
)

const (
	mapTraceWall        = 45 * time.Second
	mapTraceTickLimit   = 8_000_000
	mapTraceHeapLimit   = 3 << 29 // 1.5 GiB
	mapTraceHeapEvery   = 4096
	mapTraceEventLimit  = 4 << 20
	mapTraceRingSize    = 256
	mapTraceTopRows     = 20
	mapTraceStackCap    = 1 << 16
	mapTraceIDCap       = 1 << 20
	mapTraceDistinctCap = 1 << 18
	mapTraceCopyKeyCap  = 1 << 20
	mapTraceTableCap    = 4096
	mapTraceStateCap    = 1 << 17
	mapTraceEdgeCap     = 64
	mapTraceEdgeTotal   = 1 << 18
	mapTraceClassCap    = 64
)

type mapTraceCounter int

const (
	traceCSummaryNew mapTraceCounter = iota
	traceCSummaryHit
	traceCSummaryHitInProgress
	traceCCallerNotEvaluating
	traceCSummaryNonRoot
	traceCShadowRootOnly
	traceCPass
	traceCPassChanged
	traceCComponentRound
	traceCFinalize
	traceCFinalizeMembers
	traceCShadowLowDisagrees
	traceCAncestorRead
	traceCConsumerFinalizedFirst
	traceCStaleConsumer
	traceCEdges
	traceCEdgesRefused
	traceCApply
	traceCApplyPendingHit
	traceCApplySameCalleeMiss
	traceCApplyCyclic
	traceCApplyFinal
	traceCApplyZeroInput
	traceCApplyAgain
	traceCApplyOnce
	traceCApplyOnceUnchanged
	traceCStoresScanned
	traceCStoresAdded
	traceCEffectsScanned
	traceCEffectsAdded
	traceCGuardLive
	traceCGuardDead
	traceCConcatRepeated
	traceCOfHit
	traceCOfMiss
	traceCOfResult
	traceCSettleEffects
	traceCLoadAt
	traceCLoadCut
	traceCLoadCutContents
	traceCLoadCutTransformed
	traceCLoadCutOther
	traceCLoadCutUnlocated
	traceCContentsScanned
	traceCLift
	traceCGlobalHit
	traceCGlobalCut
	traceCGlobalComputed
	traceCGlobalUncached
	traceCGlobalUsersRead
	traceCThroughGlobals
	traceCEagerBlocks
	traceCEagerGlobals
	traceCEagerUsers
	traceCEagerSummaries
	traceCPendingStores
	traceCTaintNew
	traceCTaintFinishedReaders
	traceCTaintBuildingReaders
	traceCRestart
	traceCRoot
	traceCInvocationCreated
	traceCInvocationHit
	traceCInvocationQuiet
	traceCInvocationChildren
	traceCInvocationRepeated
	traceCReadersSkipped
	traceCLateFacts
	traceCRecursionDeferred
	traceCContentsCalls
	traceCContentsUnchanged
	traceCContentsCovered
	traceCContentsPartial
	traceCContentsSelected
	traceCContentsCompared
	traceCContentsInserted
	traceCContentsNanos
	traceCContentsSelectNanos
	traceCContentsSaturated
	traceCApplyOnceNanos
	traceCApplyOnceRepeat
	traceCApplyOnceSaturated
	traceCCopyThroughGlobal
	traceCCopyCandidates
	traceCCopyCandidatesOwnCell
	traceCCopyClassSaturated
	traceCCopyRequests
	traceCCopyLookups
	traceCCopyLookupsPresent
	traceCCopyBasesMax
	traceCCopyValuesMax
	traceCCopyRepeatRequests
	traceCCopyRepeatLookups
	traceCCopyRepeatAbsent
	traceCCopyRepeatEffects
	traceCCopyRepeatMerges
	traceCCopyGuardVariants
	traceCCopyKeysSaturated
	traceCCount
)

var mapTraceCounterNames = [traceCCount]string{
	traceCSummaryNew:             "summary.new",
	traceCSummaryHit:             "summary.hit",
	traceCSummaryHitInProgress:   "summary.hit_in_progress",
	traceCCallerNotEvaluating:    "summary.stack_top_is_not_evaluating",
	traceCSummaryNonRoot:         "summary.non_root_return",
	traceCShadowRootOnly:         "shadow.root_where_real_is_not",
	traceCPass:                   "pass.runs",
	traceCPassChanged:            "pass.changed",
	traceCComponentRound:         "component.rounds",
	traceCFinalize:               "finalize.components",
	traceCFinalizeMembers:        "finalize.members",
	traceCShadowLowDisagrees:     "finalize.shadow_low_below_root",
	traceCAncestorRead:           "finalize.member_read_in_progress_ancestor",
	traceCConsumerFinalizedFirst: "finalize.consumer_finalized_before_producer",
	traceCStaleConsumer:          "finalize.producer_grew_after_finalized_consumer_passed",
	traceCEdges:                  "shadow.edges",
	traceCEdgesRefused:           "shadow.edges_refused",
	traceCApply:                  "apply.entered",
	traceCApplyPendingHit:        "apply.pending_hit",
	traceCApplySameCalleeMiss:    "apply.same_callee_miss",
	traceCApplyCyclic:            "apply.cyclic",
	traceCApplyFinal:             "apply.final",
	traceCApplyZeroInput:         "apply.zero_input",
	traceCApplyAgain:             "apply.loop_again",
	traceCApplyOnce:              "applyOnce.runs",
	traceCApplyOnceUnchanged:     "applyOnce.unchanged",
	traceCStoresScanned:          "applyOnce.stores_scanned",
	traceCStoresAdded:            "applyOnce.heap_stores_added",
	traceCEffectsScanned:         "applyEffects.effects_scanned",
	traceCEffectsAdded:           "applyOnce.outcome_effects_added",
	traceCGuardLive:              "guard.live",
	traceCGuardDead:              "guard.dead",
	traceCConcatRepeated:         "applyEffects.concat_repeated",
	traceCOfHit:                  "of.memo_hit",
	traceCOfMiss:                 "of.memo_miss",
	traceCOfResult:               "of.result_applications",
	traceCSettleEffects:          "settle.effects",
	traceCLoadAt:                 "loadAt.attempts",
	traceCLoadCut:                "loadAt.cut",
	traceCLoadCutContents:        "loadAt.cut_contents_route",
	traceCLoadCutTransformed:     "loadAt.cut_lift_or_global_route",
	traceCLoadCutOther:           "loadAt.cut_other_route",
	traceCLoadCutUnlocated:       "loadAt.cut_route_unlocated",
	traceCContentsScanned:        "contents.stores_scanned",
	traceCLift:                   "lift.calls",
	traceCGlobalHit:              "globalContents.cache_hit",
	traceCGlobalCut:              "globalContents.active_cut",
	traceCGlobalComputed:         "globalContents.computed",
	traceCGlobalUncached:         "globalContents.result_not_cached",
	traceCGlobalUsersRead:        "globalContents.users_read",
	traceCThroughGlobals:         "storesThroughGlobals.calls",
	traceCEagerBlocks:            "storesThroughGlobals.eager_blocks",
	traceCEagerGlobals:           "storesThroughGlobals.globals_holding_code",
	traceCEagerUsers:             "storesThroughGlobals.users_summarised",
	traceCEagerSummaries:         "storesThroughGlobals.summaries_built",
	traceCPendingStores:          "storesThroughGlobals.pending_stores_read",
	traceCTaintNew:               "taint.new",
	traceCTaintFinishedReaders:   "taint.finished_readers",
	traceCTaintBuildingReaders:   "taint.building_readers",
	traceCRestart:                "restart.sweeps",
	traceCRoot:                   "root.resolved",
	traceCInvocationCreated:      "invocation.created",
	traceCInvocationHit:          "invocation.key_hit",
	traceCInvocationQuiet:        "invocation.quiet_hit",
	traceCInvocationChildren:     "invocation.child_targets",
	traceCInvocationRepeated:     "invocation.concat_repeat_under_cycle_rule",
	traceCReadersSkipped:         "globals.readers_skipped",
	traceCLateFacts:              "globals.late_facts",
	traceCRecursionDeferred:      "recursion.deferred",
	traceCContentsCalls:          "contents.calls",
	traceCContentsUnchanged:      "contents.unchanged_length_calls",
	traceCContentsCovered:        "contents.covered_matches",
	traceCContentsPartial:        "contents.partial_matches",
	traceCContentsSelected:       "contents.rest_select_matches",
	traceCContentsCompared:       "contents.union_compared",
	traceCContentsInserted:       "contents.union_inserted",
	traceCContentsNanos:          "contents.nanoseconds",
	traceCContentsSelectNanos:    "contents.select_nanoseconds",
	traceCContentsSaturated:      "contents.keys_saturated",
	traceCApplyOnceNanos:         "applyOnce.nanoseconds",
	traceCApplyOnceRepeat:        "applyOnce.unchanged_repeats",
	traceCApplyOnceSaturated:     "applyOnce.keys_saturated",
	traceCCopyThroughGlobal:      "applyOnce.stores_through_global",
	traceCCopyCandidates:         "applyOnce.copy_candidates_no_input_no_cell",
	traceCCopyCandidatesOwnCell:  "applyOnce.copy_candidates_no_input_no_callee_cell",
	traceCCopyClassSaturated:     "applyOnce.copy_class_saturated",
	traceCCopyRequests:           "copy.requests",
	traceCCopyLookups:            "copy.lookups",
	traceCCopyLookupsPresent:     "copy.lookups_present",
	traceCCopyBasesMax:           "copy.bases_max",
	traceCCopyValuesMax:          "copy.values_max",
	traceCCopyRepeatRequests:     "copy.repeat_requests",
	traceCCopyRepeatLookups:      "copy.repeat_lookups",
	traceCCopyRepeatAbsent:       "copy.repeat_lookups_absent",
	traceCCopyRepeatEffects:      "copy.repeat_effects_added",
	traceCCopyRepeatMerges:       "copy.repeat_effect_merges",
	traceCCopyGuardVariants:      "copy.guard_variants",
	traceCCopyKeysSaturated:      "copy.keys_saturated",
}

// The causes of a summary's growth: each site that sets summary.changed.
const (
	traceGrowReach uint8 = iota
	traceGrowDefine
	traceGrowTuple
	traceGrowReturn
	traceGrowTaint
	traceGrowStore
	traceGrowEscape
	traceGrowEffectMerge
	traceGrowEffect
	traceGrowInvoked
	traceGrowTaintReader
	traceGrowCount
)

var mapTraceGrowNames = [traceGrowCount]string{
	traceGrowReach:       "reach",
	traceGrowDefine:      "define",
	traceGrowTuple:       "tuple",
	traceGrowReturn:      "return",
	traceGrowTaint:       "taint",
	traceGrowStore:       "store",
	traceGrowEscape:      "escape",
	traceGrowEffectMerge: "effect_merge",
	traceGrowEffect:      "effect",
	traceGrowInvoked:     "invoked",
	traceGrowTaintReader: "taint_reader",
}

type mapTraceTableID int

const (
	traceTPasses mapTraceTableID = iota
	traceTPassesChanged
	traceTGrowth
	traceTComponentRounds
	traceTCallerNotEvaluating
	traceTApplyCallee
	traceTApplyCalleeHeap
	traceTApplyDistinct
	traceTApplyPendingHit
	traceTApplyAgain
	traceTSameCalleeMiss
	traceTZeroInput
	traceTStoresScanned
	traceTEffectsScanned
	traceTUnchanged
	traceTLoadAt
	traceTLoadDistinct
	traceTLoadCutRoute
	traceTGlobalContents
	traceTGlobalUncached
	traceTEagerUsersByGlobal
	traceTEagerUserSummaries
	traceTEagerUserNanos
	traceTInvocation
	traceTInvocationHit
	traceTInvocationRepeat
	traceTAncestorRead
	traceTStaleConsumer
	traceTApplyOnceNanos
	traceTApplyOnceScanned
	traceTApplyOnceAdded
	traceTApplyOnceRepeat
	traceTCopyThroughGlobal
	traceTCopyCandidates
	traceTCount
)

// Each table's name says what its key holds, in order.
var mapTraceTableNames = [traceTCount]string{
	traceTPasses:              "pass.runs by function",
	traceTPassesChanged:       "pass.changed by function",
	traceTGrowth:              "growth by function | cause",
	traceTComponentRounds:     "component.rounds by root function",
	traceTCallerNotEvaluating: "summary.stack_top_is_not_evaluating by stack top | evaluating",
	traceTApplyCallee:         "apply.entered by callee",
	traceTApplyCalleeHeap:     "apply.entered by callee | heap",
	traceTApplyDistinct:       "apply.distinct_keys by callee",
	traceTApplyPendingHit:     "apply.pending_hit by callee",
	traceTApplyAgain:          "apply.loop_again by callee",
	traceTSameCalleeMiss:      "apply.same_callee_miss by callee",
	traceTZeroInput:           "apply.zero_input by callee | heap",
	traceTStoresScanned:       "applyOnce.stores_scanned by callee",
	traceTEffectsScanned:      "applyOnce.effects_scanned by callee",
	traceTUnchanged:           "applyOnce.unchanged by callee",
	traceTLoadAt:              "loadAt.attempts by heap function",
	traceTLoadDistinct:        "loadAt.distinct_keys by heap function",
	traceTLoadCutRoute:        "loadAt.cut by heap function | route",
	traceTGlobalContents:      "globalContents.computed by global and path",
	traceTGlobalUncached:      "globalContents.result_not_cached by global and path",
	traceTEagerUsersByGlobal:  "storesThroughGlobals.users by global",
	traceTEagerUserSummaries:  "storesThroughGlobals.summaries_built by user",
	traceTEagerUserNanos:      "storesThroughGlobals.nanoseconds by user",
	traceTInvocation:          "invocation.created by function | heap",
	traceTInvocationHit:       "invocation.key_hit by function | heap",
	traceTInvocationRepeat:    "invocation.concat_repeat_discarded by child function",
	traceTAncestorRead:        "finalize.member_read_in_progress_ancestor by member | producer",
	traceTStaleConsumer:       "finalize.producer_grew_after_finalized_consumer_passed by consumer | producer",
	traceTApplyOnceNanos:      "applyOnce.nanoseconds (inclusive) by callee | heap",
	traceTApplyOnceScanned:    "applyOnce.stores_scanned by callee | heap",
	traceTApplyOnceAdded:      "applyOnce.stores_added by callee | heap",
	traceTApplyOnceRepeat:     "applyOnce.unchanged_repeats by callee | heap",
	traceTCopyThroughGlobal:   "applyOnce.stores_through_global by callee | heap",
	traceTCopyCandidates:      "applyOnce.copy_candidates_no_input_no_cell by callee | heap",
}

// mapTraceTableFunctions is how many function names each table's key holds.
var mapTraceTableFunctions = [traceTCount]int{
	traceTPasses: 1, traceTPassesChanged: 1, traceTGrowth: 1, traceTComponentRounds: 1,
	traceTCallerNotEvaluating: 2, traceTApplyCallee: 1, traceTApplyCalleeHeap: 2, traceTApplyDistinct: 1,
	traceTApplyPendingHit: 1, traceTApplyAgain: 1, traceTSameCalleeMiss: 1, traceTZeroInput: 2,
	traceTStoresScanned: 1, traceTEffectsScanned: 1, traceTUnchanged: 1, traceTLoadAt: 1, traceTLoadDistinct: 1,
	traceTLoadCutRoute: 1, traceTEagerUserSummaries: 1, traceTEagerUserNanos: 1, traceTInvocation: 2,
	traceTInvocationHit: 2, traceTInvocationRepeat: 1, traceTAncestorRead: 2, traceTStaleConsumer: 2,
	traceTApplyOnceNanos: 2, traceTApplyOnceScanned: 2, traceTApplyOnceAdded: 2, traceTApplyOnceRepeat: 2,
	traceTCopyThroughGlobal: 2, traceTCopyCandidates: 2,
}

type mapTraceHistogramID int

const (
	traceHInvocationInput0Depth mapTraceHistogramID = iota
	traceHInvocationSamePair
	traceHLoadPathSegments
	traceHLoadBaseDepth
	traceHGrowthDepth
	traceHCopyCrossProduct
	traceHCount
)

// A histogram's bucket is its value, and its last bucket every value of 32 or
// more; copy.cross_product's bucket is its value's bit length (histogramLog2).
var mapTraceHistogramNames = [traceHCount]string{
	traceHInvocationInput0Depth: "invocation.input0_max_chain_depth",
	traceHInvocationSamePair:    "invocation.active_same_function_heap",
	traceHLoadPathSegments:      "loadAt.path_segments",
	traceHLoadBaseDepth:         "loadAt.base_chain_depth",
	traceHGrowthDepth:           "growth.new_fact_chain_depth",
	traceHCopyCrossProduct:      "copy.cross_product",
}

type mapTraceClass int

const (
	traceEPhase mapTraceClass = iota
	traceESummaryNew
	traceECallerNotEvaluating
	traceEPassRepeat
	traceEComponentRound
	traceEFinalize
	traceEShadowLow
	traceEAncestorRead
	traceEStaleConsumer
	traceEApply
	traceEApplyZeroInput
	traceESameCalleeMiss
	traceEApplyAgain
	traceELoadAt
	traceELoadCut
	traceEGlobalCut
	traceEGlobalComputed
	traceEGlobalUncached
	traceEEagerUser
	traceEEagerDone
	traceETaint
	traceERestart
	traceERoot
	traceEInvocation
	traceEInvocationRepeat
	traceECount
)

var mapTraceClassNames = [traceECount]string{
	traceEPhase:               "phase",
	traceESummaryNew:          "summary.new",
	traceECallerNotEvaluating: "summary.stack_top_is_not_evaluating",
	traceEPassRepeat:          "pass.repeat",
	traceEComponentRound:      "component.round",
	traceEFinalize:            "finalize",
	traceEShadowLow:           "finalize.shadow_low_below_root",
	traceEAncestorRead:        "finalize.member_read_in_progress_ancestor",
	traceEStaleConsumer:       "finalize.producer_grew_after_finalized_consumer_passed",
	traceEApply:               "apply",
	traceEApplyZeroInput:      "apply.zero_input",
	traceESameCalleeMiss:      "apply.same_callee_miss",
	traceEApplyAgain:          "apply.loop_again",
	traceELoadAt:              "loadAt",
	traceELoadCut:             "loadAt.cut",
	traceEGlobalCut:           "globalContents.active_cut",
	traceEGlobalComputed:      "globalContents.computed",
	traceEGlobalUncached:      "globalContents.result_not_cached",
	traceEEagerUser:           "storesThroughGlobals.user",
	traceEEagerDone:           "storesThroughGlobals.users_done",
	traceETaint:               "taint.new",
	traceERestart:             "restart",
	traceERoot:                "root",
	traceEInvocation:          "invocation.created",
	traceEInvocationRepeat:    "invocation.concat_repeat_discarded",
}

// mapTraceClassLimit is how many events of class the stream holds.
func mapTraceClassLimit(class mapTraceClass) int64 {
	switch class {
	case traceEPhase, traceERestart:
		return 1024
	case traceEEagerUser:
		return 256
	case traceESameCalleeMiss:
		return 128
	}
	return mapTraceClassCap
}

const (
	traceFSummary uint8 = iota
	traceFPass
	traceFApply
	traceFApplyOnce
	traceFOf
	traceFLoadAt
	traceFContents
	traceFLift
	traceFGlobalContents
	traceFThroughGlobals
	traceFRoot
	traceFProject
	traceFInvocation
	traceFCount
)

var mapTraceFrameNames = [traceFCount]string{
	traceFSummary:        "summary",
	traceFPass:           "pass",
	traceFApply:          "apply",
	traceFApplyOnce:      "applyOnce",
	traceFOf:             "of",
	traceFLoadAt:         "loadAt",
	traceFContents:       "contents",
	traceFLift:           "lift",
	traceFGlobalContents: "globalContents",
	traceFThroughGlobals: "storesThroughGlobals",
	traceFRoot:           "root",
	traceFProject:        "projectCall",
	traceFInvocation:     "invocation",
}

const (
	traceScanStore uint8 = iota
	traceScanEffect
)

var mapTraceKindNames = [...]string{
	mapFactUnknown: "unknown", mapFactNil: "nil", mapFactData: "data", mapFactBool: "bool", mapFactFunc: "func",
	mapFactClosure: "closure", mapFactInput: "input", mapFactCell: "cell", mapFactGlobal: "global",
	mapFactAddress: "address", mapFactLoad: "load", mapFactSelect: "select", mapFactResult: "result",
	mapFactUnsafe: "unsafe", mapFactBounded: "bounded", mapFactTainted: "tainted",
}

// mapTraceStop is the panic a bound raises; only TestWritePathMapTrace
// recovers it, and only from its own trace.
type mapTraceStop struct{ trace *mapTrace }

type mapTraceKey struct {
	a, b int32
	s    string
}

// mapTraceTable counts by key, and refuses a new key past its cap.
type mapTraceTable struct {
	counts  map[mapTraceKey]int64
	refused int64
}

// add adds n at key and returns the key's count, or 0 when the table refused it.
func (table *mapTraceTable) add(key mapTraceKey, n int64) int64 {
	if count, ok := table.counts[key]; ok {
		table.counts[key] = count + n
		return count + n
	}
	if len(table.counts) >= mapTraceTableCap {
		table.refused += n
		return 0
	}
	table.counts[key] = n
	return n
}

// mapTraceSet holds distinct keys up to its cap, then counts each key it
// cannot hold as saturated.
type mapTraceSet[K comparable] struct {
	seen      map[K]struct{}
	saturated int64
}

func (set *mapTraceSet[K]) add(key K) bool {
	if _, ok := set.seen[key]; ok {
		return false
	}
	if len(set.seen) >= mapTraceDistinctCap {
		set.saturated++
		return false
	}
	set.seen[key] = struct{}{}
	return true
}

// mapTraceFrame is one entry of the active named stack.
type mapTraceFrame struct {
	kind    uint8
	fn      *ssa.Function
	heap    *ssa.Function
	list    *mapSetList
	fact    *mapFact
	summary *mapSummary
	path    string
	n       int
	rounds  int
}

// mapTraceRecord is one entry of the ring of the last events.
type mapTraceRecord struct {
	tick uint64
	what string
	fn   *ssa.Function
	heap *ssa.Function
	fact *mapFact
	list *mapSetList
	path string
	n    int
}

// mapTraceSummary is the shadow view of one summary: its passes, its growth,
// the low link the evaluating summary would give it, and the in-progress
// summaries it read and that read it.
type mapTraceSummary struct {
	passes, rounds          int
	passCauses              uint32
	passGrowth, passDepth   int
	lastGrowth, lastPassEnd uint64
	shadowLow               int
	producers, consumers    []*mapSummary
}

type mapTracePass struct {
	active            bool
	depth, evaluating int
}

type mapTraceOnce struct {
	active          bool
	depth           int
	stores, effects int
	callee          *mapSummary
	// The probe's view: when it began, its key, and whether everything the
	// last application at the key ended with is unchanged.
	start  int64
	key    mapTraceOnceKey
	repeat bool
}

// mapTraceOnceKey is an application's callee, heap and call site.
type mapTraceOnceKey struct {
	callee, heap *mapSummary
	site         ssa.CallInstruction
}

// mapTraceOnceSeen is what the last application at a key ended with.
type mapTraceOnceSeen struct {
	inputs                                               []*mapFactSet
	heapStores, heapEscapes, calleeStores, calleeEffects int
}

// mapTraceCopy is the callee-store copy applyOnce is making, if any: the
// addStores lookups made while it is active are its, repeat says its heap
// took the same request before, and effects is how many effects its heap held
// as it began.
type mapTraceCopy struct {
	active, repeat bool
	heap           *mapSummary
	effects        int
}

// mapTraceCopyKey is one copy request: the interned sorted id lists of its
// bases and values (copyList), its path, the guard it stores under and the
// call it copies at.
type mapTraceCopyKey struct {
	bases, values int32
	path          string
	guard         *mapGuard
	site          ssa.CallInstruction
}

// mapTraceTriple is a store's base, path and value, without its guard.
type mapTraceTriple struct {
	base  *mapFact
	path  string
	value *mapFact
}

// mapTraceCopyHeap is what one summary took while it is built: the copy
// requests made into it, and the triple of each store it holds.
type mapTraceCopyHeap struct {
	requests map[mapTraceCopyKey]struct{}
	triples  map[mapTraceTriple]struct{}
}

type mapTraceContentsKey struct {
	summary *mapSummary
	base    *mapFact
	path    string
}

// mapTraceContentsStat is what the reads of one key cost: list lengths, the
// reads whose list had not grown since the key's last read, matches by kind,
// union work and nanoseconds, with the part spent in selectAll.
type mapTraceContentsStat struct {
	calls, unchanged, lastLength, maxLength int64
	totalLength, covered, partial, selected int64
	compared, inserted, nanos, selectNanos  int64
}

// mapTraceContents is one read in progress, whose counts contents fills with
// integer additions only; a selectAll is timed, never a store.
type mapTraceContents struct {
	active                                         bool
	depth, length                                  int
	start, selectNanos                             int64
	key                                            mapTraceContentsKey
	covered, partial, selected, compared, inserted int64
}

// mapTraceMoment is when a growth of one kind last happened.
type mapTraceMoment struct {
	tick  uint64
	nanos int64
}

type mapTraceInvocation struct {
	active bool
	depth  int
	pair   [2]*ssa.Function
}

type mapTraceUser struct {
	active    bool
	start     time.Time
	summaries int
}

type mapTraceEager struct {
	start     time.Time
	summaries int
}

type mapTrace struct {
	fixture, dir string
	events       *os.File
	eventBytes   int
	writeErr     string

	resolver      *mapDependencyInvocations
	resolvers     int
	analysisStart time.Time
	phaseName     string
	sweepStarted  time.Duration
	doneAt        time.Duration

	ticks      uint64
	seq        uint64
	stopped    bool
	stopReason string
	report     []byte
	heapSample []metrics.Sample
	heap       uint64
	maxHeap    uint64

	counters        [traceCCount]int64
	grows           [traceGrowCount]int64
	ofKinds         [16]int64
	tables          [traceTCount]*mapTraceTable
	histograms      [traceHCount][33]int64
	classSeen       [traceECount]int64
	classEmitted    [traceECount]int64
	classSuppressed [traceECount]int64

	maxDepth, applyActive, maxApplyActive, maxApplyRounds int
	maxLoading, invocationActive, maxInvocationActive     int
	maxSamePair, maxSummaryStack                          int

	fnIDs       map[*ssa.Function]int32
	fnNames     []string
	fnRefused   int64
	globalNames map[*ssa.Global]string
	listIDs     map[*mapSetList]int32
	setIDs      map[*mapFactSet]int32
	idsRefused  int64

	applyKeys mapTraceSet[mapApplication]
	loadKeys  mapTraceSet[mapLoadKey]
	samePair  map[[2]*ssa.Function]int

	states        map[*mapSummary]*mapTraceSummary
	statesRefused int64
	edgeTotal     int
	evaluating    []*mapSummary

	stack        []mapTraceFrame
	depth        int
	stackDropped int64

	ring      [mapTraceRingSize]mapTraceRecord
	ringCount uint64

	eager       mapTraceEager
	currentUser *ssa.Function

	// The probe's bounded state (probeState): each map holds at most
	// mapTraceDistinctCap keys and counts the rest as saturated.
	contentsStats map[mapTraceContentsKey]*mapTraceContentsStat
	onceSeen      map[mapTraceOnceKey]*mapTraceOnceSeen
	copyClasses   map[*mapStore]uint8
	lastGrowth    [traceGrowCount]mapTraceMoment

	// The copy probe's state: the copy in progress; the requests and store
	// triples of each summary still being built, mapTraceCopyKeyCap entries
	// in all, dropped as it is finalized; the id lists the requests name, up
	// to mapTraceDistinctCap; and the scratch of a list's key.
	inCopy    mapTraceCopy
	copyHeaps map[*mapSummary]*mapTraceCopyHeap
	copyKeys  int
	copyLists map[string]int32
	copyIDs   []int
	copyBytes []byte

	// The watchdog reads only these, the immutable snapshot bytes and the
	// strings set before it starts.
	begun        atomic.Int64
	finished     atomic.Bool
	wantSnapshot atomic.Bool
	wallExceeded atomic.Bool
	latest       atomic.Pointer[[]byte]
	done         chan struct{}
	watching     sync.WaitGroup
}

// TestWritePathMapTrace runs one selected planted fixture under the trace:
// WRITE_PATH_MAP_TRACE names the fixture and WRITE_PATH_MAP_TRACE_DIR the
// directory of its events, snapshot and report. The fixture's own assertions
// run unchanged. A stop at a bound fails this test as a diagnostic result,
// never a pass of the fixture.
func TestWritePathMapTrace(t *testing.T) {
	fixture := os.Getenv("WRITE_PATH_MAP_TRACE")
	if fixture == "" {
		t.Skip("WRITE_PATH_MAP_TRACE names no fixture to trace")
	}
	dir := os.Getenv("WRITE_PATH_MAP_TRACE_DIR")
	if dir == "" {
		t.Fatal("WRITE_PATH_MAP_TRACE_DIR names no directory for the trace files")
	}
	run := map[string]func(*testing.T){
		"RecursiveSummaryReachesItsFixedPoint": TestWritePathMapRecursiveSummaryReachesItsFixedPoint,
		"DependencyRegistrationsStaySeparate":  TestWritePathMapDependencyRegistrationsStaySeparate,
		"CalledCallbackArgumentsKeepBindings":  TestWritePathMapCalledCallbackArgumentsKeepBindings,
		"GlobalCallbackMapsRemainVisible":      TestWritePathMapGlobalCallbackMapsRemainVisible,
		"JSONDependencyBodies":                 TestWritePathMapJSONDependencyBodiesKeepPlainDataSeparate,
	}[fixture]
	if run == nil {
		t.Fatalf("WRITE_PATH_MAP_TRACE=%q names none of the traced fixtures", fixture)
	}
	if mapTraceUsed {
		t.Fatal("this process already traced a fixture: trace one fixture per process")
	}
	mapTraceUsed = true
	tr, err := newMapTrace(dir, fixture)
	if err != nil {
		t.Fatal(err)
	}
	mapTraceActive = tr
	tr.watching.Add(1)
	go tr.watch()
	returned := false
	defer func() {
		mapTraceActive = nil
		outcome := "fixture_aborted"
		switch {
		case tr.stopped:
			outcome = "bounded_stop"
			if value := recover(); value == nil {
				outcome = "bounded_stop_swallowed"
			} else if stop, ok := value.(*mapTraceStop); !ok || stop.trace != tr {
				tr.finish(t, "panic_after_bounded_stop")
				panic(value)
			}
		case returned:
			outcome = "fixture_returned"
		}
		tr.finish(t, outcome)
		if tr.stopped {
			t.Errorf("%s: the trace stopped at its bound (%s) after %d ticks; this is a diagnostic result, never a pass of the fixture",
				fixture, tr.stopReason, tr.ticks)
		}
	}()
	run(t)
	returned = true
}

func newMapTrace(dir, fixture string) (*mapTrace, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	events, err := os.OpenFile(filepath.Join(dir, fixture+".events.jsonl"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	tr := &mapTrace{
		fixture: fixture, dir: dir, events: events,
		heapSample: []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}},
		fnIDs:      map[*ssa.Function]int32{}, fnNames: []string{"-"}, globalNames: map[*ssa.Global]string{},
		listIDs: map[*mapSetList]int32{}, setIDs: map[*mapFactSet]int32{},
		applyKeys: mapTraceSet[mapApplication]{seen: map[mapApplication]struct{}{}},
		loadKeys:  mapTraceSet[mapLoadKey]{seen: map[mapLoadKey]struct{}{}},
		samePair:  map[[2]*ssa.Function]int{}, states: map[*mapSummary]*mapTraceSummary{},
		contentsStats: map[mapTraceContentsKey]*mapTraceContentsStat{}, onceSeen: map[mapTraceOnceKey]*mapTraceOnceSeen{},
		copyHeaps: map[*mapSummary]*mapTraceCopyHeap{}, copyLists: map[string]int32{},
		copyClasses: map[*mapStore]uint8{},
		done:        make(chan struct{}),
	}
	for at := range tr.tables {
		tr.tables[at] = &mapTraceTable{counts: map[mapTraceKey]int64{}}
	}
	return tr, nil
}

func (tr *mapTrace) path(suffix string) string { return filepath.Join(tr.dir, tr.fixture+suffix) }

// watch asks for a snapshot each second and writes the latest one it has. It
// reads no resolver state: only the atomics and the immutable snapshot bytes.
func (tr *mapTrace) watch() {
	defer tr.watching.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var written *[]byte
	quiet := 0
	for {
		select {
		case <-tr.done:
			return
		case <-ticker.C:
		}
		tr.wantSnapshot.Store(true)
		begun := tr.begun.Load()
		if begun != 0 && !tr.finished.Load() && time.Since(time.Unix(0, begun)) >= mapTraceWall {
			tr.wallExceeded.Store(true)
		}
		if latest := tr.latest.Load(); latest != nil && latest != written {
			written = latest
			quiet = 0
			mapTraceWriteFile(tr.path(".snapshot.json"), *latest)
			continue
		}
		if begun != 0 && !tr.finished.Load() {
			quiet++
			if quiet == 10 {
				fmt.Fprintf(os.Stderr, "write-path trace watchdog: %s published no snapshot for 10s; the analysis is in a span with no trace tick\n", tr.fixture)
			}
		}
	}
}

// finish stops the watchdog and writes the report and the last snapshot.
func (tr *mapTrace) finish(t *testing.T, outcome string) {
	close(tr.done)
	tr.watching.Wait()
	if !tr.stopped || tr.report == nil {
		tr.report = tr.render(outcome)
	}
	mapTraceWriteFile(tr.path(".report.json"), tr.report)
	mapTraceWriteFile(tr.path(".snapshot.json"), tr.report)
	if err := tr.events.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "write-path trace: %v\n", err)
	}
	t.Logf("write-path trace %s: outcome %s; report %s; snapshot %s; events %s",
		tr.fixture, outcome, tr.path(".report.json"), tr.path(".snapshot.json"), tr.path(".events.jsonl"))
}

func mapTraceWriteFile(path string, body []byte) {
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, body, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "write-path trace: %v\n", err)
		return
	}
	if err := os.Rename(temporary, path); err != nil {
		fmt.Fprintf(os.Stderr, "write-path trace: %v\n", err)
	}
}

func (tr *mapTrace) off() bool { return tr == nil || tr.stopped }

// frameless is the depth a hook that pushes no frame returns, for its pop.
func (tr *mapTrace) frameless() int {
	if tr == nil {
		return 0
	}
	return tr.depth
}

func (tr *mapTrace) elapsed() time.Duration {
	if tr.analysisStart.IsZero() {
		return 0
	}
	return time.Since(tr.analysisStart)
}

// tick counts one unit of traced work and stops the analysis at a bound.
func (tr *mapTrace) tick() {
	tr.ticks++
	if tr.ticks >= mapTraceTickLimit {
		tr.stop("ticks: " + strconv.Itoa(mapTraceTickLimit))
	}
	if tr.ticks%mapTraceHeapEvery == 0 {
		tr.heap = tr.heapBytes()
		tr.maxHeap = max(tr.maxHeap, tr.heap)
		if tr.heap >= mapTraceHeapLimit {
			tr.stop("heap: " + strconv.FormatUint(tr.heap, 10) + " bytes")
		}
		if tr.elapsed() >= mapTraceWall {
			tr.stop("wall: " + mapTraceWall.String() + " of analysis")
		}
	}
	if tr.wallExceeded.Load() {
		tr.stop("wall: " + mapTraceWall.String() + " of analysis, by the watchdog")
	}
	if tr.wantSnapshot.Load() {
		tr.wantSnapshot.Store(false)
		tr.publish()
	}
}

func (tr *mapTrace) heapBytes() uint64 {
	metrics.Read(tr.heapSample)
	if tr.heapSample[0].Value.Kind() == metrics.KindUint64 {
		return tr.heapSample[0].Value.Uint64()
	}
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// stop renders the report while the stack is still active, writes it, and
// raises the sentinel.
func (tr *mapTrace) stop(reason string) {
	tr.stopReason = reason
	report := tr.render("bounded_stop")
	tr.report = report
	tr.latest.Store(&report)
	mapTraceWriteFile(tr.path(".report.json"), report)
	tr.stopped = true
	panic(&mapTraceStop{trace: tr})
}

func (tr *mapTrace) publish() {
	body := tr.render("running")
	tr.latest.Store(&body)
}

// sampled counts an occurrence of class and reports whether to stream it: the
// first 16, then each power of two, up to the class's limit.
func (tr *mapTrace) sampled(class mapTraceClass) bool {
	tr.classSeen[class]++
	seen := tr.classSeen[class]
	if seen > 16 && seen&(seen-1) != 0 {
		return false
	}
	return tr.allowed(class)
}

func (tr *mapTrace) allowed(class mapTraceClass) bool {
	if tr.classEmitted[class] >= mapTraceClassLimit(class) {
		tr.classSuppressed[class]++
		return false
	}
	return true
}

// emit streams one event line, and stops the analysis once the stream would
// pass its limit.
func (tr *mapTrace) emit(class mapTraceClass, fields map[string]any) {
	tr.classEmitted[class]++
	fields["class"] = mapTraceClassNames[class]
	fields["seen"] = tr.classSeen[class]
	fields["tick"] = tr.ticks
	fields["t"] = tr.elapsed().Seconds()
	line, err := json.Marshal(fields)
	if err != nil {
		line = []byte(`{"class":"marshal_error","error":` + strconv.Quote(err.Error()) + `}`)
	}
	line = append(line, '\n')
	if tr.eventBytes+len(line) > mapTraceEventLimit {
		tr.stop("events: " + strconv.Itoa(tr.eventBytes) + " bytes streamed")
	}
	tr.eventBytes += len(line)
	if _, err := tr.events.Write(line); err != nil && tr.writeErr == "" {
		tr.writeErr = err.Error()
	}
}

func (tr *mapTrace) record(record mapTraceRecord) {
	record.tick = tr.ticks
	tr.ring[tr.ringCount%mapTraceRingSize] = record
	tr.ringCount++
}

func (tr *mapTrace) histogram(id mapTraceHistogramID, value int) {
	tr.histograms[id][min(max(value, 0), 32)]++
}

// histogramLog2 counts value in the bucket of its bit length: bucket 0 holds
// 0, bucket k the values from 2^(k-1) to 2^k-1, and the last every value of
// 2^31 or more.
func (tr *mapTrace) histogramLog2(id mapTraceHistogramID, value int) {
	tr.histograms[id][min(bits.Len(uint(max(value, 0))), 32)]++
}

func (tr *mapTrace) push(frame mapTraceFrame) int {
	depth := tr.depth
	tr.depth++
	tr.maxDepth = max(tr.maxDepth, tr.depth)
	if len(tr.stack) < mapTraceStackCap && len(tr.stack) == depth {
		tr.stack = append(tr.stack, frame)
	} else {
		tr.stackDropped++
	}
	return depth
}

func (tr *mapTrace) pop(depth int) {
	if tr == nil {
		return
	}
	tr.depth = depth
	if len(tr.stack) > depth {
		tr.stack = tr.stack[:depth]
	}
}

func (tr *mapTrace) evaluatingTop() *mapSummary {
	if len(tr.evaluating) == 0 {
		return nil
	}
	return tr.evaluating[len(tr.evaluating)-1]
}

func (tr *mapTrace) state(summary *mapSummary) *mapTraceSummary {
	if summary == nil {
		return nil
	}
	if state := tr.states[summary]; state != nil {
		return state
	}
	if len(tr.states) >= mapTraceStateCap {
		tr.statesRefused++
		return nil
	}
	state := &mapTraceSummary{shadowLow: summary.index}
	tr.states[summary] = state
	return state
}

// edge records that consumer read producer while producer was in progress.
func (tr *mapTrace) edge(consumer, producer *mapSummary) {
	if consumer == producer {
		return
	}
	from, to := tr.state(consumer), tr.state(producer)
	if from == nil || to == nil {
		return
	}
	if !slices.Contains(from.producers, producer) {
		if len(from.producers) >= mapTraceEdgeCap || tr.edgeTotal >= mapTraceEdgeTotal {
			tr.counters[traceCEdgesRefused]++
		} else {
			from.producers = append(from.producers, producer)
			tr.edgeTotal++
			tr.counters[traceCEdges]++
		}
	}
	if !slices.Contains(to.consumers, consumer) {
		if len(to.consumers) >= mapTraceEdgeCap || tr.edgeTotal >= mapTraceEdgeTotal {
			tr.counters[traceCEdgesRefused]++
		} else {
			to.consumers = append(to.consumers, consumer)
			tr.edgeTotal++
			tr.counters[traceCEdges]++
		}
	}
}

// Function names, each computed once.

func (tr *mapTrace) fnID(fn *ssa.Function) int32 {
	if fn == nil {
		return 0
	}
	if id, ok := tr.fnIDs[fn]; ok {
		return id
	}
	if len(tr.fnNames) >= mapTraceIDCap {
		tr.fnRefused++
		return 0
	}
	id := int32(len(tr.fnNames))
	tr.fnIDs[fn] = id
	tr.fnNames = append(tr.fnNames, mapTraceFunctionName(fn))
	return id
}

func (tr *mapTrace) nameOf(id int32) string {
	if id <= 0 || int(id) >= len(tr.fnNames) {
		return "-"
	}
	return tr.fnNames[id]
}

func (tr *mapTrace) fnName(fn *ssa.Function) string { return tr.nameOf(tr.fnID(fn)) }

// mapTraceFunctionName is fn's full name and declaration, read once; a
// dependency's file keeps its last three path elements.
func mapTraceFunctionName(fn *ssa.Function) string {
	name := fn.String()
	if fn.Prog != nil && fn.Pos().IsValid() {
		position := fn.Prog.Fset.Position(fn.Pos())
		file := position.Filename
		if filepath.IsAbs(file) {
			parts := strings.Split(filepath.ToSlash(file), "/")
			file = strings.Join(parts[max(0, len(parts)-3):], "/")
		}
		return name + " @ " + file + ":" + strconv.Itoa(position.Line)
	}
	if fn.Synthetic != "" {
		return name + " (" + fn.Synthetic + ")"
	}
	return name
}

func (tr *mapTrace) globalName(global *ssa.Global) string {
	if name, ok := tr.globalNames[global]; ok {
		return name
	}
	name := global.String()
	if len(tr.globalNames) < mapTraceTableCap {
		tr.globalNames[global] = name
	}
	return name
}

func (tr *mapTrace) listID(list *mapSetList) int32 {
	if list == nil {
		return 0
	}
	if id, ok := tr.listIDs[list]; ok {
		return id
	}
	if len(tr.listIDs) >= mapTraceIDCap {
		tr.idsRefused++
		return -1
	}
	id := int32(len(tr.listIDs) + 1)
	tr.listIDs[list] = id
	return id
}

func (tr *mapTrace) setID(set *mapFactSet) int32 {
	if id, ok := tr.setIDs[set]; ok {
		return id
	}
	if len(tr.setIDs) >= mapTraceIDCap {
		tr.idsRefused++
		return -1
	}
	id := int32(len(tr.setIDs) + 1)
	tr.setIDs[set] = id
	return id
}

func mapTraceFn(summary *mapSummary) *ssa.Function {
	if summary == nil {
		return nil
	}
	return summary.fn
}

func mapTraceStores(summary *mapSummary) int {
	if summary == nil {
		return 0
	}
	return len(summary.stores)
}

// Bounded descriptions: a fact is its chain of bases, at most 16 deep, with
// no SSA value stringified.

func mapTraceKind(kind mapFactKind) string {
	if int(kind) < len(mapTraceKindNames) {
		return mapTraceKindNames[kind]
	}
	return "kind" + strconv.Itoa(int(kind))
}

func mapTraceDepth(fact *mapFact) int {
	depth := 0
	for ; fact != nil && depth < 1024; fact = fact.base {
		depth++
	}
	return depth
}

func mapTraceSites(chain *mapSiteChain) int {
	count := 0
	for ; chain != nil && count < 1024; chain = chain.next {
		count++
	}
	return count
}

func mapTraceCount(results [][]*mapFact) int {
	count := 0
	for _, facts := range results {
		count += len(facts)
	}
	return count
}

func mapTraceClip(text string, size int) string {
	if len(text) <= size {
		return text
	}
	return text[:size] + "…"
}

func mapTraceCauses(mask uint32) string {
	var causes []string
	for cause, name := range mapTraceGrowNames {
		if mask&(1<<cause) != 0 {
			causes = append(causes, name)
		}
	}
	return strings.Join(causes, ",")
}

func mapTraceFlags(cyclic, final bool) string {
	switch {
	case cyclic && final:
		return "cyclic,final"
	case cyclic:
		return "cyclic"
	case final:
		return "final"
	}
	return ""
}

func (tr *mapTrace) describe(fact *mapFact) string {
	if fact == nil {
		return "-"
	}
	var b strings.Builder
	at := fact
	for level := 0; at != nil; level++ {
		if level == 16 {
			b.WriteString(" < … " + strconv.Itoa(mapTraceDepth(at)) + " more")
			break
		}
		if level > 0 {
			b.WriteString(" < ")
		}
		b.WriteString(mapTraceKind(at.kind) + "#" + strconv.Itoa(at.id))
		if at.fn != nil {
			b.WriteString("(" + at.fn.Name() + ")")
		}
		if at.kind == mapFactInput {
			b.WriteString("[input " + strconv.Itoa(at.index) + "]")
		}
		if at.path != "" {
			b.WriteString("[" + mapTraceClip(at.path, 80) + "]")
		}
		if at.args != nil {
			b.WriteString("{args " + strconv.Itoa(at.args.len) + "}")
		}
		if at.sites != nil {
			b.WriteString("{sites " + strconv.Itoa(mapTraceSites(at.sites)) + "}")
		}
		if at.typ != nil {
			b.WriteString("{typed}")
		}
		at = at.base
	}
	return b.String()
}

func (tr *mapTrace) summaryLabel(summary *mapSummary) string {
	if summary == nil {
		return "-"
	}
	label := tr.fnName(summary.fn) + " [index " + strconv.Itoa(summary.index) + " low " + strconv.Itoa(summary.low) +
		" state " + strconv.Itoa(summary.state)
	if state := tr.states[summary]; state != nil {
		label += " shadow_low " + strconv.Itoa(state.shadowLow) + " passes " + strconv.Itoa(state.passes)
	}
	return label + "]"
}

// setLabel is a set's id, size, deepest chain and kinds, and its first three facts.
func (tr *mapTrace) setLabel(set *mapFactSet) string {
	var kinds [16]int
	depth := 0
	for _, fact := range set.facts {
		if int(fact.kind) < len(kinds) {
			kinds[fact.kind]++
		}
		depth = max(depth, mapTraceDepth(fact))
	}
	var b strings.Builder
	b.WriteString("set" + strconv.Itoa(int(tr.setID(set))) + " size " + strconv.Itoa(len(set.facts)) +
		" max_depth " + strconv.Itoa(depth) + " kinds")
	for kind, count := range kinds {
		if count > 0 {
			b.WriteString(" " + mapTraceKind(mapFactKind(kind)) + ":" + strconv.Itoa(count))
		}
	}
	for at, fact := range set.facts {
		if at == 3 {
			b.WriteString(" | …")
			break
		}
		b.WriteString(" | " + tr.describe(fact))
	}
	return b.String()
}

func (tr *mapTrace) inputs(list *mapSetList) []string {
	var described []string
	for at := 0; list != nil; list = list.next {
		if at == 8 {
			described = append(described, "… "+strconv.Itoa(list.len)+" more inputs")
			break
		}
		described = append(described, tr.setLabel(list.set))
		at++
	}
	return described
}

// difference names the first input where two applications' lists differ, and
// up to three facts only the first holds.
func (tr *mapTrace) difference(a, b *mapSetList) string {
	for at := 0; a != nil || b != nil; at++ {
		if a == nil || b == nil {
			return "input " + strconv.Itoa(at) + ": one list ends"
		}
		if a.set != b.set {
			var only []string
			for checked, fact := range a.set.facts {
				if len(only) == 3 || checked == 512 {
					break
				}
				if !slices.Contains(b.set.facts, fact) {
					only = append(only, tr.describe(fact))
				}
			}
			return "input " + strconv.Itoa(at) + ": here " + tr.setLabel(a.set) + " / active " + tr.setLabel(b.set) +
				" / only here: " + strings.Join(only, " | ")
		}
		a, b = a.next, b.next
	}
	return "same inputs"
}

// Hooks: summaries, passes and the shadow of Tarjan's low links.

func (tr *mapTrace) begin(resolver *mapDependencyInvocations) {
	if tr == nil {
		return
	}
	tr.resolver = resolver
	tr.resolvers++
	if tr.analysisStart.IsZero() {
		tr.analysisStart = time.Now()
		tr.begun.Store(tr.analysisStart.UnixNano())
	}
	tr.record(mapTraceRecord{what: "analysis.begin", n: tr.resolvers})
}

func (tr *mapTrace) phase(name string) {
	if tr.off() {
		return
	}
	tr.phaseName = name
	elapsed := tr.elapsed()
	switch name {
	case "sweep.summaries":
		tr.sweepStarted = elapsed
	case "analysis.done":
		tr.doneAt = elapsed
		tr.finished.Store(true)
	}
	tr.record(mapTraceRecord{what: "phase " + name})
	if tr.allowed(traceEPhase) {
		tr.classSeen[traceEPhase]++
		tr.emit(traceEPhase, map[string]any{
			"phase": name, "sweeps": tr.resolver.counts.sweeps, "summaries": len(tr.resolver.summaries),
			"facts": len(tr.resolver.facts), "invocations": len(tr.resolver.invocations),
		})
	}
	if name == "analysis.done" {
		tr.publish()
	}
}

// compareCaller counts a summary call whose attributed caller is not the
// summary whose pass is running.
func (tr *mapTrace) compareCaller(where string, caller, evaluating, target *mapSummary) {
	if caller == evaluating {
		return
	}
	tr.counters[traceCCallerNotEvaluating]++
	tr.tables[traceTCallerNotEvaluating].add(mapTraceKey{a: tr.fnID(mapTraceFn(caller)), b: tr.fnID(mapTraceFn(evaluating))}, 1)
	if tr.sampled(traceECallerNotEvaluating) {
		tr.emit(traceECallerNotEvaluating, map[string]any{
			"where": where, "stack_top": tr.summaryLabel(caller), "evaluating": tr.summaryLabel(evaluating),
			"target": tr.summaryLabel(target),
		})
	}
}

func (tr *mapTrace) summaryHit(caller, prior *mapSummary) {
	if tr.off() {
		return
	}
	tr.counters[traceCSummaryHit]++
	if prior.state != 1 {
		return
	}
	tr.counters[traceCSummaryHitInProgress]++
	evaluating := tr.evaluatingTop()
	tr.compareCaller("in-progress hit", caller, evaluating, prior)
	if evaluating != nil {
		if state := tr.state(evaluating); state != nil {
			state.shadowLow = min(state.shadowLow, prior.index)
		}
		tr.edge(evaluating, prior)
	}
}

func (tr *mapTrace) summaryBegin(caller, summary *mapSummary) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCSummaryNew]++
	tr.tick()
	tr.maxSummaryStack = max(tr.maxSummaryStack, summary.index+1)
	evaluating := tr.evaluatingTop()
	tr.compareCaller("new summary", caller, evaluating, summary)
	tr.state(summary)
	if evaluating != nil {
		tr.edge(evaluating, summary)
	}
	tr.record(mapTraceRecord{what: "summary.new", fn: summary.fn, heap: mapTraceFn(caller), n: summary.index})
	if tr.sampled(traceESummaryNew) {
		tr.emit(traceESummaryNew, map[string]any{
			"summary": tr.summaryLabel(summary), "stack_top": tr.summaryLabel(caller), "evaluating": tr.summaryLabel(evaluating),
			"blocks": len(summary.fn.Blocks), "inputs": summary.inputs, "summaries": len(tr.resolver.summaries),
		})
	}
	return tr.push(mapTraceFrame{kind: traceFSummary, fn: summary.fn, n: summary.index})
}

// summaryNonRoot follows a summary the real low link keeps on the stack; the
// shadow passes its low to the evaluating summary.
func (tr *mapTrace) summaryNonRoot(summary *mapSummary) {
	if tr.off() {
		return
	}
	tr.counters[traceCSummaryNonRoot]++
	state := tr.state(summary)
	if state == nil {
		return
	}
	if state.shadowLow >= summary.index {
		tr.counters[traceCShadowRootOnly]++
	}
	if outer := tr.state(tr.evaluatingTop()); outer != nil {
		outer.shadowLow = min(outer.shadowLow, state.shadowLow)
	}
}

func (tr *mapTrace) passBegin(summary *mapSummary) mapTracePass {
	if tr.off() {
		return mapTracePass{}
	}
	tr.counters[traceCPass]++
	tr.tick()
	tr.tables[traceTPasses].add(mapTraceKey{a: tr.fnID(summary.fn)}, 1)
	if state := tr.state(summary); state != nil {
		state.passes++
		state.passCauses, state.passGrowth, state.passDepth = 0, 0, 0
	}
	tr.record(mapTraceRecord{what: "pass", fn: summary.fn, n: summary.index})
	pass := mapTracePass{active: true, depth: tr.depth, evaluating: len(tr.evaluating)}
	tr.evaluating = append(tr.evaluating, summary)
	tr.push(mapTraceFrame{kind: traceFPass, fn: summary.fn, n: summary.index})
	return pass
}

func (tr *mapTrace) passEnd(summary *mapSummary, pass mapTracePass) {
	if !pass.active || tr.off() {
		return
	}
	tr.pop(pass.depth)
	tr.evaluating = tr.evaluating[:pass.evaluating]
	state := tr.state(summary)
	if state != nil {
		state.lastPassEnd = tr.seq
	}
	if !summary.changed {
		return
	}
	tr.counters[traceCPassChanged]++
	tr.tables[traceTPassesChanged].add(mapTraceKey{a: tr.fnID(summary.fn)}, 1)
	if state == nil || state.passes < 4 || state.passes&(state.passes-1) != 0 || !tr.allowed(traceEPassRepeat) {
		return
	}
	tr.classSeen[traceEPassRepeat]++
	tr.emit(traceEPassRepeat, map[string]any{
		"summary": tr.summaryLabel(summary), "passes": state.passes, "causes": mapTraceCauses(state.passCauses),
		"growth_events": state.passGrowth, "max_new_fact_depth": state.passDepth, "values": len(summary.values),
		"stores": len(summary.stores), "effects": len(summary.effects), "returns": mapTraceCount(summary.returns),
		"calls": len(summary.calls), "escaped": len(summary.escaped),
	})
}

func (tr *mapTrace) componentRound(root *mapSummary, members int) {
	if tr.off() {
		return
	}
	tr.counters[traceCComponentRound]++
	tr.tick()
	rounds := tr.tables[traceTComponentRounds].add(mapTraceKey{a: tr.fnID(root.fn)}, 1)
	if state := tr.state(root); state != nil {
		state.rounds++
	}
	tr.record(mapTraceRecord{what: "component.round", fn: root.fn, n: members})
	if rounds >= 2 && rounds&(rounds-1) == 0 && tr.allowed(traceEComponentRound) {
		tr.classSeen[traceEComponentRound]++
		tr.emit(traceEComponentRound, map[string]any{"root": tr.summaryLabel(root), "members": members, "rounds_for_function": rounds})
	}
}

// finalize observes a component as it closes: whether the shadow low links
// reach below its root, whether a member read an in-progress summary below
// the root, and whether a member grew after a consumer already finalized last
// passed. It changes nothing the resolver decides.
func (tr *mapTrace) finalize(root *mapSummary, members []*mapSummary) {
	if tr.off() {
		return
	}
	tr.counters[traceCFinalize]++
	tr.counters[traceCFinalizeMembers] += int64(len(members))
	low := root.index
	var lowMember *mapSummary
	for _, member := range members {
		tr.copyForget(member)
		state := tr.state(member)
		if state == nil {
			continue
		}
		if state.shadowLow < low {
			low, lowMember = state.shadowLow, member
		}
		for _, producer := range state.producers {
			if producer.state != 1 || producer.index >= root.index {
				continue
			}
			tr.counters[traceCAncestorRead]++
			tr.tables[traceTAncestorRead].add(mapTraceKey{a: tr.fnID(member.fn), b: tr.fnID(producer.fn)}, 1)
			if tr.sampled(traceEAncestorRead) {
				tr.emit(traceEAncestorRead, map[string]any{
					"root": tr.summaryLabel(root), "member": tr.summaryLabel(member),
					"in_progress_producer": tr.summaryLabel(producer), "members": len(members),
				})
			}
		}
		for _, consumer := range state.consumers {
			if consumer.state != 2 {
				continue
			}
			tr.counters[traceCConsumerFinalizedFirst]++
			outer := tr.states[consumer]
			if outer == nil || state.lastGrowth <= outer.lastPassEnd {
				continue
			}
			tr.counters[traceCStaleConsumer]++
			tr.tables[traceTStaleConsumer].add(mapTraceKey{a: tr.fnID(consumer.fn), b: tr.fnID(member.fn)}, 1)
			if tr.sampled(traceEStaleConsumer) {
				tr.emit(traceEStaleConsumer, map[string]any{
					"root": tr.summaryLabel(root), "finalized_consumer": tr.summaryLabel(consumer), "producer": tr.summaryLabel(member),
					"producer_last_growth": state.lastGrowth, "consumer_last_pass_end": outer.lastPassEnd,
				})
			}
		}
	}
	if low < root.index {
		tr.counters[traceCShadowLowDisagrees]++
		if tr.sampled(traceEShadowLow) {
			below := "-"
			if tr.resolver != nil && low >= 0 && low < len(tr.resolver.stack) {
				below = tr.summaryLabel(tr.resolver.stack[low])
			}
			tr.emit(traceEShadowLow, map[string]any{
				"root": tr.summaryLabel(root), "members": len(members), "member_with_low": tr.summaryLabel(lowMember),
				"shadow_low": low, "summary_at_shadow_low": below,
			})
		}
	}
	tr.record(mapTraceRecord{what: "finalize", fn: root.fn, n: len(members)})
	if tr.sampled(traceEFinalize) {
		var names []string
		for at, member := range members {
			if at == 8 {
				names = append(names, "…")
				break
			}
			names = append(names, tr.fnName(member.fn))
		}
		rounds := 0
		if state := tr.states[root]; state != nil {
			rounds = state.rounds
		}
		tr.emit(traceEFinalize, map[string]any{"root": tr.summaryLabel(root), "members": len(members), "member_names": names, "rounds": rounds})
	}
}

func (tr *mapTrace) grow(summary *mapSummary, cause uint8, fact *mapFact) {
	if tr.off() {
		return
	}
	// A merge that changed an effect of the heap a repeat copy stores into
	// is that repeat's: copyEnd counts only the effects it appended.
	if cause == traceGrowEffectMerge && tr.inCopy.repeat && summary == tr.inCopy.heap {
		tr.counters[traceCCopyRepeatMerges]++
	}
	tr.seq++
	tr.grows[cause]++
	tr.lastGrowth[cause] = mapTraceMoment{tick: tr.ticks, nanos: tr.now()}
	depth := 0
	if fact != nil {
		depth = mapTraceDepth(fact)
		tr.histogram(traceHGrowthDepth, depth)
	}
	if state := tr.state(summary); state != nil {
		state.lastGrowth = tr.seq
		state.passCauses |= 1 << cause
		state.passGrowth++
		state.passDepth = max(state.passDepth, depth)
	}
	tr.tables[traceTGrowth].add(mapTraceKey{a: tr.fnID(summary.fn), s: mapTraceGrowNames[cause]}, 1)
}

func (tr *mapTrace) growFacts(summary *mapSummary, cause uint8, facts []*mapFact) {
	if tr.off() {
		return
	}
	for _, fact := range facts {
		tr.grow(summary, cause, fact)
	}
}

// Hooks: applications.

func (tr *mapTrace) applyHit(callee *mapSummary, key mapApplication) {
	if tr.off() {
		return
	}
	tr.counters[traceCApplyPendingHit]++
	tr.tables[traceTApplyPendingHit].add(mapTraceKey{a: tr.fnID(callee.fn)}, 1)
	tr.record(mapTraceRecord{what: "apply.pending_hit", fn: callee.fn, heap: mapTraceFn(key.heap), list: key.inputs})
}

func (tr *mapTrace) applyBegin(ctx *mapApply, callee *mapSummary, key mapApplication, cyclic bool) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCApply]++
	tr.tick()
	calleeID, heapID := tr.fnID(callee.fn), tr.fnID(mapTraceFn(ctx.summary))
	tr.tables[traceTApplyCallee].add(mapTraceKey{a: calleeID}, 1)
	tr.tables[traceTApplyCalleeHeap].add(mapTraceKey{a: calleeID, b: heapID}, 1)
	if tr.applyKeys.add(key) {
		tr.tables[traceTApplyDistinct].add(mapTraceKey{a: calleeID}, 1)
	}
	if cyclic {
		tr.counters[traceCApplyCyclic]++
	}
	if ctx.final {
		tr.counters[traceCApplyFinal]++
	}
	if key.inputs == nil {
		tr.counters[traceCApplyZeroInput]++
		tr.tables[traceTZeroInput].add(mapTraceKey{a: calleeID, b: heapID}, 1)
		if tr.sampled(traceEApplyZeroInput) {
			tr.emit(traceEApplyZeroInput, map[string]any{
				"callee": tr.summaryLabel(callee), "heap": tr.summaryLabel(ctx.summary), "cyclic": cyclic, "final": ctx.final,
				"callee_stores": len(callee.stores), "callee_effects": len(callee.effects), "callee_calls": len(callee.calls),
				"tarjan_stack": len(tr.resolver.stack), "active_applications": tr.applyActive,
			})
		}
	}
	if tr.resolver.applied[callee] > 0 {
		tr.sameCalleeMiss(ctx, callee, key, calleeID)
	}
	tr.applyActive++
	tr.maxApplyActive = max(tr.maxApplyActive, tr.applyActive)
	flags := mapTraceFlags(cyclic, ctx.final)
	tr.record(mapTraceRecord{what: "apply", fn: callee.fn, heap: mapTraceFn(ctx.summary), list: key.inputs, path: flags, n: tr.applyActive})
	if tr.sampled(traceEApply) {
		tr.emit(traceEApply, map[string]any{
			"callee": tr.summaryLabel(callee), "heap": tr.summaryLabel(ctx.summary), "list": tr.listID(key.inputs),
			"inputs": tr.inputs(key.inputs), "flags": flags, "recursive": ctx.recursive, "active_applications": tr.applyActive,
		})
	}
	return tr.push(mapTraceFrame{kind: traceFApply, fn: callee.fn, heap: mapTraceFn(ctx.summary), list: key.inputs, path: flags})
}

// sameCalleeMiss describes an application of a callee another application of
// which is in progress under a different key: the first two for each callee,
// then each power of two.
func (tr *mapTrace) sameCalleeMiss(ctx *mapApply, callee *mapSummary, key mapApplication, calleeID int32) {
	tr.counters[traceCApplySameCalleeMiss]++
	seen := tr.tables[traceTSameCalleeMiss].add(mapTraceKey{a: calleeID}, 1)
	if seen > 2 && seen&(seen-1) != 0 || !tr.allowed(traceESameCalleeMiss) {
		return
	}
	var other mapApplication
	found := false
	for active := range tr.resolver.applying {
		if active.callee == callee {
			other, found = active, true
			if active.heap == key.heap {
				break
			}
		}
	}
	fields := map[string]any{
		"callee": tr.summaryLabel(callee), "heap": tr.summaryLabel(ctx.summary), "occurrence_for_callee": seen,
		"list": tr.listID(key.inputs), "inputs": tr.inputs(key.inputs), "callee_state": callee.state,
	}
	if found {
		fields["active_heap"] = tr.summaryLabel(other.heap)
		fields["active_list"] = tr.listID(other.inputs)
		fields["active_inputs"] = tr.inputs(other.inputs)
		fields["same_heap"] = other.heap == key.heap
		fields["first_difference"] = tr.difference(key.inputs, other.inputs)
	}
	tr.classSeen[traceESameCalleeMiss]++
	tr.emit(traceESameCalleeMiss, fields)
}

func (tr *mapTrace) applyEnd(depth int) {
	if tr.off() {
		return
	}
	tr.applyActive--
	tr.pop(depth)
}

// applyAgain follows an application whose result grew past what its own
// re-entry returned, so its loop runs again.
func (tr *mapTrace) applyAgain(callee *mapSummary, known, found [][]*mapFact) {
	if tr.off() {
		return
	}
	tr.counters[traceCApplyAgain]++
	tr.tick()
	tr.tables[traceTApplyAgain].add(mapTraceKey{a: tr.fnID(callee.fn)}, 1)
	rounds := 0
	if top := len(tr.stack) - 1; top >= 0 && top == tr.depth-1 && tr.stack[top].kind == traceFApply {
		tr.stack[top].rounds++
		rounds = tr.stack[top].rounds
	}
	tr.maxApplyRounds = max(tr.maxApplyRounds, rounds)
	tr.record(mapTraceRecord{what: "apply.loop_again", fn: callee.fn, n: rounds})
	if !tr.sampled(traceEApplyAgain) {
		return
	}
	uncovered := "-"
search:
	for at, facts := range found {
		for _, fact := range facts {
			if at >= len(known) || !slices.Contains(known[at], fact) {
				uncovered = "result " + strconv.Itoa(at) + ": " + tr.describe(fact)
				break search
			}
		}
	}
	tr.emit(traceEApplyAgain, map[string]any{
		"callee": tr.summaryLabel(callee), "round": rounds, "results": mapTraceCount(found), "known": mapTraceCount(known),
		"first_uncovered": uncovered,
	})
}

func (tr *mapTrace) applyOnceBegin(ctx *mapApply, callee *mapSummary, inputs []*mapFactSet) mapTraceOnce {
	if tr.off() {
		return mapTraceOnce{}
	}
	tr.counters[traceCApplyOnce]++
	calleeID := tr.fnID(callee.fn)
	if !ctx.final {
		tr.tables[traceTStoresScanned].add(mapTraceKey{a: calleeID}, int64(len(callee.stores)))
		tr.tables[traceTApplyOnceScanned].add(mapTraceKey{a: calleeID, b: tr.fnID(mapTraceFn(ctx.summary))}, int64(len(callee.stores)))
	}
	tr.tables[traceTEffectsScanned].add(mapTraceKey{a: calleeID}, int64(len(callee.effects)))
	once := mapTraceOnce{active: true, depth: tr.depth, stores: mapTraceStores(ctx.summary), effects: len(ctx.out.effects), callee: callee}
	// A repeat finds its key's last application ended with the same inputs,
	// heap store and escape counts, and callee store and effect counts.
	once.key = mapTraceOnceKey{callee: callee, heap: ctx.summary, site: ctx.inner}
	if seen := tr.onceSeen[once.key]; seen != nil {
		once.repeat = slices.Equal(seen.inputs, inputs) && seen.heapStores == once.stores && seen.heapEscapes == mapTraceEscapes(ctx.summary) &&
			seen.calleeStores == len(callee.stores) && seen.calleeEffects == len(callee.effects)
	}
	tr.push(mapTraceFrame{kind: traceFApplyOnce, fn: callee.fn, heap: mapTraceFn(ctx.summary)})
	once.start = tr.now()
	return once
}

// applyOnceEnd counts what the application added to its heap's stores and to
// its outcome's effects; an application that added neither is unchanged.
func (tr *mapTrace) applyOnceEnd(ctx *mapApply, once mapTraceOnce, inputs []*mapFactSet) {
	if !once.active || tr.off() {
		return
	}
	nanos := tr.now() - once.start
	tr.pop(once.depth)
	stores, effects := mapTraceStores(ctx.summary)-once.stores, len(ctx.out.effects)-once.effects
	tr.counters[traceCStoresAdded] += int64(stores)
	tr.counters[traceCEffectsAdded] += int64(effects)
	tr.counters[traceCApplyOnceNanos] += nanos
	key := mapTraceKey{a: tr.fnID(once.callee.fn), b: tr.fnID(mapTraceFn(ctx.summary))}
	tr.tables[traceTApplyOnceNanos].add(key, nanos)
	tr.tables[traceTApplyOnceAdded].add(key, int64(stores))
	if stores == 0 && effects == 0 {
		tr.counters[traceCApplyOnceUnchanged]++
		tr.tables[traceTUnchanged].add(mapTraceKey{a: key.a}, 1)
		if once.repeat {
			tr.counters[traceCApplyOnceRepeat]++
			tr.tables[traceTApplyOnceRepeat].add(key, 1)
		}
	}
	seen := tr.onceSeen[once.key]
	if seen == nil {
		if len(tr.onceSeen) >= mapTraceDistinctCap {
			tr.counters[traceCApplyOnceSaturated]++
			return
		}
		seen = &mapTraceOnceSeen{}
		tr.onceSeen[once.key] = seen
	}
	seen.inputs = append(seen.inputs[:0], inputs...)
	seen.heapStores, seen.heapEscapes = mapTraceStores(ctx.summary), mapTraceEscapes(ctx.summary)
	seen.calleeStores, seen.calleeEffects = len(once.callee.stores), len(once.callee.effects)
}

// storeCopied classifies a live callee store an application copies: whether
// its base reads through a global, and then whether its value names a callee
// input or a cell (copyClass), so the store is the same in callee and caller
// terms.
func (tr *mapTrace) storeCopied(callee, heap *mapSummary, stored *mapStore) {
	if tr.off() || !mapThroughGlobal(stored.base) {
		return
	}
	key := mapTraceKey{a: tr.fnID(callee.fn), b: tr.fnID(mapTraceFn(heap))}
	tr.counters[traceCCopyThroughGlobal]++
	tr.tables[traceTCopyThroughGlobal].add(key, 1)
	class := tr.copyClass(callee, stored)
	if class&1 != 0 {
		return
	}
	if class&2 == 0 {
		tr.counters[traceCCopyCandidates]++
		tr.tables[traceTCopyCandidates].add(key, 1)
	}
	if class&4 == 0 {
		tr.counters[traceCCopyCandidatesOwnCell]++
	}
}

// copyClass walks every fact stored.value names, through bases and argument
// lists, once each: bit 1 an input, bit 2 a cell, bit 4 a cell callee's own
// function makes. It is memoised by store, up to the cap.
func (tr *mapTrace) copyClass(callee *mapSummary, stored *mapStore) uint8 {
	if class, known := tr.copyClasses[stored]; known {
		return class
	}
	var class uint8
	visited := map[*mapFact]bool{}
	var walk func(*mapFact)
	walk = func(fact *mapFact) {
		for ; fact != nil && !visited[fact]; fact = fact.base {
			visited[fact] = true
			switch fact.kind {
			case mapFactInput:
				class |= 1
			case mapFactCell:
				class |= 2
				if fact.fn == callee.fn {
					class |= 4
				}
			}
			for list := fact.args; list != nil; list = list.next {
				for _, inner := range list.set.facts {
					walk(inner)
				}
			}
		}
	}
	walk(stored.value)
	if len(tr.copyClasses) < mapTraceDistinctCap {
		tr.copyClasses[stored] = class
	} else {
		tr.counters[traceCCopyClassSaturated]++
	}
	return class
}

// copyBegin opens one store copy applyOnce makes: the storeThrough of values
// at path through bases into heap, under guard, for the call at site. It
// returns the copy it replaces, for copyEnd. The copy is a repeat when heap
// took the same request before: the same sorted base and value ids, path,
// guard and site. storeLookups and storeNew count its lookups in addStores,
// and copyEnd the effects a repeat added to heap.
func (tr *mapTrace) copyBegin(heap *mapSummary, bases []*mapFact, path string, values []*mapFact, guard *mapGuard, site ssa.CallInstruction) mapTraceCopy {
	if tr.off() {
		return mapTraceCopy{}
	}
	prior := tr.inCopy
	tr.inCopy = mapTraceCopy{active: true, heap: heap, effects: len(heap.effects)}
	tr.counters[traceCCopyRequests]++
	tr.counters[traceCCopyBasesMax] = max(tr.counters[traceCCopyBasesMax], int64(len(bases)))
	tr.counters[traceCCopyValuesMax] = max(tr.counters[traceCCopyValuesMax], int64(len(values)))
	tr.histogramLog2(traceHCopyCrossProduct, len(bases)*len(values))
	key := mapTraceCopyKey{bases: tr.copyList(bases), values: tr.copyList(values), path: path, guard: guard, site: site}
	if key.bases < 0 || key.values < 0 {
		tr.counters[traceCCopyKeysSaturated]++
		return prior
	}
	known := tr.copyHeap(heap)
	if _, seen := known.requests[key]; seen {
		tr.inCopy.repeat = true
		tr.counters[traceCCopyRepeatRequests]++
	} else if tr.copyKeys < mapTraceCopyKeyCap {
		known.requests[key] = struct{}{}
		tr.copyKeys++
	} else {
		tr.counters[traceCCopyKeysSaturated]++
	}
	return prior
}

// copyEnd closes the copy copyBegin opened. Only storeThrough runs between
// them, and addEffect adds its effects to the copy's heap alone, by appending,
// so what heap's effects grew by is what the copy added; an effect merged into
// one heap already holds adds none.
func (tr *mapTrace) copyEnd(prior mapTraceCopy) {
	if tr.off() {
		return
	}
	if tr.inCopy.repeat {
		tr.counters[traceCCopyRepeatEffects] += int64(len(tr.inCopy.heap.effects) - tr.inCopy.effects)
	}
	tr.inCopy = prior
}

// storeLookups counts the lookups an addStores of the copy in progress makes,
// one per value, each as present until storeNew finds it new.
func (tr *mapTrace) storeLookups(values int) {
	if tr.off() || !tr.inCopy.active {
		return
	}
	tr.counters[traceCCopyLookups] += int64(values)
	tr.counters[traceCCopyLookupsPresent] += int64(values)
	if tr.inCopy.repeat {
		tr.counters[traceCCopyRepeatLookups] += int64(values)
	}
}

// storeNew notes the base, path and value of each store addStores adds to
// summary, copied or not, and takes a lookup of the copy in progress off the
// present ones; a repeat's is absent. The store is new, so a triple summary
// already holds is held under another guard: a guard variant.
func (tr *mapTrace) storeNew(summary *mapSummary, base *mapFact, path string, value *mapFact) {
	if tr.off() {
		return
	}
	known := tr.copyHeap(summary)
	triple := mapTraceTriple{base: base, path: path, value: value}
	_, variant := known.triples[triple]
	switch {
	case variant:
	case tr.copyKeys < mapTraceCopyKeyCap:
		known.triples[triple] = struct{}{}
		tr.copyKeys++
	default:
		tr.counters[traceCCopyKeysSaturated]++
	}
	if !tr.inCopy.active {
		return
	}
	tr.counters[traceCCopyLookupsPresent]--
	if tr.inCopy.repeat {
		tr.counters[traceCCopyRepeatAbsent]++
	}
	if variant {
		tr.counters[traceCCopyGuardVariants]++
	}
}

// copyHeap is what the trace saw summary take while it is built.
func (tr *mapTrace) copyHeap(summary *mapSummary) *mapTraceCopyHeap {
	known := tr.copyHeaps[summary]
	if known == nil {
		known = &mapTraceCopyHeap{requests: map[mapTraceCopyKey]struct{}{}, triples: map[mapTraceTriple]struct{}{}}
		tr.copyHeaps[summary] = known
	}
	return known
}

// copyForget drops what the trace saw summary take once it is finalized: a
// finalized summary is applied, never built, so it takes no copy or store.
func (tr *mapTrace) copyForget(summary *mapSummary) {
	if known := tr.copyHeaps[summary]; known != nil {
		tr.copyKeys -= len(known.requests) + len(known.triples)
		delete(tr.copyHeaps, summary)
	}
}

// copyList is the number of facts' sorted id list, interned up to
// mapTraceDistinctCap lists, or -1 past it. A list's key is its ids as
// uvarints, which delimit themselves; the lookup of a known list allocates
// nothing.
func (tr *mapTrace) copyList(facts []*mapFact) int32 {
	tr.copyIDs = tr.copyIDs[:0]
	for _, fact := range facts {
		tr.copyIDs = append(tr.copyIDs, fact.id)
	}
	slices.Sort(tr.copyIDs)
	tr.copyBytes = tr.copyBytes[:0]
	for _, id := range tr.copyIDs {
		tr.copyBytes = binary.AppendUvarint(tr.copyBytes, uint64(id))
	}
	if list, known := tr.copyLists[string(tr.copyBytes)]; known {
		return list
	}
	if len(tr.copyLists) >= mapTraceDistinctCap {
		return -1
	}
	list := int32(len(tr.copyLists))
	tr.copyLists[string(tr.copyBytes)] = list
	return list
}

func mapTraceEscapes(summary *mapSummary) int {
	if summary == nil {
		return 0
	}
	return len(summary.escaped)
}

func (tr *mapTrace) scanned(kind uint8, live bool) {
	if tr.off() {
		return
	}
	tr.tick()
	if kind == traceScanEffect {
		tr.counters[traceCEffectsScanned]++
	} else {
		tr.counters[traceCStoresScanned]++
	}
	if live {
		tr.counters[traceCGuardLive]++
	} else {
		tr.counters[traceCGuardDead]++
	}
}

func (tr *mapTrace) concat(repeated bool) {
	if tr.off() || !repeated {
		return
	}
	tr.counters[traceCConcatRepeated]++
}

func (tr *mapTrace) ofHit() {
	if tr.off() {
		return
	}
	tr.counters[traceCOfHit]++
}

func (tr *mapTrace) ofMiss(sub *mapSubst, fact *mapFact) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCOfMiss]++
	if int(fact.kind) < len(tr.ofKinds) {
		tr.ofKinds[fact.kind]++
	}
	if fact.kind == mapFactResult {
		tr.counters[traceCOfResult]++
	}
	return tr.push(mapTraceFrame{kind: traceFOf, fn: sub.callee.fn, heap: mapTraceFn(sub.ctx.summary), fact: fact})
}

func (tr *mapTrace) settled() {
	if tr.off() {
		return
	}
	tr.counters[traceCSettleEffects]++
	tr.tick()
}

// Hooks: memory reads, globals and taints.

func (tr *mapTrace) loadBegin(key mapLoadKey, loading int) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCLoadAt]++
	tr.tick()
	heapID := tr.fnID(mapTraceFn(key.summary))
	tr.tables[traceTLoadAt].add(mapTraceKey{a: heapID}, 1)
	if tr.loadKeys.add(key) {
		tr.tables[traceTLoadDistinct].add(mapTraceKey{a: heapID}, 1)
	}
	segments := 0
	if key.path != "" {
		segments = strings.Count(key.path, ".") + 1
	}
	tr.histogram(traceHLoadPathSegments, segments)
	tr.histogram(traceHLoadBaseDepth, mapTraceDepth(key.base))
	tr.maxLoading = max(tr.maxLoading, loading)
	tr.record(mapTraceRecord{what: "loadAt", fn: mapTraceFn(key.summary), fact: key.base, path: key.path, n: loading})
	if tr.sampled(traceELoadAt) {
		tr.emit(traceELoadAt, map[string]any{
			"heap": tr.summaryLabel(key.summary), "base": tr.describe(key.base), "path": key.path, "active_loads": loading,
			"resolving": tr.resolver.resolving,
		})
	}
	return tr.push(mapTraceFrame{kind: traceFLoadAt, fn: mapTraceFn(key.summary), fact: key.base, path: key.path, summary: key.summary})
}

// loadCut follows a read that re-entered a read of the same key in progress,
// and names the route between them: the frames above the outer read.
func (tr *mapTrace) loadCut(key mapLoadKey) {
	if tr.off() {
		return
	}
	tr.counters[traceCLoadCut]++
	outer := -1
	if tr.depth == len(tr.stack) {
		for at := len(tr.stack) - 1; at >= 0; at-- {
			frame := tr.stack[at]
			if frame.kind == traceFLoadAt && frame.summary == key.summary && frame.fact == key.base && frame.path == key.path {
				outer = at
				break
			}
		}
	}
	route := "outer read not on the trace stack"
	if outer < 0 {
		tr.counters[traceCLoadCutUnlocated]++
	} else {
		route = tr.route(outer)
		identity, transformed := true, false
		for _, frame := range tr.stack[outer+1:] {
			switch frame.kind {
			case traceFContents, traceFLoadAt:
			case traceFLift, traceFGlobalContents, traceFThroughGlobals:
				identity, transformed = false, true
			default:
				identity = false
			}
		}
		switch {
		case transformed:
			tr.counters[traceCLoadCutTransformed]++
		case identity:
			tr.counters[traceCLoadCutContents]++
		default:
			tr.counters[traceCLoadCutOther]++
		}
	}
	tr.tables[traceTLoadCutRoute].add(mapTraceKey{a: tr.fnID(mapTraceFn(key.summary)), s: route}, 1)
	tr.record(mapTraceRecord{what: "loadAt.cut", fn: mapTraceFn(key.summary), fact: key.base, path: key.path, n: tr.depth - outer})
	if tr.sampled(traceELoadCut) {
		tr.emit(traceELoadCut, map[string]any{
			"heap": tr.summaryLabel(key.summary), "base": tr.describe(key.base), "path": key.path, "route": route,
			"frames_above_outer_read": tr.depth - outer - 1,
		})
	}
}

// route names the frames from the outer read at from to the stack's top, a
// run of one kind once with its count.
func (tr *mapTrace) route(from int) string {
	var parts []string
	last, repeat := "", 0
	flush := func() {
		switch {
		case repeat > 1:
			parts = append(parts, last+"×"+strconv.Itoa(repeat))
		case repeat == 1:
			parts = append(parts, last)
		}
	}
	for _, frame := range tr.stack[from:] {
		name := mapTraceFrameNames[frame.kind]
		if frame.kind == traceFOf && frame.fact != nil {
			name = "of(" + mapTraceKind(frame.fact.kind) + ")"
		}
		if name == last {
			repeat++
			continue
		}
		flush()
		last, repeat = name, 1
	}
	flush()
	if len(parts) > 16 {
		parts = slices.Concat(parts[:8], []string{"… " + strconv.Itoa(len(parts)-16) + " more …"}, parts[len(parts)-8:])
	}
	return strings.Join(parts, ">") + ">re-entry"
}

// now is the analysis time in nanoseconds, or 0 with no trace attached.
func (tr *mapTrace) now() int64 {
	if tr.off() {
		return 0
	}
	return int64(tr.elapsed())
}

func (tr *mapTrace) contentsBegin(summary *mapSummary, base *mapFact, path string, stores int) mapTraceContents {
	if tr.off() {
		return mapTraceContents{depth: tr.frameless()}
	}
	tr.counters[traceCContentsScanned] += int64(stores)
	depth := tr.push(mapTraceFrame{kind: traceFContents, fn: mapTraceFn(summary), fact: base, n: stores})
	return mapTraceContents{active: true, depth: depth, length: stores, start: tr.now(), key: mapTraceContentsKey{summary, base, path}}
}

// contentsEnd adds one read's counts to the totals and to its key's.
func (tr *mapTrace) contentsEnd(read mapTraceContents) {
	if !read.active || tr.off() {
		return
	}
	nanos := tr.now() - read.start
	tr.counters[traceCContentsCalls]++
	tr.counters[traceCContentsCovered] += read.covered
	tr.counters[traceCContentsPartial] += read.partial
	tr.counters[traceCContentsSelected] += read.selected
	tr.counters[traceCContentsCompared] += read.compared
	tr.counters[traceCContentsInserted] += read.inserted
	tr.counters[traceCContentsNanos] += nanos
	tr.counters[traceCContentsSelectNanos] += read.selectNanos
	stat := tr.contentsStats[read.key]
	if stat == nil {
		if len(tr.contentsStats) >= mapTraceDistinctCap {
			tr.counters[traceCContentsSaturated]++
			return
		}
		stat = &mapTraceContentsStat{lastLength: -1}
		tr.contentsStats[read.key] = stat
	}
	length := int64(read.length)
	if stat.lastLength == length {
		stat.unchanged++
		tr.counters[traceCContentsUnchanged]++
	}
	stat.calls++
	stat.lastLength, stat.maxLength, stat.totalLength = length, max(stat.maxLength, length), stat.totalLength+length
	stat.covered += read.covered
	stat.partial += read.partial
	stat.selected += read.selected
	stat.compared += read.compared
	stat.inserted += read.inserted
	stat.nanos += nanos
	stat.selectNanos += read.selectNanos
}

func (tr *mapTrace) lift(summary *mapSummary, fact *mapFact) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCLift]++
	tr.tick()
	return tr.push(mapTraceFrame{kind: traceFLift, fn: mapTraceFn(summary), fact: fact})
}

func (tr *mapTrace) globalHit() {
	if tr.off() {
		return
	}
	tr.counters[traceCGlobalHit]++
}

func (tr *mapTrace) globalCut(global *ssa.Global, path string) {
	if tr.off() {
		return
	}
	tr.counters[traceCGlobalCut]++
	name := tr.globalName(global)
	tr.record(mapTraceRecord{what: "globalContents.active_cut", path: name + " " + path})
	if tr.sampled(traceEGlobalCut) {
		tr.emit(traceEGlobalCut, map[string]any{"global": name, "path": path, "active": len(tr.resolver.globalActive)})
	}
}

func (tr *mapTrace) globalBegin(global *ssa.Global, path string, users int) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCGlobalComputed]++
	tr.counters[traceCGlobalUsersRead] += int64(users)
	tr.tick()
	name := tr.globalName(global) + " " + path
	tr.tables[traceTGlobalContents].add(mapTraceKey{s: name}, 1)
	tr.record(mapTraceRecord{what: "globalContents", path: name, n: users})
	if tr.sampled(traceEGlobalComputed) {
		tr.emit(traceEGlobalComputed, map[string]any{
			"global": tr.globalName(global), "path": path, "users": users, "cached": len(tr.resolver.globals),
			"active": len(tr.resolver.globalActive),
		})
	}
	return tr.push(mapTraceFrame{kind: traceFGlobalContents, path: name, n: users})
}

func (tr *mapTrace) globalUncached(global *ssa.Global, path string) {
	if tr.off() {
		return
	}
	tr.counters[traceCGlobalUncached]++
	name := tr.globalName(global) + " " + path
	tr.tables[traceTGlobalUncached].add(mapTraceKey{s: name}, 1)
	if tr.sampled(traceEGlobalUncached) {
		tr.emit(traceEGlobalUncached, map[string]any{"global": tr.globalName(global), "path": path})
	}
}

func (tr *mapTrace) throughGlobals(cell *mapFact) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCThroughGlobals]++
	return tr.push(mapTraceFrame{kind: traceFThroughGlobals, fact: cell})
}

func (tr *mapTrace) eagerBegin() {
	if tr.off() {
		return
	}
	tr.counters[traceCEagerBlocks]++
	tr.eager = mapTraceEager{start: time.Now(), summaries: tr.resolver.counts.summaries}
	tr.record(mapTraceRecord{what: "storesThroughGlobals.eager_begin", n: len(tr.resolver.globalUses)})
}

func (tr *mapTrace) eagerGlobal(global *ssa.Global, users int) {
	if tr.off() {
		return
	}
	tr.counters[traceCEagerGlobals]++
	tr.tables[traceTEagerUsersByGlobal].add(mapTraceKey{s: tr.globalName(global)}, int64(users))
}

// readersSkipped counts the readers of a global whose stored values proved
// that no reader can store code through it.
func (tr *mapTrace) readersSkipped(global *ssa.Global, readers int) {
	if tr.off() {
		return
	}
	tr.counters[traceCReadersSkipped] += int64(readers)
	tr.record(mapTraceRecord{what: "globals.readers_skipped", path: tr.globalName(global), n: readers})
}

// lateFact follows a store through a global, or an escape, that a summary
// added after the global fixed point was published.
func (tr *mapTrace) lateFact(fn *ssa.Function) {
	if tr.off() {
		return
	}
	tr.counters[traceCLateFacts]++
	tr.record(mapTraceRecord{what: "globals.late_fact", fn: fn})
}

func (tr *mapTrace) recursionDeferred() {
	if tr.off() {
		return
	}
	tr.counters[traceCRecursionDeferred]++
}

func (tr *mapTrace) eagerUser(global *ssa.Global, fn *ssa.Function) mapTraceUser {
	if tr.off() {
		return mapTraceUser{}
	}
	tr.counters[traceCEagerUsers]++
	tr.tick()
	tr.currentUser = fn
	tr.record(mapTraceRecord{what: "storesThroughGlobals.user", fn: fn, path: tr.globalName(global)})
	return mapTraceUser{active: true, start: time.Now(), summaries: tr.resolver.counts.summaries}
}

func (tr *mapTrace) eagerUserDone(global *ssa.Global, fn *ssa.Function, user mapTraceUser) {
	if !user.active || tr.off() {
		return
	}
	tr.currentUser = nil
	built := tr.resolver.counts.summaries - user.summaries
	elapsed := time.Since(user.start)
	id := tr.fnID(fn)
	tr.tables[traceTEagerUserSummaries].add(mapTraceKey{a: id}, int64(built))
	tr.tables[traceTEagerUserNanos].add(mapTraceKey{a: id}, elapsed.Nanoseconds())
	if tr.allowed(traceEEagerUser) {
		tr.classSeen[traceEEagerUser]++
		tr.emit(traceEEagerUser, map[string]any{
			"global": tr.globalName(global), "user": tr.fnName(fn), "summaries_built": built, "seconds": elapsed.Seconds(),
			"user_number": tr.counters[traceCEagerUsers],
		})
	}
}

func (tr *mapTrace) eagerEnd() {
	if tr.off() {
		return
	}
	built := tr.resolver.counts.summaries - tr.eager.summaries
	tr.counters[traceCEagerSummaries] += int64(built)
	if tr.allowed(traceEEagerDone) {
		tr.classSeen[traceEEagerDone]++
		tr.emit(traceEEagerDone, map[string]any{
			"users": tr.counters[traceCEagerUsers], "globals": tr.counters[traceCEagerGlobals], "summaries_built": built,
			"seconds": time.Since(tr.eager.start).Seconds(),
		})
	}
}

func (tr *mapTrace) pendingStore() {
	if tr.off() {
		return
	}
	tr.counters[traceCPendingStores]++
	tr.tick()
}

func (tr *mapTrace) taint(base *mapFact, path string, readers map[*mapSummary]bool) {
	if tr.off() {
		return
	}
	tr.counters[traceCTaintNew]++
	finished, building := 0, 0
	var names []string
	for reader := range readers {
		if reader.state == 2 {
			finished++
		} else {
			building++
		}
		if len(names) < 8 {
			names = append(names, tr.summaryLabel(reader))
		}
	}
	tr.counters[traceCTaintFinishedReaders] += int64(finished)
	tr.counters[traceCTaintBuildingReaders] += int64(building)
	tr.record(mapTraceRecord{what: "taint.new", fact: base, path: path, n: finished})
	if tr.sampled(traceETaint) {
		tr.emit(traceETaint, map[string]any{
			"base": tr.describe(base), "path": path, "finished_readers": finished, "building_readers": building,
			"readers": names, "sweep": tr.resolver.counts.sweeps,
		})
	}
}

// restart follows a sweep that a taint makes run again; the shadow states
// and the copy probe's summaries name the summaries it forgets, so they go
// too.
func (tr *mapTrace) restart() {
	if tr.off() {
		return
	}
	tr.counters[traceCRestart]++
	elapsed := tr.elapsed()
	tr.record(mapTraceRecord{what: "restart", n: tr.resolver.counts.sweeps})
	if tr.allowed(traceERestart) {
		tr.classSeen[traceERestart]++
		tr.emit(traceERestart, map[string]any{
			"sweeps": tr.resolver.counts.sweeps, "sweep_seconds": (elapsed - tr.sweepStarted).Seconds(),
			"summaries": len(tr.resolver.summaries), "facts": len(tr.resolver.facts), "taints": len(tr.resolver.taints),
		})
	}
	clear(tr.states)
	clear(tr.copyHeaps)
	tr.copyKeys = 0
	tr.evaluating = tr.evaluating[:0]
	tr.edgeTotal = 0
}

// Hooks: roots and proofs.

func (tr *mapTrace) root(site ssa.CallInstruction) int {
	if tr.off() {
		return tr.frameless()
	}
	tr.counters[traceCRoot]++
	tr.tick()
	fn := site.Parent()
	position := fn.Prog.Fset.Position(site.Pos()).String()
	tr.record(mapTraceRecord{what: "root", fn: fn, path: position})
	if tr.sampled(traceERoot) {
		tr.emit(traceERoot, map[string]any{"function": tr.fnName(fn), "site": position, "roots": tr.resolver.counts.roots})
	}
	return tr.push(mapTraceFrame{kind: traceFRoot, fn: fn, path: position})
}

func (tr *mapTrace) project(site ssa.CallInstruction) int {
	if tr.off() {
		return tr.frameless()
	}
	return tr.push(mapTraceFrame{kind: traceFProject, fn: site.Parent()})
}

func (tr *mapTrace) invocationQuiet() {
	if tr.off() {
		return
	}
	tr.counters[traceCInvocationQuiet]++
}

func (tr *mapTrace) invocationHit(key mapInvocationKey) {
	if tr.off() {
		return
	}
	tr.counters[traceCInvocationHit]++
	tr.tables[traceTInvocationHit].add(mapTraceKey{a: tr.fnID(key.fn), b: tr.fnID(key.heap)}, 1)
}

func (tr *mapTrace) invocationBegin(key mapInvocationKey, chain *mapSiteChain) mapTraceInvocation {
	if tr.off() {
		return mapTraceInvocation{}
	}
	tr.counters[traceCInvocationCreated]++
	tr.tick()
	tr.tables[traceTInvocation].add(mapTraceKey{a: tr.fnID(key.fn), b: tr.fnID(key.heap)}, 1)
	pair := [2]*ssa.Function{key.fn, key.heap}
	same := 0
	if count, ok := tr.samePair[pair]; ok || len(tr.samePair) < mapTraceTableCap {
		same = count + 1
		tr.samePair[pair] = same
	}
	tr.maxSamePair = max(tr.maxSamePair, same)
	tr.histogram(traceHInvocationSamePair, same)
	depth := 0
	if key.inputs != nil {
		for _, fact := range key.inputs.set.facts {
			depth = max(depth, mapTraceDepth(fact))
		}
	}
	tr.histogram(traceHInvocationInput0Depth, depth)
	tr.invocationActive++
	tr.maxInvocationActive = max(tr.maxInvocationActive, tr.invocationActive)
	tr.record(mapTraceRecord{what: "invocation.created", fn: key.fn, heap: key.heap, list: key.inputs, n: same})
	if tr.sampled(traceEInvocation) {
		tr.emit(traceEInvocation, map[string]any{
			"function": tr.fnName(key.fn), "heap": tr.fnName(key.heap), "list": tr.listID(key.inputs),
			"inputs": tr.inputs(key.inputs), "input0_max_chain_depth": depth, "chain_sites": mapTraceSites(chain),
			"active_invocations": tr.invocationActive, "active_same_function_heap": same,
			"keys": len(tr.resolver.invocations), "expanding": len(tr.resolver.expanding),
		})
	}
	frame := mapTraceFrame{kind: traceFInvocation, fn: key.fn, heap: key.heap, list: key.inputs, n: same}
	return mapTraceInvocation{active: true, depth: tr.push(frame), pair: pair}
}

func (tr *mapTrace) invocationEnd(invocation mapTraceInvocation) {
	if !invocation.active || tr.off() {
		return
	}
	tr.invocationActive--
	if count, ok := tr.samePair[invocation.pair]; ok {
		tr.samePair[invocation.pair] = count - 1
	}
	tr.pop(invocation.depth)
}

// invocationChild counts a child target of a proof, and the repeated chains
// whose inputs the cycle rule now reads.
func (tr *mapTrace) invocationChild(fn *ssa.Function, repeated bool) {
	if tr.off() {
		return
	}
	tr.counters[traceCInvocationChildren]++
	if !repeated {
		return
	}
	tr.counters[traceCInvocationRepeated]++
	tr.tables[traceTInvocationRepeat].add(mapTraceKey{a: tr.fnID(fn)}, 1)
	if tr.sampled(traceEInvocationRepeat) {
		tr.emit(traceEInvocationRepeat, map[string]any{"child": tr.fnName(fn), "active_invocations": tr.invocationActive})
	}
}

// Rendering, on the analysis goroutine only.

func (tr *mapTrace) render(outcome string) []byte {
	counters := map[string]int64{}
	for at, name := range mapTraceCounterNames {
		counters[name] = tr.counters[at]
	}
	for at, name := range mapTraceGrowNames {
		counters["grow."+name] = tr.grows[at]
	}
	for kind, count := range tr.ofKinds {
		if count > 0 {
			counters["of.memo_miss."+mapTraceKind(mapFactKind(kind))] = count
		}
	}
	tables := map[string]any{}
	for at, table := range tr.tables {
		tables[mapTraceTableNames[at]] = tr.top(table, mapTraceTableFunctions[at])
	}
	histograms := map[string][]int64{}
	for at, name := range mapTraceHistogramNames {
		histograms[name] = slices.Clone(tr.histograms[at][:])
	}
	seen, emitted, suppressed := map[string]int64{}, map[string]int64{}, map[string]int64{}
	for at, name := range mapTraceClassNames {
		seen[name], emitted[name] = tr.classSeen[at], tr.classEmitted[at]
		if tr.classSuppressed[at] > 0 {
			suppressed[name] = tr.classSuppressed[at]
		}
	}
	var analysisDone any
	if tr.doneAt > 0 {
		analysisDone = tr.doneAt.Seconds()
	}
	report := map[string]any{
		"fixture": tr.fixture, "outcome": outcome, "stop_reason": tr.stopReason,
		"diagnostic_only":  "a bounded stop is a diagnostic result, never a pass of the fixture",
		"analysis_seconds": tr.elapsed().Seconds(), "analysis_done_seconds": analysisDone, "phase": tr.phaseName,
		"resolvers_attached": tr.resolvers, "ticks": tr.ticks, "heap_bytes": tr.heap, "max_heap_bytes": tr.maxHeap,
		"limits": map[string]any{
			"wall_seconds": mapTraceWall.Seconds(), "ticks": mapTraceTickLimit, "heap_bytes": mapTraceHeapLimit,
			"heap_every_ticks": mapTraceHeapEvery, "event_bytes": mapTraceEventLimit, "ring": mapTraceRingSize,
			"top_rows": mapTraceTopRows, "stack_frames": mapTraceStackCap, "ids": mapTraceIDCap,
			"distinct_keys": mapTraceDistinctCap, "table_keys": mapTraceTableCap, "summary_states": mapTraceStateCap,
			"edges_per_summary": mapTraceEdgeCap, "edges": mapTraceEdgeTotal, "events_per_class": mapTraceClassCap,
		},
		"counters": counters,
		"gauges": map[string]int{
			"max_trace_depth": tr.maxDepth, "max_active_applications": tr.maxApplyActive, "max_apply_rounds": tr.maxApplyRounds,
			"max_active_loads": tr.maxLoading, "max_active_invocations": tr.maxInvocationActive,
			"max_active_same_function_heap_invocations": tr.maxSamePair, "max_tarjan_stack": tr.maxSummaryStack,
		},
		"distinct": map[string]any{
			"apply_keys": len(tr.applyKeys.seen), "apply_keys_saturated": tr.applyKeys.saturated,
			"load_keys": len(tr.loadKeys.seen), "load_keys_saturated": tr.loadKeys.saturated,
		},
		"tables": tables, "histograms": histograms, "resolver": tr.resolverState(), "tarjan": tr.tarjanState(),
		"probe":               tr.probeState(outcome),
		"current_global_user": tr.fnName(tr.currentUser), "active_stack": tr.stackState(), "last_events": tr.ringState(),
		"events": map[string]any{
			"bytes": tr.eventBytes, "seen": seen, "emitted": emitted, "suppressed_at_cap": suppressed, "write_error": tr.writeErr,
		},
		"truncation": map[string]any{
			"functions_refused": tr.fnRefused, "ids_refused": tr.idsRefused, "stack_dropped": tr.stackDropped,
			"summary_states_refused": tr.statesRefused, "edges_refused": tr.counters[traceCEdgesRefused],
			"apply_keys_saturated": tr.applyKeys.saturated, "load_keys_saturated": tr.loadKeys.saturated,
			"ring_overwritten": max(0, int64(tr.ringCount)-mapTraceRingSize), "events_suppressed_at_cap": suppressed,
		},
	}
	body, err := json.MarshalIndent(report, "", " ")
	if err != nil {
		return []byte(`{"render_error": ` + strconv.Quote(err.Error()) + "}\n")
	}
	return append(body, '\n')
}

func (tr *mapTrace) top(table *mapTraceTable, functions int) map[string]any {
	type row struct {
		key   mapTraceKey
		count int64
	}
	rows := make([]row, 0, len(table.counts))
	for key, count := range table.counts {
		rows = append(rows, row{key, count})
	}
	slices.SortFunc(rows, func(x, y row) int {
		if order := cmp.Compare(y.count, x.count); order != 0 {
			return order
		}
		if order := cmp.Compare(x.key.a, y.key.a); order != 0 {
			return order
		}
		if order := cmp.Compare(x.key.b, y.key.b); order != 0 {
			return order
		}
		return strings.Compare(x.key.s, y.key.s)
	})
	shown := make([]string, 0, mapTraceTopRows)
	for _, entry := range rows[:min(len(rows), mapTraceTopRows)] {
		var parts []string
		if functions > 0 {
			parts = append(parts, tr.nameOf(entry.key.a))
		}
		if functions > 1 {
			parts = append(parts, tr.nameOf(entry.key.b))
		}
		if entry.key.s != "" {
			parts = append(parts, entry.key.s)
		}
		shown = append(shown, strconv.FormatInt(entry.count, 10)+"  "+strings.Join(parts, " | "))
	}
	return map[string]any{"keys": len(table.counts), "refused": table.refused, "top": shown}
}

// probeState renders the probe: the costliest and most repeated contents
// keys, the last growth of each kind and, outside a running snapshot, the
// summaries that hold the most stores.
func (tr *mapTrace) probeState(outcome string) map[string]any {
	type keyed struct {
		key  mapTraceContentsKey
		stat *mapTraceContentsStat
	}
	rows := make([]keyed, 0, len(tr.contentsStats))
	for key, stat := range tr.contentsStats {
		rows = append(rows, keyed{key, stat})
	}
	show := func(order func(x, y keyed) int) []map[string]any {
		slices.SortFunc(rows, order)
		shown := []map[string]any{}
		for _, row := range rows[:min(len(rows), mapTraceTopRows)] {
			stat := row.stat
			shown = append(shown, map[string]any{
				"heap": tr.fnName(mapTraceFn(row.key.summary)), "base": mapTraceClip(tr.describe(row.key.base), 240), "path": row.key.path,
				"calls": stat.calls, "unchanged_length_calls": stat.unchanged, "total_length": stat.totalLength,
				"max_length": stat.maxLength, "covered": stat.covered, "partial": stat.partial, "rest_selected": stat.selected,
				"union_compared": stat.compared, "union_inserted": stat.inserted, "nanoseconds": stat.nanos,
				"select_nanoseconds": stat.selectNanos,
			})
		}
		return shown
	}
	growth := map[string]any{}
	for at, name := range mapTraceGrowNames {
		if last := tr.lastGrowth[at]; last.tick > 0 || last.nanos > 0 {
			growth[name] = map[string]any{"tick": last.tick, "seconds": float64(last.nanos) / 1e9}
		}
	}
	probe := map[string]any{
		"contents_keys": len(tr.contentsStats), "apply_once_keys": len(tr.onceSeen), "copy_classes": len(tr.copyClasses),
		"copy_heaps": len(tr.copyHeaps), "copy_keys": tr.copyKeys, "copy_lists": len(tr.copyLists),
		"contents_top_by_nanoseconds": show(func(x, y keyed) int { return cmp.Compare(y.stat.nanos, x.stat.nanos) }),
		"contents_top_by_calls":       show(func(x, y keyed) int { return cmp.Compare(y.stat.calls, x.stat.calls) }),
		"last_growth":                 growth,
	}
	if outcome != "running" {
		probe["store_heavy_summaries"] = tr.storeHeavy()
	}
	return probe
}

// storeHeavy is each of the summaries that hold the most stores, with its
// distinct (base, path, value) stores, its distinct guards, and its bases
// that hold the most stores.
func (tr *mapTrace) storeHeavy() []map[string]any {
	shown := []map[string]any{}
	if tr.resolver == nil {
		return shown
	}
	summaries := make([]*mapSummary, 0, len(tr.resolver.summaries))
	for _, summary := range tr.resolver.summaries {
		summaries = append(summaries, summary)
	}
	slices.SortFunc(summaries, func(x, y *mapSummary) int { return cmp.Compare(len(y.stores), len(x.stores)) })
	type triple struct {
		base  *mapFact
		path  string
		value *mapFact
	}
	for _, summary := range summaries[:min(len(summaries), mapTraceTopRows)] {
		triples, guards := map[triple]bool{}, map[*mapGuard]bool{}
		for _, stored := range summary.stores {
			triples[triple{stored.base, stored.path, stored.value}] = true
			guards[stored.guard] = true
		}
		bases := make([]*mapFact, 0, len(summary.byBase))
		for base := range summary.byBase {
			bases = append(bases, base)
		}
		slices.SortFunc(bases, func(x, y *mapFact) int { return cmp.Compare(len(summary.byBase[y]), len(summary.byBase[x])) })
		top := []string{}
		for _, base := range bases[:min(len(bases), 5)] {
			top = append(top, strconv.Itoa(len(summary.byBase[base]))+"  "+mapTraceClip(tr.describe(base), 240))
		}
		shown = append(shown, map[string]any{
			"summary": tr.summaryLabel(summary), "stores": len(summary.stores), "distinct_base_path_value": len(triples),
			"guard_variants": len(summary.stores) - len(triples), "distinct_guards": len(guards), "bases": len(summary.byBase),
			"top_bases": top,
		})
	}
	return shown
}

func (tr *mapTrace) resolverState() map[string]any {
	resolver := tr.resolver
	if resolver == nil {
		return nil
	}
	counts := resolver.counts
	return map[string]any{
		"summaries": len(resolver.summaries), "stack": len(resolver.stack), "facts": len(resolver.facts),
		"sets": len(resolver.sets), "lists": len(resolver.lists), "chains": len(resolver.chains),
		"invocations": len(resolver.invocations), "expanding": len(resolver.expanding), "quiet": len(resolver.quiet),
		"applying": len(resolver.applying), "loading": len(resolver.loading), "globals": len(resolver.globals),
		"global_active": len(resolver.globalActive), "global_stores": len(resolver.globalStores),
		"global_stores_read": resolver.globalStoresRead, "foreign": len(resolver.foreign),
		"every_global_user": resolver.everyGlobalUser, "resolving": resolver.resolving, "taints": len(resolver.taints),
		"global_readers": len(resolver.globalReaders), "readers_skipped": len(resolver.readersSkipped),
		"late": len(resolver.late), "leaks": len(resolver.leaks), "load_cuts": resolver.loadCuts,
		"readers": len(resolver.readers), "roots": len(resolver.roots), "failures": len(resolver.failures),
		"counts": map[string]int{
			"summaries": counts.summaries, "passes": counts.passes, "updates": counts.updates, "facts": counts.facts,
			"sets": counts.sets, "roots": counts.roots, "invocations": counts.invocations, "sweeps": counts.sweeps,
			"residuals": counts.residuals, "unknowns": counts.unknowns, "instructions": counts.instructions,
		},
	}
}

// tarjanState is the top of the resolver's Tarjan stack beside the top of the
// summaries whose passes are running.
func (tr *mapTrace) tarjanState() map[string]any {
	var stack, evaluating []string
	depth := 0
	if tr.resolver != nil {
		depth = len(tr.resolver.stack)
		for _, summary := range tr.resolver.stack[max(0, depth-8):] {
			stack = append(stack, tr.summaryLabel(summary))
		}
	}
	for _, summary := range tr.evaluating[max(0, len(tr.evaluating)-8):] {
		evaluating = append(evaluating, tr.summaryLabel(summary))
	}
	return map[string]any{
		"stack_depth": depth, "stack_top": stack, "evaluating_depth": len(tr.evaluating), "evaluating_top": evaluating,
	}
}

func (tr *mapTrace) stackState() map[string]any {
	const head, tail = 16, 96
	kinds := map[string]int{}
	for _, frame := range tr.stack {
		kinds[mapTraceFrameNames[frame.kind]]++
	}
	var frames []string
	for at := range tr.stack {
		if at == head && len(tr.stack) > head+tail {
			frames = append(frames, "… "+strconv.Itoa(len(tr.stack)-head-tail)+" frames …")
		}
		if at >= head && at < len(tr.stack)-tail {
			continue
		}
		frames = append(frames, strconv.Itoa(at)+" "+tr.frameLabel(tr.stack[at]))
	}
	return map[string]any{
		"depth": tr.depth, "kept": len(tr.stack), "dropped": tr.stackDropped, "max_depth": tr.maxDepth,
		"kinds": kinds, "frames": frames,
	}
}

func (tr *mapTrace) ringState() []string {
	count := min(tr.ringCount, mapTraceRingSize)
	records := make([]string, 0, count)
	for at := tr.ringCount - count; at < tr.ringCount; at++ {
		record := tr.ring[at%mapTraceRingSize]
		var b strings.Builder
		b.WriteString("tick " + strconv.FormatUint(record.tick, 10) + " " + record.what)
		tr.detail(&b, record.fn, record.heap, record.list, record.fact, record.path, record.n)
		records = append(records, b.String())
	}
	return records
}

func (tr *mapTrace) frameLabel(frame mapTraceFrame) string {
	var b strings.Builder
	b.WriteString(mapTraceFrameNames[frame.kind])
	tr.detail(&b, frame.fn, frame.heap, frame.list, frame.fact, frame.path, frame.n)
	if frame.rounds != 0 {
		b.WriteString(" rounds=" + strconv.Itoa(frame.rounds))
	}
	return b.String()
}

func (tr *mapTrace) detail(b *strings.Builder, fn, heap *ssa.Function, list *mapSetList, fact *mapFact, path string, n int) {
	if fn != nil {
		b.WriteString(" fn=" + tr.fnName(fn))
	}
	if heap != nil && heap != fn {
		b.WriteString(" heap=" + tr.fnName(heap))
	}
	if list != nil {
		b.WriteString(" inputs=list" + strconv.Itoa(int(tr.listID(list))) + "/" + strconv.Itoa(list.len))
	}
	if fact != nil {
		b.WriteString(" fact=" + tr.describe(fact))
	}
	if path != "" {
		b.WriteString(" path=" + mapTraceClip(path, 120))
	}
	if n != 0 {
		b.WriteString(" n=" + strconv.Itoa(n))
	}
}
