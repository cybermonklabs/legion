package storesites

import (
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticIndexKeepsExecutionAlternatives(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/executionflow"
	const imported = "github.com/sjawhar/envoy/internal/callableflow"
	var list register.List
	for _, row := range []struct {
		function string
		count    int
	}{
		{"capturedLater", 2}, {"immediateWrites", 2}, {"aliasedWrites", 2},
		{"capturedOnce", 1}, {"copiedCapture", 2}, {"namedAlias", 1},
		{"constrained", 1}, {"literalAlias", 1}, {"fallbackTrue", 1},
		{"fallbackFalse", 1}, {"fallbackUnknown", 1}, {"forwardTrue", 1},
		{"forwardFalse", 1}, {"forwardIgnored", 1}, {"crossInvoked", 1},
		{"crossReplaced", 1}, {"crossForwarded", 1}, {"withFallback", 1}, {"ignore", 1},
		{"maybeWritesTrue", 2}, {"maybeWritesFalse", 2}, {"maybeWritesUnknown", 2},
		{"orderedWrites", 3}, {"orderedMaybeTrue", 3}, {"orderedMaybeFalse", 3},
		{"orderedMaybeUnknown", 3},
	} {
		for ordinal := range row.count {
			list.Sites = append(list.Sites, site(root, row.function, streamInfo, "S", ordinal, register.VerbInfo))
		}
	}
	list.Sites = append(list.Sites, site(imported, "Replace", streamInfo, "S", 0, register.VerbInfo))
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
	foreign := func(function string, line int) storeaudit.Frame {
		return storeaudit.Frame{Function: imported + "." + function, File: "calls.go", Line: line}
	}
	key := func(function string, ordinal int) register.SiteKey {
		return register.SiteKey{Package: root, Function: function, Call: streamInfo, Store: "S", Ordinal: ordinal}
	}
	foreignReplacement := register.SiteKey{Package: imported, Function: "Replace", Call: streamInfo, Store: "S"}
	for _, row := range []struct {
		name      string
		frames    []storeaudit.Frame
		want      []register.SiteKey
		ambiguous bool
	}{
		{"capture reads reassigned cell", []storeaudit.Frame{frame("capturedLater.func1", 14), frame("capturedLater", 16)}, []register.SiteKey{key("capturedLater", 1)}, false},
		{"immediate closure writes cell", []storeaudit.Frame{frame("immediateWrites", 22)}, []register.SiteKey{key("immediateWrites", 1)}, false},
		{"aliased closure writes cell", []storeaudit.Frame{frame("aliasedWrites", 30)}, []register.SiteKey{key("aliasedWrites", 1)}, false},
		{"unchanged capture", []storeaudit.Frame{frame("capturedOnce.func1", 35), frame("capturedOnce", 36)}, []register.SiteKey{key("capturedOnce", 0)}, false},
		{"capture is not copied value", []storeaudit.Frame{frame("copiedCapture.func1", 42), frame("copiedCapture", 44)}, []register.SiteKey{key("copiedCapture", 1)}, false},
		{"copy keeps old value", []storeaudit.Frame{frame("copiedCapture", 45)}, []register.SiteKey{key("copiedCapture", 0)}, false},
		{"named callable alias", []storeaudit.Frame{frame("invoke", 101), frame("namedAlias", 50)}, []register.SiteKey{key("namedAlias", 0)}, false},
		{"common constrained callable", []storeaudit.Frame{frame("invokeCommon[...]", 107), frame("constrained", 54)}, []register.SiteKey{key("constrained", 0)}, false},
		{"literal callable alias", []storeaudit.Frame{frame("literalAlias.func1", 58), frame("literalAlias", 60)}, []register.SiteKey{key("literalAlias", 0)}, false},
		{"known true replaces incoming", []storeaudit.Frame{frame("withFallback", 114), frame("fallbackTrue", 64)}, []register.SiteKey{key("withFallback", 0)}, false},
		{"known false invokes incoming", []storeaudit.Frame{frame("withFallback", 114), frame("fallbackFalse", 68)}, []register.SiteKey{key("fallbackFalse", 0)}, false},
		{"unknown indistinguishable target", []storeaudit.Frame{frame("withFallback", 114), frame("fallbackUnknown", 72)}, nil, true},
		{"forwarded true replaces incoming", []storeaudit.Frame{frame("withFallback", 114), frame("forward", 118), frame("forwardTrue", 76)}, []register.SiteKey{key("withFallback", 0)}, false},
		{"forwarded false invokes incoming", []storeaudit.Frame{frame("withFallback", 114), frame("forward", 118), frame("forwardFalse", 80)}, []register.SiteKey{key("forwardFalse", 0)}, false},
		{"forwarded ignored argument", []storeaudit.Frame{frame("ignore", 126), frame("forwardIgnore", 122), frame("forwardIgnored", 84)}, []register.SiteKey{key("ignore", 0)}, false},
		{"cross package alias invokes", []storeaudit.Frame{foreign("Invoke", 8), frame("crossInvoked", 89)}, []register.SiteKey{key("crossInvoked", 0)}, false},
		{"cross package replacement", []storeaudit.Frame{foreign("Replace", 15), frame("crossReplaced", 93)}, []register.SiteKey{foreignReplacement}, false},
		{"cross package forwarding", []storeaudit.Frame{foreign("Replace", 15), foreign("Forward", 19), frame("crossForwarded", 97)}, []register.SiteKey{key("crossForwarded", 0)}, false},
		{"conditional effect known true", []storeaudit.Frame{frame("maybeWritesTrue", 138)}, []register.SiteKey{key("maybeWritesTrue", 1)}, false},
		{"conditional effect known false", []storeaudit.Frame{frame("maybeWritesFalse", 144)}, []register.SiteKey{key("maybeWritesFalse", 0)}, false},
		{"conditional effect unknown", []storeaudit.Frame{frame("maybeWritesUnknown", 150)}, nil, true},
		{"ordered effects last write wins", []storeaudit.Frame{frame("orderedWrites", 161)}, []register.SiteKey{key("orderedWrites", 2)}, false},
		{"ordered conditional effect known true", []storeaudit.Frame{frame("orderedMaybeTrue", 174)}, []register.SiteKey{key("orderedMaybeTrue", 2)}, false},
		{"ordered conditional effect known false", []storeaudit.Frame{frame("orderedMaybeFalse", 180)}, []register.SiteKey{key("orderedMaybeFalse", 1)}, false},
		{"ordered conditional effect unknown", []storeaudit.Frame{frame("orderedMaybeUnknown", 186)}, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			native := storeaudit.Frame{Function: "github.com/nats-io/nats%2ego.(*js).StreamInfo", File: "jsm.go", Line: 1}
			frames := append([]storeaudit.Frame{native}, row.frames...)
			reached, unlisted, err := consumer.Attribute(root, []storeaudit.Record{{Store: "S", Verb: register.VerbInfo, Frames: frames}})
			if row.ambiguous {
				if err == nil || len(reached) != 0 {
					t.Fatalf("indistinguishable execution reached %v, error %v", reached, err)
				}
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

func TestSemanticIndexKeepsImportedReturnedOrigins(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/returnedcallables"
	const imported = "github.com/sjawhar/envoy/internal/returnedcallables"
	list := register.List{Sites: []register.Site{
		site(imported, "Give", streamInfo, "S", 0, register.VerbInfo),
		site(imported, "GiveWrapped", streamInfo, "S", 0, register.VerbInfo),
		site(root, "inward", streamInfo, "S", 0, register.VerbInfo),
	}}
	results := analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("index analysis results: %v", results)
	}
	index := results[0].Result.(*register.Index)
	consumer, err := storeaudit.NewAttributor(index)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		frames []storeaudit.Frame
		want   register.SiteKey
	}{
		{
			name: "imported returned native",
			frames: []storeaudit.Frame{
				{Function: root + ".returned", File: "main.go", Line: 10},
			},
			want: register.SiteKey{Package: imported, Function: "Give", Call: streamInfo, Store: "S"},
		},
		{
			name: "caller created callback",
			frames: []storeaudit.Frame{
				{Function: imported + ".Invoke", File: "calls.go", Line: 12},
				{Function: root + ".inward", File: "main.go", Line: 14},
			},
			want: register.SiteKey{Package: root, Function: "inward", Call: streamInfo, Store: "S"},
		},
		{
			name: "imported unexported generic literal",
			frames: []storeaudit.Frame{
				{Function: imported + ".wrap[...].func1", File: "calls.go", Line: 21},
				{Function: root + ".wrapped", File: "main.go", Line: 19},
			},
			want: register.SiteKey{Package: imported, Function: "GiveWrapped", Call: streamInfo, Store: "S"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			native := storeaudit.Frame{Function: "github.com/nats-io/nats%2ego.(*js).StreamInfo", File: "jsm.go", Line: 1}
			frames := append([]storeaudit.Frame{native}, row.frames...)
			reached, unlisted, err := consumer.Attribute(root, []storeaudit.Record{{Store: "S", Verb: register.VerbInfo, Frames: frames}})
			if err != nil || len(unlisted) != 0 || len(reached) != 1 || !reached[row.want] {
				t.Fatalf("reached %v, unlisted %v, error %v; want only %v", reached, unlisted, err, row.want)
			}
		})
	}
}

func TestSemanticIndexComposesBothRootImplementations(t *testing.T) {
	const shared = "github.com/sjawhar/envoy/internal/rootcomposition"
	const first = "github.com/sjawhar/envoy/cmd/rootcompositiona"
	const second = "github.com/sjawhar/envoy/cmd/rootcompositionb"
	const call = "(" + shared + ".Lookup).StreamInfo"
	key := register.SiteKey{Package: shared, Function: "Invoke", Call: call, Store: "S"}
	list := register.List{
		Sites: []register.Site{{SiteKey: key, Verbs: []register.Verb{register.VerbInfo}}},
		Helpers: []register.Helper{{
			Call: call, Param: 0, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo},
		}},
	}
	results := analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), IndexAnalyzer(list, []string{first, second}), first, second)
	if len(results) != 2 {
		t.Fatalf("index analysis returned %d roots, want 2", len(results))
	}
	var parts []*register.Index
	for _, result := range results {
		if result.Result == nil {
			t.Fatal("index analysis returned no index")
		}
		parts = append(parts, result.Result.(*register.Index))
	}
	forward, err := ComposeIndexes(register.Selection{}, parts)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(parts)
	reversed, err := ComposeIndexes(register.Selection{}, parts)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []*register.Index{forward, reversed} {
		consumer, err := storeaudit.NewAttributor(index)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			name, root, implementation string
			credit                     bool
		}{
			{"first root", first, first, true},
			{"second root", second, second, true},
			{"second implementation under first edges", first, second, false},
			{"first implementation under second edges", second, first, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				frames := []storeaudit.Frame{
					{Function: "github.com/nats-io/nats%2ego.(*js).StreamInfo", File: "jsm.go", Line: 1},
					{Function: row.implementation + ".forwarder.StreamInfo", File: "main.go", Line: 11},
					{Function: shared + ".Invoke", File: "calls.go", Line: 10},
					{Function: row.root + ".Run", File: "main.go", Line: 15},
				}
				reached, unlisted, err := consumer.Attribute(row.root, []storeaudit.Record{{Store: "S", Verb: register.VerbInfo, Frames: frames}})
				if row.credit {
					if err != nil || len(unlisted) != 0 || len(reached) != 1 || !reached[key] {
						t.Fatalf("reached %v, unlisted %v, error %v; want only %v", reached, unlisted, err, key)
					}
				} else if len(reached) != 0 {
					t.Fatalf("cross-root witness reached %v; want no credit", reached)
				}
			})
		}
	}
}
