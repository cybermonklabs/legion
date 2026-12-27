package fixtureregister

import (
	"slices"

	register "github.com/sjawhar/envoy/internal/storesites"
)

const Prefix = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/"
const Libraries = Prefix + "storeauditfixture/"
const streamInfo = "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo"

var Roots = []string{Prefix + "callables", Prefix + "runner", Prefix + "rootcompositiona", Prefix + "rootcompositionb", Prefix + "panicrelay", Prefix + "panicplain"}

func add(list *register.List, pkg, function, call, store string, ordinal int, verbs ...register.Verb) {
	list.Sites = append(list.Sites, register.Site{SiteKey: register.SiteKey{Package: pkg, Function: function, Call: call, Store: store, Ordinal: ordinal}, Verbs: verbs, Mode: register.ModeNotReached})
}
func streamRows(list *register.List, pkg string, rows ...struct {
	function string
	count    int
}) {
	for _, row := range rows {
		for ordinal := range row.count {
			add(list, pkg, row.function, streamInfo, "S", ordinal, register.VerbInfo)
		}
	}
}
func Extend(list register.List) register.List {
	list.Sites = slices.Clone(list.Sites)
	list.Helpers = slices.Clone(list.Helpers)
	for ordinal := range 2 {
		add(&list, Prefix+"callables", "savedSiblings", streamInfo, "S", ordinal, register.VerbInfo)
	}
	streamRows(&list, Libraries+"callbackflow", []struct {
		function string
		count    int
	}{
		{"unused", 1}, {"ignoredAlias", 1}, {"invoked", 1}, {"reassigned", 2}, {"captured", 2}, {"branches", 2}, {"alternatives", 2}, {"ignore", 1},
	}...)
	streamRows(&list, Libraries+"executionflow", []struct {
		function string
		count    int
	}{
		{"capturedLater", 2}, {"immediateWrites", 2}, {"aliasedWrites", 2}, {"capturedOnce", 1}, {"copiedCapture", 2}, {"namedAlias", 1}, {"constrained", 1}, {"literalAlias", 1},
		{"fallbackTrue", 1}, {"fallbackFalse", 1}, {"fallbackUnknown", 1}, {"forwardTrue", 1}, {"forwardFalse", 1}, {"forwardIgnored", 1}, {"crossInvoked", 1}, {"crossReplaced", 1}, {"crossForwarded", 1}, {"withFallback", 1}, {"ignore", 1},
		{"maybeWritesTrue", 2}, {"maybeWritesFalse", 2}, {"maybeWritesUnknown", 2}, {"orderedWrites", 3}, {"orderedMaybeTrue", 3}, {"orderedMaybeFalse", 3}, {"orderedMaybeUnknown", 3},
	}...)
	add(&list, Libraries+"callableflow", "Replace", streamInfo, "S", 0, register.VerbInfo)
	add(&list, Libraries+"returnedcallables", "Give", streamInfo, "S", 0, register.VerbInfo)
	add(&list, Libraries+"returnedcallables", "GiveWrapped", streamInfo, "S", 0, register.VerbInfo)
	add(&list, Libraries+"returnedorigins", "inward", streamInfo, "S", 0, register.VerbInfo)
	streamRows(&list, Libraries+"flowsemantics", []struct {
		function string
		count    int
	}{
		{"shortCircuitAnd", 2}, {"immediateWriter", 2}, {"returnedOne", 1}, {"returnedTwo", 1}, {"deferredStable", 1}, {"deferredReassigned", 2}, {"deferredSnapshot", 2}, {"deferredWriter", 2},
		{"deferredLIFO", 3}, {"orderedGoroutine", 2}, {"knownCapture", 2}, {"copiedValue", 2}, {"structWriter", 2}, {"mapWriter", 2}, {"sliceWriter", 2}, {"returnedLocalWriter", 2},
		{"opaqueWriter", 2}, {"opaqueReader", 1}, {"knownBoolean", 2}, {"variadicSecond", 2}, {"namedSlice", 2}, {"namedVariadic", 2}, {"shortCircuitOr", 2}, {"testedBeforeEffect", 2},
		{"pointerBoolean", 2}, {"rangeBoolean", 2}, {"changingLoop", 2}, {"recursiveWriter", 2}, {"mutualWriterFirst", 2}, {"mutualWriterSecond", 2}, {"overflowWriter", 2},
		{"earlyReturnTrue", 2}, {"earlyReturnFalse", 2}, {"breakTrue", 2}, {"breakFalse", 2}, {"switchTrue", 2}, {"switchFalse", 2}, {"panicNonreturn", 2}, {"recoveredEffects", 2},
		{"nilSelectDefault", 1}, {"aliasedChildWriter", 2}, {"immutableAsyncCapture", 1}, {"globalPointee", 2}, {"distinctConstructorCells", 2}, {"independentPredicates", 2},
		{"boundedSliceView", 2}, {"unknownSliceOffset", 2}, {"nonemptyMapRange", 2}, {"integerDivision", 2}, {"narrowIntegerWrap", 2}, {"unusedNilLoadRecovery", 2},
		{"joinedClosureWriter", 2}, {"unrelatedScalarWrite", 1}, {"knownAsyncRequest", 1},
	}...)
	shared := Libraries + "rootcomposition"
	call := "(" + shared + ".Lookup).StreamInfo"
	add(&list, shared, "Invoke", call, "S", 0, register.VerbInfo)
	list.Helpers = append(list.Helpers, register.Helper{Call: call, Param: 0, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}})
	boundaryRows(&list)
	objectRows(&list)
	languageRows(&list)
	raw := Libraries + "rawpublication"
	for _, row := range []struct {
		function string
		stores   []string
	}{
		{"innerEqual", []string{"S"}}, {"innerDifferent", []string{"T"}}, {"outerEqual", []string{"S"}}, {"outerDifferent", []string{"S"}},
		{"innerMismatch", []string{"S", "T"}}, {"outerMismatch", []string{"S"}}, {"nothing", []string{"S"}}, {"otherSubject", []string{"S", "T"}}, {"copiedRetry", []string{"S"}},
	} {
		for _, store := range row.stores {
			add(&list, raw, row.function, raw+".rawRequest", store, 0, register.VerbInfo)
		}
	}
	for _, store := range []string{"KV_causal_handles", "KV_envoy_sessions"} {
		add(&list, Prefix+"runner", "run", "github.com/sjawhar/envoy/internal/bus.OpenKeyValue", store, 0, register.VerbInfo)
	}
	for _, store := range []string{"OBJ_A", "OBJ_B"} {
		add(&list, Prefix+"runner", "setupObjects", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", store, 0, register.VerbInfo)
		add(&list, Prefix+"runner", "setupObjects", "(github.com/nats-io/nats.go/jetstream.ObjectStoreManager).ObjectStore", store, 0, register.VerbInfo)
	}
	add(&list, Prefix+"panicrelay", "exercise", "(github.com/nats-io/nats.go.KeyValue).Status", "KV_relay", 0, register.VerbInfo)
	for ordinal := range 2 {
		add(&list, Libraries+"rawparked", "requests", "(*github.com/nats-io/nats.go.Conn).RequestWithContext", "S", ordinal, register.VerbInfo)
	}
	for _, method := range []string{"Publish", "PublishRequest", "PublishMsg", "Request", "RequestMsg", "RequestMsgWithContext"} {
		add(&list, Libraries+"rawparked", "requests", "(*github.com/nats-io/nats.go.Conn)."+method, "S", 0, register.VerbInfo)
	}
	add(&list, Libraries+"rawparked", "listings", "(github.com/nats-io/nats.go.JetStreamManager).StreamNames", "", 0, register.VerbNames)
	add(&list, Libraries+"rawparked", "listings", "(github.com/nats-io/nats.go/jetstream.StreamManager).StreamNames", "", 0, register.VerbNames)
	add(&list, Libraries+"rawparked", "listings", "(github.com/nats-io/nats.go/jetstream.StreamManager).Stream", "S", 0, register.VerbInfo)
	return list
}
func boundaryRows(list *register.List) {
	root := Prefix + "requestboundary"
	for _, function := range []string{"Named", "alternate", "Literal", "chooseLiteral", "Transparent", "ObserverInner", "ObserverOuter"} {
		add(list, root, function, streamInfo, "S", 0, register.VerbInfo)
	}
	for _, row := range []struct{ function, call string }{
		{"transparentMiddle", "transparentLeaf"}, {"ObserverHelperOuter", "observerHelper"}, {"Interface", "interfaceWithin"}, {"Asserted", "assertedWithin"}, {"NativeInterface", "nativeWithin"}, {"RawCallback", "rawMessage"},
	} {
		add(list, root, row.function, root+"."+row.call, "S", 0, register.VerbInfo)
	}
	add(list, root, "RawUnhooked", "(*github.com/nats-io/nats.go.Conn).RequestWithContext", "S", 0, register.VerbInfo)
	add(list, root, "MultiOperation", root+".multiOperation", "S", 0, register.VerbDelete, register.VerbInfo)
	for ordinal := range 2 {
		add(list, root, "SiblingOperations", root+".multiOperation", "S", ordinal, register.VerbDelete, register.VerbInfo)
	}
	list.Helpers = append(list.Helpers,
		register.Helper{Call: root + ".transparentLeaf", Param: 1, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
		register.Helper{Call: "(" + root + ".streamLookup).StreamInfo", Param: 0, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
		register.Helper{Call: "(" + root + ".nativeLookup).StreamInfo", Param: 0, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}})
}
func objectRows(list *register.List) {
	root := Prefix + "objectcausal"
	legacy := "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	modern := "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"
	for _, row := range []struct{ function, call string }{{"ReadLegacy", legacy}, {"ReadModern", modern}} {
		for _, ordinal := range []int{0, 2} {
			for _, store := range []string{"OBJ_A", "OBJ_B"} {
				add(list, root, row.function, row.call, store, ordinal, register.VerbMsgGet)
			}
			for _, store := range []string{"OBJ_B", "OBJ_C"} {
				add(list, root, row.function, row.call, store, ordinal+1, register.VerbInfo, register.VerbMsgGet)
			}
		}
	}
	for _, row := range []struct{ function, call string }{{"SameLegacy", legacy}, {"SameModern", modern}} {
		add(list, root, row.function, row.call, "OBJ_A", 0, register.VerbMsgGet)
		add(list, root, row.function, row.call, "OBJ_A", 1, register.VerbInfo, register.VerbMsgGet)
	}
	for _, row := range []struct{ function, call string }{{"ReadHelpersLegacy", root + ".nestedLegacy"}, {"ReadHelpersModern", root + ".nestedModern"}, {"SameHelpersLegacy", root + ".nestedLegacy"}, {"SameHelpersModern", root + ".nestedModern"}} {
		for _, store := range []string{"OBJ_A", "OBJ_B"} {
			add(list, root, row.function, row.call, store, 0, register.VerbMsgGet)
			if row.function == "ReadHelpersLegacy" || row.function == "ReadHelpersModern" {
				add(list, root, row.function, row.call, store, 1, register.VerbMsgGet)
			}
		}
	}
	for _, row := range []struct{ function, call string }{{"readLegacy", legacy}, {"readModern", modern}} {
		for _, store := range []string{"OBJ_A", "OBJ_B", "OBJ_C"} {
			add(list, root, row.function, row.call, store, 0, register.VerbInfo, register.VerbMsgGet)
		}
	}
	add(list, root, "MixedStreamAPIs", root+".mixedStreamAPIs", "OBJ_A", 0, register.VerbInfo)
	for _, row := range []struct{ function, helper, call string }{{"MixedOperationsLegacy", "mixedOperationsLegacy", legacy}, {"MixedOperationsModern", "mixedOperationsModern", modern}} {
		for ordinal := range 2 {
			add(list, root, row.function, root+"."+row.helper, "OBJ_A", ordinal, register.VerbMsgGet)
		}
		add(list, root, row.helper, row.call, "OBJ_A", 0, register.VerbInfo, register.VerbMsgGet)
	}
	add(list, root, "MixedReadAPIs", root+".mixedReadAPIs", "OBJ_A", 0, register.VerbMsgGet)
	for _, call := range []string{legacy, modern} {
		add(list, root, "mixedReadAPIs", call, "OBJ_A", 0, register.VerbInfo, register.VerbMsgGet)
	}
	root = Prefix + "objectfolded"
	for _, row := range []struct{ function, open, get string }{{"ReadLegacy", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", legacy}, {"ReadModern", "(github.com/nats-io/nats.go/jetstream.ObjectStoreManager).ObjectStore", modern}} {
		add(list, root, row.function, row.open, "OBJ_A", 0, register.VerbInfo)
		add(list, root, row.function, row.get, "OBJ_A", 0, register.VerbMsgGet)
		add(list, root, row.function, row.get, "OBJ_A", 1, register.VerbInfo, register.VerbMsgGet)
	}
	root = Libraries + "objectrepeated"
	add(list, root, "known", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", "OBJ_source", 0, register.VerbInfo)
	add(list, root, "aliases", streamInfo, "S", 0, register.VerbInfo)
	for _, row := range []struct{ function, call string }{{"legacy", legacy}, {"modern", modern}, {"ambiguous", "(github.com/nats-io/nats.go.ObjectStore).GetFile"}} {
		for _, ordinal := range []int{0, 2} {
			add(list, root, row.function, row.call, "OBJ_A", ordinal, register.VerbMsgGet)
			add(list, root, row.function, row.call, "OBJ_B", ordinal+1, register.VerbInfo, register.VerbMsgGet)
		}
	}
	for ordinal := range 2 {
		add(list, root, "known", legacy, "OBJ_source", ordinal, register.VerbMsgGet)
		add(list, root, "known", legacy, "OBJ_target", ordinal, register.VerbInfo, register.VerbMsgGet)
	}
}
func languageRows(list *register.List) {
	root := Libraries + "language"
	for _, row := range []struct {
		function string
		count    int
	}{
		{"defined", 1}, {"variadic", 1}, {"generic", 1}, {"recursive", 1}, {"returned", 1}, {"deferredSaved", 2},
		{"recoverDirect", 1}, {"goexit", 2}, {"launchChild", 1}, {"goOperands", 1}, {"resultTarget.record", 1}, {"variadicStore", 1}, {"panickingSaved", 1},
		{"storeReadingInitializer", 1},
		{"EvidenceLaunchSiblings", 2},
		{"reservedName", 1}, {"methodExpressions", 1},
		{"shelf", 1}, {"wanted", 1},
		{"recursiveDeferred", 1},
	} {
		for ordinal := range row.count {
			add(list, root, row.function, streamInfo, "S", ordinal, register.VerbInfo)
		}
	}
	for _, row := range []struct {
		function, call, store string
		ordinal               int
	}{
		{"operands", "(*github.com/nats-io/nats.go.Conn).PublishMsg", "S", 0},
		{"operands", root + ".publicationArgument", "S", 0},
		{"messageLaterOperand", "(*github.com/nats-io/nats.go.Conn).RequestMsg", "S", 0},
		{"messageLaterOperand", "(*github.com/nats-io/nats.go.Conn).RequestMsg", "T", 0},
		{"publicationResults", "(*github.com/nats-io/nats.go.Conn).Publish", "S", 0},
		{"publicationResults", "(*github.com/nats-io/nats.go.Conn).Publish", "S", 1},
		{"publicationPromoted", "(*github.com/nats-io/nats.go.Conn).PublishMsg", "S", 0},
		{"publicationPromoted", "publish", "S", 0},
		{"genericPartial", Libraries + "generichelper.LookupAs", "S", 0},
		{"genericHidden", Libraries + "generichelper.LookupHidden", "S", 0},
		{"launchedHidden", Libraries + "generichelper.LookupHidden", "S", 0},
		{"launchedMethod", "(" + Libraries + "generichelper.Reader).Lookup", "S", 0},
		{"promotedSaved", "saved", "S", 0},
		{"promotedMutated", "(*github.com/nats-io/nats.go.Conn).RequestMsg", "S", 0},
		{"promotedAnonymous", "(*github.com/nats-io/nats.go.Conn).PublishMsg", "S", 0},
		{"promotedDeferred", "(*github.com/nats-io/nats.go.Conn).PublishMsg", "S", 0},
		{"dispatchedHolder", "(" + root + ".publisher).PublishMsg", "S", 0},
		{"dispatchedAnonymous", "(" + root + ".publisher).PublishMsg", "S", 0},
		{"dispatchedLocal", "(" + root + ".publisher).PublishMsg", "S", 0},
		{"dispatchedLocal", "(" + root + ".publisher).PublishMsg", "S", 1},
		{"dispatchedGenericHolder", "(" + root + ".publisher).PublishMsg", "S", 0},
		{"dispatchedGenericHolder", "(" + root + ".publisher).PublishMsg", "S", 1},
		{"dispatchedSaved", "saved", "S", 0},
		{"dispatchedBoxed", "(" + root + ".publisher).PublishMsg", "S", 0},
		{"EvidenceInterfaceRequests", "(" + root + ".evidenceRequester).RequestWithContext", "S", 0},
		{"EvidenceAmbiguousRaw", "(*github.com/nats-io/nats.go.Conn).RequestWithContext", "S", 0},
		{"EvidenceAmbiguousRaw", "(*github.com/nats-io/nats.go.Conn).RequestWithContext", "S", 1},
		{"deferredPublisher", "publish", "S", 0},
		{"deferredPublisher", "(" + root + ".publisher).PublishMsg", "S", 0},
		{"launchedGenericMethod", "(" + Libraries + "generichelper.Reader).Lookup", "S", 0},
		{"createdName", root + ".createdNameTarget", "S", 0},
		{"genericExplicit", Libraries + "generichelper.LookupHidden", "S", 0},
		{"genericExplicit", Libraries + "generichelper.LookupAs", "S", 0},
		{"methodExpressions", "(" + Libraries + "generichelper.Reader).Lookup", "S", 0},
		{"methodExpressions", "(github.com/nats-io/nats.go.KeyValueManager).KeyValue", "KV_missing", 0},
		{"reflectedMethodParameter", "(" + root + ".publisher).PublishMsg", "S", 0},
		{"genericRecovery", root + ".recoverGeneric", "S", 0},
	} {
		add(list, root, row.function, row.call, row.store, row.ordinal, register.VerbInfo)
	}
	add(list, root, "EvidenceInterfaceRequests", "("+root+".evidenceRequester).RequestWithContext", "S", 1, register.VerbMsgGet)
	add(list, Libraries+"shadowed", "Deferred", streamInfo, "S", 0, register.VerbInfo)
}
