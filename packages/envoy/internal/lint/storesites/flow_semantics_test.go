package storesites

import (
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticFlowKeepsExecutedBindings(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/flowsemantics"
	var list register.List
	for _, row := range []struct {
		function string
		count    int
	}{
		{"shortCircuitAnd", 2}, {"immediateWriter", 2},
		{"returnedOne", 1}, {"returnedTwo", 1}, {"deferredStable", 1},
		{"deferredReassigned", 2}, {"deferredSnapshot", 2}, {"deferredWriter", 2},
		{"deferredLIFO", 3}, {"orderedGoroutine", 2}, {"knownCapture", 2},
		{"copiedValue", 2}, {"structWriter", 2}, {"mapWriter", 2},
		{"sliceWriter", 2}, {"returnedLocalWriter", 2}, {"opaqueWriter", 2},
		{"opaqueReader", 1}, {"knownBoolean", 2}, {"variadicSecond", 2},
		{"namedSlice", 2}, {"namedVariadic", 2}, {"shortCircuitOr", 2},
		{"testedBeforeEffect", 2}, {"pointerBoolean", 2}, {"rangeBoolean", 2},
		{"changingLoop", 2}, {"recursiveWriter", 2}, {"mutualWriterFirst", 2},
		{"mutualWriterSecond", 2}, {"overflowWriter", 2}, {"earlyReturnTrue", 2},
		{"earlyReturnFalse", 2}, {"breakTrue", 2}, {"breakFalse", 2},
		{"switchTrue", 2}, {"switchFalse", 2}, {"panicNonreturn", 2},
		{"recoveredEffects", 2}, {"nilSelectDefault", 1},
		{"aliasedChildWriter", 2}, {"immutableAsyncCapture", 1}, {"globalPointee", 2},
		{"distinctConstructorCells", 2}, {"independentPredicates", 2},
		{"boundedSliceView", 2}, {"unknownSliceOffset", 2}, {"nonemptyMapRange", 2},
		{"integerDivision", 2}, {"narrowIntegerWrap", 2}, {"unusedNilLoadRecovery", 2},
		{"joinedClosureWriter", 2}, {"unrelatedScalarWrite", 1}, {"knownAsyncRequest", 1},
	} {
		for ordinal := range row.count {
			list.Sites = append(list.Sites, site(root, row.function, streamInfo, "S", ordinal, register.VerbInfo))
		}
	}
	results := analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("index analysis results: %v", results)
	}
	consumer, err := storeaudit.NewAttributor(results[0].Result.(*register.Index))
	if err != nil {
		t.Fatal(err)
	}
	frame := func(function string, line int) storeaudit.Frame {
		return storeaudit.Frame{Function: root + "." + function, File: "main.go", Line: line}
	}
	semantic := func(function string, line int) storeaudit.Frame {
		return storeaudit.Frame{Function: root + "." + function, File: "semantics.go", Line: line}
	}
	key := func(function string, ordinal int) register.SiteKey {
		return register.SiteKey{Package: root, Function: function, Call: streamInfo, Store: "S", Ordinal: ordinal}
	}
	for _, row := range []struct {
		name         string
		frames       []storeaudit.Frame
		want         []register.SiteKey
		allowRefusal bool
	}{
		{"short_circuit_skips_writer", []storeaudit.Frame{frame("shortCircuitAnd", 16)}, []register.SiteKey{key("shortCircuitAnd", 0)}, false},
		{"unconditional_immediate_writer", []storeaudit.Frame{frame("immediateWriter", 24)}, []register.SiteKey{key("immediateWriter", 1)}, false},
		{"returned_single_path", []storeaudit.Frame{semantic("oneWrapper.func1", 15), semantic("returnedOne", 31)}, []register.SiteKey{key("returnedOne", 0)}, false},
		{"returned_two_paths_direct", []storeaudit.Frame{semantic("twoWrapper.func1", 22), semantic("returnedTwo", 36)}, []register.SiteKey{key("returnedTwo", 0)}, false},
		{"returned_two_paths_forwarded", []storeaudit.Frame{semantic("invokeLookup", 10), semantic("twoWrapper.func1", 25), semantic("returnedTwo", 36)}, []register.SiteKey{key("returnedTwo", 0)}, false},
		{"unchanged_defer", []storeaudit.Frame{semantic("deferredStable.func1", 42), semantic("deferredStable", 44)}, []register.SiteKey{key("deferredStable", 0)}, false},
		{"defer_reads_reassigned_cell", []storeaudit.Frame{semantic("deferredReassigned.func1", 50), semantic("deferredReassigned", 54)}, []register.SiteKey{key("deferredReassigned", 1)}, false},
		{"direct_before_reassigned_defer", []storeaudit.Frame{semantic("deferredReassigned", 53)}, []register.SiteKey{key("deferredReassigned", 1)}, false},
		{"defer_copies_argument_at_registration", []storeaudit.Frame{semantic("deferredSnapshot.func1", 60), semantic("deferredSnapshot", 64)}, []register.SiteKey{key("deferredSnapshot", 0)}, false},
		{"direct_after_deferred_argument_copy", []storeaudit.Frame{semantic("deferredSnapshot", 63)}, []register.SiteKey{key("deferredSnapshot", 1)}, false},
		{"nonliteral_defer_not_yet_applied", []storeaudit.Frame{semantic("deferredWriter", 79)}, []register.SiteKey{key("deferredWriter", 0)}, false},
		{"nonliteral_defer_applied_at_exit", []storeaudit.Frame{semantic("deferredWriter.func1", 74), semantic("deferredWriter", 80)}, []register.SiteKey{key("deferredWriter", 1)}, false},
		{"lifo_writers_not_yet_applied", []storeaudit.Frame{semantic("deferredLIFO", 94)}, []register.SiteKey{key("deferredLIFO", 0)}, false},
		{"lifo_first_registered_writer_wins", []storeaudit.Frame{semantic("deferredLIFO.func1", 86), semantic("deferredLIFO", 95)}, []register.SiteKey{key("deferredLIFO", 1)}, false},
		{"ordered_async_no_stale_credit", []storeaudit.Frame{semantic("orderedGoroutine.func1", 104)}, []register.SiteKey{key("orderedGoroutine", 1)}, true},
		{"known_capture_reads_invocation_time_cell", []storeaudit.Frame{semantic("knownCapture.func1", 115), semantic("knownCapture", 118)}, []register.SiteKey{key("knownCapture", 1)}, false},
		{"copied_callable_keeps_value", []storeaudit.Frame{semantic("copiedValue", 125)}, []register.SiteKey{key("copiedValue", 0)}, false},
		{"original_callable_after_copy", []storeaudit.Frame{semantic("copiedValue", 126)}, []register.SiteKey{key("copiedValue", 1)}, false},
		{"struct_writer_keeps_executed_binding", []storeaudit.Frame{semantic("structWriter", 135)}, []register.SiteKey{key("structWriter", 1)}, false},
		{"map_writer_keeps_executed_binding", []storeaudit.Frame{semantic("mapWriter", 144)}, []register.SiteKey{key("mapWriter", 1)}, false},
		{"slice_writer_keeps_executed_binding", []storeaudit.Frame{semantic("sliceWriter", 153)}, []register.SiteKey{key("sliceWriter", 1)}, false},
		{"returned_local_writer_keeps_executed_binding", []storeaudit.Frame{semantic("returnedLocalWriter", 166)}, []register.SiteKey{key("returnedLocalWriter", 1)}, false},
		{"opaque_callback_writer_no_stale_credit", []storeaudit.Frame{semantic("opaqueWriter", 175)}, []register.SiteKey{key("opaqueWriter", 1)}, true},
		{"opaque_callback_reader_or_refusal", []storeaudit.Frame{semantic("opaqueReader.func1", 182), {Function: "sync.(*Once).doSlow", File: "once.go", Line: 78}, {Function: "sync.(*Once).Do", File: "once.go", Line: 69}, semantic("opaqueReader", 181)}, []register.SiteKey{key("opaqueReader", 0)}, true},
		{"known_boolean_callback_actual", []storeaudit.Frame{semantic("knownBoolean", 197)}, []register.SiteKey{key("knownBoolean", 1)}, false},
		{"variadic_selects_second_callable", []storeaudit.Frame{semantic("variadicSecond.func1", 202), semantic("variadicSecond", 204)}, []register.SiteKey{key("variadicSecond", 1)}, false},
		{"named_callable_slice_selects_second", []storeaudit.Frame{semantic("invokeNamedSlice", 208), semantic("namedSlice", 213)}, []register.SiteKey{key("namedSlice", 1)}, false},
		{"named_callable_slice_variadic_expansion", []storeaudit.Frame{semantic("invokeVariadic", 217), semantic("namedVariadic", 222)}, []register.SiteKey{key("namedVariadic", 1)}, false},
		{"short_circuit_or_skips_writer", []storeaudit.Frame{semantic("shortCircuitOr", 231)}, []register.SiteKey{key("shortCircuitOr", 0)}, false},
		{"boolean_test_precedes_operand_effect", []storeaudit.Frame{semantic("testedBeforeEffect", 243)}, []register.SiteKey{key("testedBeforeEffect", 1)}, false},
		{"pointer_boolean_write_keeps_known_guard", []storeaudit.Frame{semantic("pointerBoolean", 254)}, []register.SiteKey{key("pointerBoolean", 0)}, false},
		{"range_boolean_write_keeps_known_guard", []storeaudit.Frame{semantic("rangeBoolean", 265)}, []register.SiteKey{key("rangeBoolean", 0)}, false},
		{"reevaluated_loop_condition", []storeaudit.Frame{semantic("changingLoop", 277)}, []register.SiteKey{key("changingLoop", 1)}, false},
		{"direct_recursion_keeps_writer", []storeaudit.Frame{semantic("recursiveWriter", 293)}, []register.SiteKey{key("recursiveWriter", 1)}, false},
		{"mutual_recursion_first_entry", []storeaudit.Frame{semantic("mutualWriterFirst", 317)}, []register.SiteKey{key("mutualWriterFirst", 1)}, false},
		{"mutual_recursion_second_entry", []storeaudit.Frame{semantic("mutualWriterSecond", 325)}, []register.SiteKey{key("mutualWriterSecond", 1)}, false},
		{"all_true_callback_applications_keep_writer", []storeaudit.Frame{semantic("overflowWriter", 357)}, []register.SiteKey{key("overflowWriter", 1)}, false},
		{"known_early_return_continuation", []storeaudit.Frame{semantic("earlyReturnTrue", 372)}, []register.SiteKey{key("earlyReturnTrue", 1)}, false},
		{"known_early_return_skips_writer", []storeaudit.Frame{semantic("earlyReturnFalse", 380)}, []register.SiteKey{key("earlyReturnFalse", 0)}, false},
		{"known_break_skips_writer", []storeaudit.Frame{semantic("breakTrue", 398)}, []register.SiteKey{key("breakTrue", 0)}, false},
		{"known_break_follows_writer", []storeaudit.Frame{semantic("breakFalse", 406)}, []register.SiteKey{key("breakFalse", 1)}, false},
		{"known_switch_invokes_writer", []storeaudit.Frame{semantic("switchTrue", 422)}, []register.SiteKey{key("switchTrue", 1)}, false},
		{"known_switch_skips_writer", []storeaudit.Frame{semantic("switchFalse", 430)}, []register.SiteKey{key("switchFalse", 0)}, false},
		{"panic_path_cannot_reach_continuation", []storeaudit.Frame{semantic("panicNonreturn", 445)}, []register.SiteKey{key("panicNonreturn", 1)}, false},
		{"recovered_panic_preserves_effects", []storeaudit.Frame{semantic("recoveredEffects", 461)}, []register.SiteKey{key("recoveredEffects", 1)}, false},
		{"nil_channel_default_keeps_callable", []storeaudit.Frame{semantic("nilSelectDefault", 471)}, []register.SiteKey{key("nilSelectDefault", 0)}, false},
		{"aliased_child_writer_no_stale_credit", []storeaudit.Frame{semantic("aliasedChildWriter", 483)}, nil, true},
		{"immutable_async_capture", []storeaudit.Frame{semantic("immutableAsyncCapture.func1", 489)}, []register.SiteKey{key("immutableAsyncCapture", 0)}, false},
		{"transitive_global_pointee", []storeaudit.Frame{semantic("globalPointee", 507)}, []register.SiteKey{key("globalPointee", 0)}, false},
		{"constructor_applications_have_distinct_cells", []storeaudit.Frame{semantic("distinctConstructorCells", 519)}, []register.SiteKey{key("distinctConstructorCells", 0)}, false},
		{"independent_predicates_keep_feasible_replacement", []storeaudit.Frame{semantic("independentPredicates", 531), semantic("knownIndependentPredicates", 535)}, []register.SiteKey{key("independentPredicates", 1)}, false},
		{"independent_unknown_predicates_keep_both_bindings", []storeaudit.Frame{semantic("independentPredicates", 531)}, nil, true},
		{"bounded_slice_view_uses_view_length", []storeaudit.Frame{semantic("lastCallback", 539), semantic("boundedSliceView", 544)}, []register.SiteKey{key("boundedSliceView", 0)}, false},
		{"unknown_slice_offset_no_stale_credit", []storeaudit.Frame{semantic("unknownSliceOffset", 549)}, nil, true},
		{"nonempty_map_runs_writer", []storeaudit.Frame{semantic("nonemptyMapRange", 557)}, []register.SiteKey{key("nonemptyMapRange", 1)}, false},
		{"integer_division_uses_integer_constant_kind", []storeaudit.Frame{semantic("integerDivision", 567)}, []register.SiteKey{key("integerDivision", 1)}, false},
		{"narrow_integer_wrap_selects_actual_branch", []storeaudit.Frame{semantic("narrowIntegerWrap", 577)}, []register.SiteKey{key("narrowIntegerWrap", 1)}, false},
		{"unused_nil_load_runs_recovery_writer", []storeaudit.Frame{semantic("unusedNilLoadRecovery", 595)}, []register.SiteKey{key("unusedNilLoadRecovery", 1)}, false},
		{"joined_closure_retains_write_footprint", []storeaudit.Frame{semantic("joinedClosureWriter", 604)}, nil, true},
		{"unrelated_scalar_write_keeps_direct_request", []storeaudit.Frame{semantic("unrelatedScalarWrite", 611)}, []register.SiteKey{key("unrelatedScalarWrite", 0)}, false},
		{"known_waitgroup_callback_keeps_typed_request", []storeaudit.Frame{semantic("knownAsyncRequest.func1", 617), {Function: "sync.(*WaitGroup).Go.func1", File: "waitgroup.go", Line: 258}}, []register.SiteKey{key("knownAsyncRequest", 0)}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			native := storeaudit.Frame{Function: "github.com/nats-io/nats%2ego.(*js).StreamInfo", File: "jsm.go", Line: 1}
			synthetic := storeaudit.Record{
				Store: "S", Verb: register.VerbInfo,
				Frames:      append([]storeaudit.Frame{native}, row.frames...),
				Description: "synthetic semantic-flow request: " + row.name,
			}
			reached, unlisted, err := consumer.Attribute(root, []storeaudit.Record{synthetic})
			if row.allowRefusal && len(reached) == 0 && (err != nil || len(unlisted) == 1) {
				return
			}
			if err != nil || len(unlisted) != 0 || len(reached) != len(row.want) {
				t.Fatalf("reached %v, unlisted %v, error %v; want %v", reached, unlisted, err, row.want)
			}
			for _, entry := range list.Sites {
				if reached[entry.SiteKey] != slices.Contains(row.want, entry.SiteKey) {
					t.Errorf("reached[%s] = %t, want %v", entry.SiteKey, reached[entry.SiteKey], row.want)
				}
			}
		})
	}
}
