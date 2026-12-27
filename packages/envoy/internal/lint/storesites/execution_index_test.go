//go:build storeaudit

package storesites

import (
	"slices"
	"testing"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticIndexKeepsExecutionAlternatives(t *testing.T) {
	const library = "executionflow"
	requireExecutedCases(t, loadGeneratedFixture(t, "runner"), library, []executedCase{
		{"capture reads reassigned cell", "capturedLater", nil, executed(library, "capturedLater", 1)},
		{"immediate closure writes cell", "immediateWrites", nil, executed(library, "immediateWrites", 1)},
		{"aliased closure writes cell", "aliasedWrites", nil, executed(library, "aliasedWrites", 1)},
		{"unchanged capture", "capturedOnce", nil, executed(library, "capturedOnce", 0)},
		{"capture is not copied value and the copy keeps the old one", "copiedCapture", nil, executed(library, "copiedCapture", 1, 0)},
		{"named callable alias", "namedAlias", nil, executed(library, "namedAlias", 0)},
		{"common constrained callable", "constrained", nil, executed(library, "constrained", 0)},
		{"literal callable alias", "literalAlias", nil, executed(library, "literalAlias", 0)},
		{"known true replaces incoming", "fallbackTrue", nil, executed(library, "withFallback", 0)},
		{"known false invokes incoming", "fallbackFalse", nil, executed(library, "fallbackFalse", 0)},
		{"chosen replacement of incoming", "fallbackUnknown", []string{"true"}, executed(library, "withFallback", 0)},
		{"chosen invocation of incoming", "fallbackUnknown", []string{"false"}, executed(library, "fallbackUnknown", 0)},
		{"forwarded true replaces incoming", "forwardTrue", nil, executed(library, "withFallback", 0)},
		{"forwarded false invokes incoming", "forwardFalse", nil, executed(library, "forwardFalse", 0)},
		{"forwarded ignored argument", "forwardIgnored", nil, executed(library, "ignore", 0)},
		{"cross package alias invokes", "crossInvoked", nil, executed(library, "crossInvoked", 0)},
		{"cross package replacement", "crossReplaced", nil, executed("callableflow", "Replace", 0)},
		{"cross package forwarding", "crossForwarded", nil, executed(library, "crossForwarded", 0)},
		{"conditional effect known true", "maybeWritesTrue", nil, executed(library, "maybeWritesTrue", 1)},
		{"conditional effect known false", "maybeWritesFalse", nil, executed(library, "maybeWritesFalse", 0)},
		{"conditional effect chosen", "maybeWritesUnknown", []string{"true"}, executed(library, "maybeWritesUnknown", 1)},
		{"conditional effect not chosen", "maybeWritesUnknown", []string{"false"}, executed(library, "maybeWritesUnknown", 0)},
		{"ordered effects last write wins", "orderedWrites", nil, executed(library, "orderedWrites", 2)},
		{"ordered conditional effect known true", "orderedMaybeTrue", nil, executed(library, "orderedMaybeTrue", 2)},
		{"ordered conditional effect known false", "orderedMaybeFalse", nil, executed(library, "orderedMaybeFalse", 1)},
		{"ordered conditional effect chosen", "orderedMaybeUnknown", []string{"true"}, executed(library, "orderedMaybeUnknown", 2)},
		{"ordered conditional effect not chosen", "orderedMaybeUnknown", []string{"false"}, executed(library, "orderedMaybeUnknown", 1)},
	})
}

func TestSemanticIndexKeepsImportedReturnedOrigins(t *testing.T) {
	requireExecutedCases(t, loadGeneratedFixture(t, "runner"), "returnedorigins", []executedCase{
		{"imported returned native", "returned", nil, executed("returnedcallables", "Give", 0)},
		{"caller created callback", "inward", nil, executed("returnedorigins", "inward", 0)},
		{"imported unexported generic literal", "wrapped", nil, executed("returnedcallables", "GiveWrapped", 0)},
	})
}

func TestSemanticIndexComposesBothRootImplementations(t *testing.T) {
	const shared = fixtureLibraries + "rootcomposition"
	key := register.SiteKey{Package: shared, Function: "Invoke", Call: "(" + shared + ".Lookup).StreamInfo", Store: "S"}
	first, second := loadGeneratedFixture(t, "rootcompositiona"), loadGeneratedFixture(t, "rootcompositionb")
	for _, row := range []struct {
		name       string
		ran, other *generatedFixture
	}{{"first root", first, second}, {"second root", second, first}} {
		t.Run(row.name, func(t *testing.T) {
			run := row.ran.Run(t, "Run")
			requireExecutedRequests(t, row.ran, run, []register.SiteKey{key})
			if output := outputOf(t, run); !slices.Equal(output.Sent, []string{streamInfoOfS}) || !slices.Equal(output.Answered, output.Sent) {
				t.Fatalf("the root sent %v and had %v answered, want one request on %s", output.Sent, output.Answered, streamInfoOfS)
			}
			record := run.Records[0]
			requireRefusal(t, row.other, record)
			requireRefusal(t, row.other, rebound(record, row.other.Root, row.other.Map.Prelink))
			requireRefusal(t, row.ran, rebound(record, row.ran.Root, "another build"))
			if reached, _, err := row.ran.Consumer.Attribute(row.other.Root, run.Records); err == nil || len(reached) != 0 {
				t.Fatalf("the map of %s attributed a run of %s: %v, error %v", row.ran.Root, row.other.Root, reached, err)
			}
		})
	}
}
