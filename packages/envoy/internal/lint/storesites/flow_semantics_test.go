//go:build storeaudit

package storesites

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticFlowKeepsExecutedBindings(t *testing.T) {
	const library = "flowsemantics"
	fixture := loadGeneratedFixture(t, "runner")
	requireExecutedCases(t, fixture, library, []executedCase{
		{"short_circuit_skips_writer", "shortCircuitAnd", nil, executed(library, "shortCircuitAnd", 0)},
		{"unconditional_immediate_writer", "immediateWriter", nil, executed(library, "immediateWriter", 1)},
		{"returned_single_path", "returnedOne", nil, executed(library, "returnedOne", 0)},
		{"returned_two_paths_direct", "returnedTwo", []string{"true"}, executed(library, "returnedTwo", 0)},
		{"returned_two_paths_forwarded", "returnedTwo", []string{"false"}, executed(library, "returnedTwo", 0)},
		{"unchanged_defer", "deferredStable", nil, executed(library, "deferredStable", 0)},
		{"direct_and_deferred_read_reassigned_cell", "deferredReassigned", nil, executed(library, "deferredReassigned", 1, 1)},
		{"defer_copies_argument_at_registration", "deferredSnapshot", nil, executed(library, "deferredSnapshot", 1, 0)},
		{"nonliteral_defer_applied_at_exit", "deferredWriter", nil, executed(library, "deferredWriter", 0, 1)},
		{"lifo_first_registered_writer_wins_at_exit", "deferredLIFO", nil, executed(library, "deferredLIFO", 0, 1)},
		{"ordered_async_reads_released_cell", "orderedGoroutine", nil, executed(library, "orderedGoroutine", 1)},
		{"known_capture_reads_invocation_time_cell", "knownCapture", nil, executed(library, "knownCapture", 1)},
		{"copied_callable_keeps_value_and_original_changes", "copiedValue", nil, executed(library, "copiedValue", 0, 1)},
		{"struct_writer_keeps_executed_binding", "structWriter", nil, executed(library, "structWriter", 1)},
		{"map_writer_keeps_executed_binding", "mapWriter", nil, executed(library, "mapWriter", 1)},
		{"slice_writer_keeps_executed_binding", "sliceWriter", nil, executed(library, "sliceWriter", 1)},
		{"returned_local_writer_keeps_executed_binding", "returnedLocalWriter", nil, executed(library, "returnedLocalWriter", 1)},
		{"library_callback_writer", "opaqueWriter", nil, executed(library, "opaqueWriter", 1)},
		{"library_callback_reader", "opaqueReader", nil, executed(library, "opaqueReader", 0)},
		{"known_boolean_callback_actual", "knownBoolean", nil, executed(library, "knownBoolean", 1)},
		{"variadic_selects_second_callable", "variadicSecond", nil, executed(library, "variadicSecond", 1)},
		{"named_callable_slice_selects_second", "namedSlice", nil, executed(library, "namedSlice", 1)},
		{"named_callable_slice_variadic_expansion", "namedVariadic", nil, executed(library, "namedVariadic", 1)},
		{"short_circuit_or_skips_writer", "shortCircuitOr", nil, executed(library, "shortCircuitOr", 0)},
		{"boolean_test_precedes_operand_effect", "testedBeforeEffect", nil, executed(library, "testedBeforeEffect", 1)},
		{"pointer_boolean_write_keeps_known_guard", "pointerBoolean", nil, executed(library, "pointerBoolean", 0)},
		{"range_boolean_write_keeps_known_guard", "rangeBoolean", nil, executed(library, "rangeBoolean", 0)},
		{"reevaluated_loop_condition", "changingLoop", nil, executed(library, "changingLoop", 1)},
		{"direct_recursion_keeps_writer", "recursiveWriter", nil, executed(library, "recursiveWriter", 1)},
		{"mutual_recursion_first_entry", "mutualWriterFirst", nil, executed(library, "mutualWriterFirst", 1)},
		{"mutual_recursion_second_entry", "mutualWriterSecond", nil, executed(library, "mutualWriterSecond", 1)},
		{"all_true_callback_applications_keep_writer", "overflowWriter", nil, executed(library, "overflowWriter", 1)},
		{"known_early_return_continuation", "earlyReturnTrue", nil, executed(library, "earlyReturnTrue", 1)},
		{"known_early_return_skips_writer", "earlyReturnFalse", nil, executed(library, "earlyReturnFalse", 0)},
		{"known_break_skips_writer", "breakTrue", nil, executed(library, "breakTrue", 0)},
		{"known_break_follows_writer", "breakFalse", nil, executed(library, "breakFalse", 1)},
		{"known_switch_invokes_writer", "switchTrue", nil, executed(library, "switchTrue", 1)},
		{"known_switch_skips_writer", "switchFalse", nil, executed(library, "switchFalse", 0)},
		{"returning_path_reaches_continuation", "panicNonreturn", []string{"false"}, executed(library, "panicNonreturn", 1)},
		{"recovered_panic_preserves_effects", "recoveredEffects", nil, executed(library, "recoveredEffects", 1)},
		{"nil_channel_default_keeps_callable", "nilSelectDefault", nil, executed(library, "nilSelectDefault", 0)},
		{"joined_child_writes_through_alias", "aliasedChildWriter", nil, executed(library, "aliasedChildWriter", 1)},
		{"immutable_async_capture", "immutableAsyncCapture", nil, executed(library, "immutableAsyncCapture", 0)},
		{"transitive_global_pointee", "globalPointee", nil, executed(library, "globalPointee", 0)},
		{"constructor_applications_have_distinct_cells", "distinctConstructorCells", nil, executed(library, "distinctConstructorCells", 0)},
		{"independent_predicates_keep_feasible_replacement", "knownIndependentPredicates", nil, executed(library, "independentPredicates", 1)},
		{"differing_predicates_replace_binding", "independentPredicates", []string{"1", "0"}, executed(library, "independentPredicates", 1)},
		{"equal_predicates_keep_binding", "independentPredicates", []string{"1", "1"}, executed(library, "independentPredicates", 0)},
		{"bounded_slice_view_uses_view_length", "boundedSliceView", nil, executed(library, "boundedSliceView", 0)},
		{"slice_offset_selects_first", "unknownSliceOffset", []string{"0"}, executed(library, "unknownSliceOffset", 0)},
		{"slice_offset_selects_second", "unknownSliceOffset", []string{"1"}, executed(library, "unknownSliceOffset", 1)},
		{"nonempty_map_runs_writer", "nonemptyMapRange", nil, executed(library, "nonemptyMapRange", 1)},
		{"integer_division_uses_integer_constant_kind", "integerDivision", nil, executed(library, "integerDivision", 1)},
		{"narrow_integer_wrap_selects_actual_branch", "narrowIntegerWrap", nil, executed(library, "narrowIntegerWrap", 1)},
		{"unused_nil_load_runs_recovery_writer", "unusedNilLoadRecovery", nil, executed(library, "unusedNilLoadRecovery", 1)},
		{"selected_closure_writes", "joinedClosureWriter", []string{"0"}, executed(library, "joinedClosureWriter", 1)},
		{"selected_closure_writes_nothing", "joinedClosureWriter", []string{"1"}, executed(library, "joinedClosureWriter", 0)},
		{"unrelated_scalar_write_keeps_direct_request", "unrelatedScalarWrite", nil, executed(library, "unrelatedScalarWrite", 0)},
		{"known_waitgroup_callback_keeps_typed_request", "knownAsyncRequest", nil, executed(library, "knownAsyncRequest", 0)},
	})
	t.Run("panic_path_cannot_reach_continuation", func(t *testing.T) {
		run := fixture.Run(t, library+"/panicNonreturn", "true")
		if output := outputOf(t, run); string(output.Effects) != `{"recovered":"stop"}` || len(output.Sent) != 0 || len(run.Candidates) != 0 {
			t.Fatalf("the panicking path left %s, sent %v and recorded %+v; want its panic and no request", output.Effects, output.Sent, run.Candidates)
		}
	})
}

func TestGeneratedCallablesKeepGoSemantics(t *testing.T) {
	const (
		library    = "language"
		connCall   = "(*github.com/nats-io/nats.go.Conn)."
		busPackage = "github.com/sjawhar/envoy/internal/bus"
		notFound   = "nats: stream not found"
	)
	native := func(pkg, function, call, store string) [][]register.SiteKey {
		return [][]register.SiteKey{{{Package: pkg, Function: function, Call: call, Store: store}}}
	}
	fixture := loadGeneratedFixture(t, "runner")
	for _, row := range []struct {
		name    string
		effects []string
		want    [][]register.SiteKey
	}{
		{"operands", []string{"receiver", "argument", "true", ""}, native(fixtureLibraries+library, "operands", connCall+"PublishMsg", "S")},
		{"message-later-operand", []string{"$JS.API.STREAM.INFO.S", "$JS.API.STREAM.INFO.T", ""}, native(fixtureLibraries+library, "messageLaterOperand", connCall+"RequestMsg", "T")},
		{"nil-connection", []string{"nats: invalid connection"}, nil},
		{"nil-interface", []string{"argument", "panic"}, nil},
		{"recover-in-publication-operand", []string{"nats: invalid connection"}, nil},
		{"recover-before-publication", []string{"sentinel", "nats: invalid connection"}, nil},
		{"recover-beside-literal", []string{"nats: invalid connection"}, nil},
		{"recover-in-publication-receiver", []string{"nats: invalid connection"}, nil},
		{"recover-in-publication-message", []string{"nats: invalid connection"}, nil},
		{"deferred-nil-publisher", []string{"argument", "panic"}, nil},
		{"deferred-publisher", []string{"registered", "sentinel"}, native(fixtureLibraries+library, "deferredPublisher", "("+fixtureLibraries+library+".publisher).PublishMsg", "S")},
		{"deferred-saved-publisher", []string{"registered", "sentinel"}, native(fixtureLibraries+library, "deferredPublisher", "publish", "S")},
		{"recovering-deferred-publisher", []string{"sentinel"}, nil},
		{"recovering-saved-publisher", []string{"sentinel"}, nil},
		{"launched-generic-method", []string{"$JS.API.STREAM.INFO.S"}, native(fixtureLibraries+library, "launchedGenericMethod", "("+fixtureLibraries+"generichelper.Reader).Lookup", "S")},
		{"reserved-name", []string{notFound}, executed(library, "reservedName", 0)},
		{"created-name", []string{notFound}, native(fixtureLibraries+library, "createdName", fixtureLibraries+library+".createdNameTarget", "S")},
		{"generic-explicit", []string{notFound, notFound}, append(native(fixtureLibraries+library, "genericExplicit", fixtureLibraries+"generichelper.LookupHidden", "S"), native(fixtureLibraries+library, "genericExplicit", fixtureLibraries+"generichelper.LookupAs", "S")...)},
		{"method-expressions", []string{notFound, notFound, "nats: bucket not found"}, append(append(executed(library, "methodExpressions", 0), native(fixtureLibraries+library, "methodExpressions", "("+fixtureLibraries+"generichelper.Reader).Lookup", "S")...), native(fixtureLibraries+library, "methodExpressions", "(github.com/nats-io/nats.go.KeyValueManager).KeyValue", "KV_missing")...)},
		{"shadowed-recover", []string{"sentinel", "0"}, [][]register.SiteKey{{{Package: fixtureLibraries + "shadowed", Function: "Deferred", Call: streamInfo, Store: "S"}}}},
		{"generic-recovery", []string{"sentinel", notFound}, native(fixtureLibraries+library, "genericRecovery", fixtureLibraries+library+".recoverGeneric", "S")},
		{"reflected-method-parameter", []string{""}, native(fixtureLibraries+library, "reflectedMethodParameter", "("+fixtureLibraries+library+".publisher).PublishMsg", "S")},
		{"defined", []string{"true", "defined", notFound}, executed(library, "defined", 0)},
		{"nil-defined", []string{"true", "true"}, nil},
		{"variadic", []string{"nil=true,len=0", "nil=false,len=0", "nil=false,len=2", "true", "[9 2]"}, executed(library, "variadic", 0, 0, 0)},
		{"generic", []string{notFound}, executed(library, "generic", 0)},
		{"recursive", []string{notFound}, executed(library, "recursive", 0)},
		{"recursive-deferred", []string{"registered"}, executed(library, "recursiveDeferred", 0)},
		{"returned", []string{notFound}, executed(library, "returned", 0)},
		{"defer", []string{"registered", notFound}, executed(library, "deferredSaved", 0)},
		{"nil-defer", []string{"registered", "panic"}, nil},
		{"direct-recover", []string{"sentinel", notFound}, executed(library, "recoverDirect", 0)},
		{"indirect-recover", []string{"sentinel", "<nil>", notFound}, executed(library, "recoverDirect", 0)},
		{"goexit", []string{notFound, "cleanup", "joined", notFound}, executed(library, "goexit", 0, 1)},
		{"child-after-return", []string{"parent-returned", notFound}, executed(library, "launchChild", 0)},
		{"go-operands", []string{"callee", "argument", notFound}, executed(library, "goOperands", 0)},
		{"watched-status", []string{"envoy_sessions", ""}, native(busPackage, "KeyValue.Status", "(github.com/nats-io/nats.go.KeyValue).Status", "KV_envoy_sessions")},
		{"launched-results-method", []string{"pair", "after:a:b", notFound, "make", "pair", "made:a:b", notFound}, executed(library, "resultTarget.record", 0, 0)},
		{"launched-results-value", []string{"pair", "before:a:b", notFound}, executed(library, "resultTarget.record", 0)},
		{"launched-promoted", []string{"x", "y"}, nil},
		{"publication-promoted", []string{"", ""}, append(native(fixtureLibraries+library, "publicationPromoted", connCall+"PublishMsg", "S"), native(fixtureLibraries+library, "publicationPromoted", "publish", "S")...)},
		{"generic-partial", []string{notFound}, native(fixtureLibraries+library, "genericPartial", fixtureLibraries+"generichelper.LookupAs", "S")},
		{"launched-nil-interface", []string{"parent-panic"}, nil},
		{"deferred-nil-interface", []string{"parent-panic"}, nil},
		{"variadic-value", []string{"nil=true,len=0", "nil=false,len=0", "nil=false,len=2", "true", "[9 2]"}, executed(library, "variadicStore", 0, 0, 0)},
		{"saved-recover", []string{"sentinel", notFound}, executed(library, "recoverDirect", 0)},
		{"panicking-saved", []string{"sentinel"}, executed(library, "panickingSaved", 0)},
		{"generic-hidden", []string{"", notFound}, native(fixtureLibraries+library, "genericHidden", fixtureLibraries+"generichelper.LookupHidden", "S")},
		{"initializer-ordering", []string{"first", "second", "plain", notFound}, executed(library, "storeReadingInitializer", 0)},
		{"publication-results", []string{"operands", "", "operands"}, [][]register.SiteKey{
			{{Package: fixtureLibraries + library, Function: "publicationResults", Call: connCall + "Publish", Store: "S"}},
			{{Package: fixtureLibraries + library, Function: "publicationResults", Call: connCall + "Publish", Store: "S", Ordinal: 1}},
		}},
		{"launched-hidden", []string{notFound}, native(fixtureLibraries+library, "launchedHidden", fixtureLibraries+"generichelper.LookupHidden", "S")},
		{"launched-method", []string{"shelf", notFound, notFound}, append(executed(library, "shelf", 0), native(fixtureLibraries+library, "launchedMethod", "("+fixtureLibraries+"generichelper.Reader).Lookup", "S")...)},
		{"launched-comparison", []string{"language.flag=true", notFound}, executed(library, "wanted", 0)},
		{"promoted-saved", []string{"first", ""}, native(fixtureLibraries+library, "promotedSaved", "saved", "S")},
		{"promoted-mutated", []string{"second", ""}, native(fixtureLibraries+library, "promotedMutated", connCall+"RequestMsg", "S")},
		{"promoted-anonymous", []string{""}, native(fixtureLibraries+library, "promotedAnonymous", connCall+"PublishMsg", "S")},
		{"promoted-deferred", []string{"deferred"}, native(fixtureLibraries+library, "promotedDeferred", connCall+"PublishMsg", "S")},
		{"promoted-methods", []string{"0"}, nil},
		{"dispatched-holder", []string{""}, native(fixtureLibraries+library, "dispatchedHolder", "("+fixtureLibraries+library+".publisher).PublishMsg", "S")},
		{"dispatched-anonymous", []string{""}, native(fixtureLibraries+library, "dispatchedAnonymous", "("+fixtureLibraries+library+".publisher).PublishMsg", "S")},
		{"dispatched-local", []string{"", ""}, [][]register.SiteKey{
			{{Package: fixtureLibraries + library, Function: "dispatchedLocal", Call: "(" + fixtureLibraries + library + ".publisher).PublishMsg", Store: "S"}},
			{{Package: fixtureLibraries + library, Function: "dispatchedLocal", Call: "(" + fixtureLibraries + library + ".publisher).PublishMsg", Store: "S", Ordinal: 1}},
		}},
		{"dispatched-generic", []string{"", ""}, [][]register.SiteKey{
			{{Package: fixtureLibraries + library, Function: "dispatchedGenericHolder", Call: "(" + fixtureLibraries + library + ".publisher).PublishMsg", Store: "S"}},
			{{Package: fixtureLibraries + library, Function: "dispatchedGenericHolder", Call: "(" + fixtureLibraries + library + ".publisher).PublishMsg", Store: "S", Ordinal: 1}},
		}},
		{"dispatched-saved", []string{""}, native(fixtureLibraries+library, "dispatchedSaved", "saved", "S")},
		{"dispatched-boxed", []string{""}, native(fixtureLibraries+library, "dispatchedBoxed", "("+fixtureLibraries+library+".publisher).PublishMsg", "S")},
		{"dispatched-zero", []string{"publisher", "panic"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := fixture.Run(t, library+"/"+row.name)
			var effects []string
			if err := json.Unmarshal(outputOf(t, run).Effects, &effects); err != nil || !slices.Equal(effects, row.effects) {
				t.Fatalf("the case had effects %q (%v), want %q", effects, err, row.effects)
			}
			requireExecutedRequests(t, fixture, run, row.want...)
		})
	}
}

func TestRelayRefusesEvidenceAfterLegacyNilPanic(t *testing.T) {
	const (
		legacy     = "GODEBUG=panicnil=1"
		legacyPlus = "GODEBUG=panicnil=+1"
		legacyLast = "GODEBUG=panicnil=0,panicnil=1"
		current    = "GODEBUG=panicnil=0"
	)
	relay, linked, plain := loadGeneratedFixture(t, "panicrelay"), loadGeneratedFixture(t, "panicrelay_legacy"), loadGeneratedFixture(t, "panicplain")
	relayed := func(origin register.GeneratedOrigin) bool { return origin.Relay }
	if !slices.ContainsFunc(relay.Map.Origins, relayed) || !slices.ContainsFunc(linked.Map.Origins, relayed) || slices.ContainsFunc(plain.Map.Origins, relayed) {
		t.Fatal("the programs do not differ in whether a relay can run")
	}
	for _, row := range []struct {
		name, function, mode string
		fixture              *generatedFixture
		effects              []string
		refused              bool
	}{
		{"non-nil panic", "nonnil", "", relay, []string{"recover:sentinel"}, false},
		{"non-nil panic in the legacy mode", "nonnil", legacy, relay, []string{"recover:sentinel"}, false},
		{"nil panic", "default-nil", "", relay, []string{"recover:PanicNilError"}, false},
		{"legacy nil panic from startup", "default-nil", legacy, relay, []string{"recover:nil"}, true},
		{"legacy nil panic after setenv", "legacy-nil", "", relay, []string{"recover:nil"}, true},
		{"legacy mode from startup with no nil panic", "legacy-startup-no-nil", legacy, relay, []string{"recover:nil"}, false},
		{"plus spelling with no nil panic", "legacy-startup-no-nil", legacyPlus, relay, []string{"recover:nil"}, false},
		{"plus spelling with only a non-nil panic", "nonnil", legacyPlus, relay, []string{"recover:sentinel"}, false},
		{"plus spelling with a nil panic", "default-nil", legacyPlus, relay, []string{"recover:nil"}, true},
		{"last setting wins with no nil panic", "legacy-startup-no-nil", legacyLast, relay, []string{"recover:nil"}, false},
		{"last setting wins with only a non-nil panic", "nonnil", legacyLast, relay, []string{"recover:sentinel"}, false},
		{"last setting wins with a nil panic", "default-nil", legacyLast, relay, []string{"recover:nil"}, true},
		{"legacy mode after setenv with no nil panic", "setenv-no-nil", "", relay, []string{"recover:nil"}, false},
		{"legacy mode after setenv with only a non-nil panic", "setenv-nonnil", current, relay, []string{"recover:sentinel"}, false},
		{"legacy mode after syscall setenv with no nil panic", "syscall-no-nil", "", relay, []string{"recover:nil"}, false},
		{"mode restored after a recovered nil panic", "restored-after-nil", "", relay, []string{"recover:nil"}, true},
		{"mode unset after a recovered nil panic", "unsetenv", "", relay, []string{"recover:nil"}, true},
		{"environment cleared after a recovered nil panic", "clearenv", "", relay, []string{"recover:nil"}, true},
		{"linked legacy default", "default-nil", "", linked, []string{"recover:nil"}, true},
		{"linked legacy default with no nil panic", "legacy-startup-no-nil", "", linked, []string{"recover:nil"}, false},
		{"linked legacy default with only a non-nil panic", "nonnil", "", linked, []string{"recover:sentinel"}, false},
		{"linked legacy default overridden at startup", "default-nil", current, linked, []string{"recover:PanicNilError"}, false},
		{"default mode restored by unsetenv before nil panic", "unsetenv-before-nil", current, relay, []string{"recover:PanicNilError"}, false},
		{"default mode restored by clearenv before nil panic", "clearenv-before-nil", current, relay, []string{"recover:PanicNilError"}, false},
		{"linked legacy default restored by unsetenv before nil panic", "unsetenv-before-nil", current, linked, []string{"recover:nil"}, true},
		{"linked legacy default restored by clearenv before nil panic", "clearenv-before-nil", current, linked, []string{"recover:nil"}, true},
		{"nil panic with no relay in startup legacy mode", "default-nil", legacy, plain, []string{"recover:nil", "nats: invalid connection"}, false},
		{"legacy nil panic with no relay", "legacy-nil", "", plain, []string{"nats: invalid connection"}, false},
		{"environment cleared with no relay", "clearenv", "", plain, []string{"nats: invalid connection"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var env []string
			if row.mode != "" {
				env = []string{row.mode}
			}
			original := row.fixture.Process(t, false, row.function, env, true)
			requireEffects(t, original, row.effects)
			if len(original.RecordData) != 0 {
				t.Fatalf("the untagged build recorded %s", original.RecordData)
			}
			generated := row.fixture.Process(t, true, row.function, env, true)
			if !row.refused {
				requireEffects(t, generated, row.effects)
				if len(generated.RecordData) != 0 || generated.Err != nil {
					t.Fatalf("the accepted run recorded %s, error %v", generated.RecordData, generated.Err)
				}
				return
			}
			var event struct {
				Event string `json:"event"`
			}
			if err := json.Unmarshal(generated.RecordData, &event); err != nil || event.Event != "legacy_nil_panic" {
				t.Fatalf("the refused run recorded %q (%v), want one legacy_nil_panic", generated.RecordData, err)
			}
			unrecorded := row.fixture.Process(t, true, row.function, env, false)
			for _, refused := range []generatedFixtureProcess{generated, unrecorded} {
				if refused.ExitCode == 0 || len(refused.Output) != 0 || len(refused.Records) != 0 {
					t.Fatalf("the refused run exited %d with output %q and records %+v", refused.ExitCode, refused.Output, refused.Records)
				}
			}
			if generated.Err == nil {
				t.Fatal("the evidence of a refused run was read as complete")
			}
			if len(unrecorded.RecordData) != 0 {
				t.Fatalf("a run with no record file recorded %s", unrecorded.RecordData)
			}
		})
	}
	noPanic := []string{"nats: stream not found", "nats: stream not found"}
	nonNilPanic := []string{"<nil>", "<nil>", "sentinel"}
	for _, row := range []struct {
		name, fixture, function, mode string
		effects                       []string
	}{
		{"startup legacy mode", "callables", "saved-siblings", legacy, noPanic},
		{"startup legacy mode with only a non-nil panic", "callables", "saved-siblings-nonnil", legacy, nonNilPanic},
		{"startup plus spelling", "callables", "saved-siblings", legacyPlus, noPanic},
		{"startup plus spelling with only a non-nil panic", "callables", "saved-siblings-nonnil", legacyPlus, nonNilPanic},
		{"startup last setting wins", "callables", "saved-siblings", legacyLast, noPanic},
		{"startup last setting wins with only a non-nil panic", "callables", "saved-siblings-nonnil", legacyLast, nonNilPanic},
		{"linked legacy default", "callables_legacy", "saved-siblings", "", noPanic},
		{"linked legacy default with only a non-nil panic", "callables_legacy", "saved-siblings-nonnil", "", nonNilPanic},
		{"runtime setenv legacy mode", "callables", "saved-siblings-setenv", current, noPanic},
		{"runtime setenv legacy mode with only a non-nil panic", "callables", "saved-siblings-setenv-nonnil", current, nonNilPanic},
	} {
		t.Run("exact keys/"+row.name, func(t *testing.T) {
			t.Parallel()
			fixture := loadGeneratedFixture(t, row.fixture)
			var env []string
			if row.mode != "" {
				env = []string{row.mode}
			}
			original := fixture.Process(t, false, row.function, env, true)
			requireEffects(t, original, row.effects)
			if original.Err != nil || len(original.RecordData) != 0 {
				t.Fatalf("the untagged run recorded %s, error %v", original.RecordData, original.Err)
			}
			generated := fixture.Process(t, true, row.function, env, true)
			requireEffects(t, generated, row.effects)
			if generated.Err != nil {
				t.Fatalf("the generated run's evidence failed: %v; stderr %s", generated.Err, generated.Stderr)
			}
			sibling := register.SiteKey{Package: fixture.Root, Function: "savedSiblings", Call: streamInfo, Store: "S"}
			other := sibling
			other.Ordinal = 1
			requireExecutedRequests(t, fixture, generatedFixtureRun{Output: generated.Output, Records: generated.Records, Candidates: generated.Candidates}, []register.SiteKey{sibling}, []register.SiteKey{other})
		})
	}
}

func requireEffects(t *testing.T, process generatedFixtureProcess, want []string) {
	t.Helper()
	var effects []string
	if err := json.Unmarshal(bytes.TrimSpace(process.Output), &effects); process.ExitCode != 0 || err != nil || !slices.Equal(effects, want) {
		t.Fatalf("the run exited %d with effects %q (%v), want %q; stderr %s", process.ExitCode, effects, err, want, process.Stderr)
	}
}
