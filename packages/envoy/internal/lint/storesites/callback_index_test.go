package storesites

import (
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticIndexRequiresReachingInvocation(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/callbackflow"
	var list register.List
	for _, row := range []struct {
		function string
		count    int
	}{
		{"unused", 1}, {"ignoredAlias", 1}, {"invoked", 1}, {"reassigned", 2},
		{"captured", 2}, {"branches", 2}, {"alternatives", 2}, {"ignore", 1},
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
	native := storeaudit.Frame{Function: "github.com/nats-io/nats%2ego.(*js).StreamInfo", File: "jsm.go", Line: 1}
	for _, row := range []struct {
		name, function string
		frames         []storeaudit.Frame
		want           []int
		ambiguous      bool
	}{
		{"unused direct argument", "unused", []storeaudit.Frame{native, frame("ignore", 54), frame("unused", 8)}, nil, false},
		{"unused alias argument", "ignoredAlias", []storeaudit.Frame{native, frame("ignore", 54), frame("ignoredAlias", 13)}, nil, false},
		{"invoked callback", "invoked", []storeaudit.Frame{native, frame("invoke", 58), frame("invoked", 17)}, []int{0}, false},
		{"first reaching assignment", "reassigned", []storeaudit.Frame{native, frame("reassigned", 22)}, []int{0}, false},
		{"second reaching assignment", "reassigned", []storeaudit.Frame{native, frame("reassigned", 24)}, []int{1}, false},
		{"copied value retains first binding", "captured", []storeaudit.Frame{native, frame("captured", 31)}, []int{0}, false},
		{"overwritten original has second binding", "captured", []storeaudit.Frame{native, frame("captured", 32)}, []int{1}, false},
		{"branch-local replacement", "branches", []storeaudit.Frame{native, frame("branches", 39)}, []int{1}, false},
		{"return excludes replacement", "branches", []storeaudit.Frame{native, frame("branches", 42)}, []int{0}, false},
		{"unresolved reaching alternatives refuse", "alternatives", []storeaudit.Frame{native, frame("alternatives", 50)}, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			reached, _, err := consumer.Attribute(root, []storeaudit.Record{{Store: "S", Verb: register.VerbInfo, Frames: row.frames}})
			if row.ambiguous {
				if err == nil || len(reached) != 0 {
					t.Fatalf("ambiguous invocation reached %v, error %v", reached, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range list.Sites {
				if key.Function == row.function && reached[key.SiteKey] != slices.Contains(row.want, key.Ordinal) {
					t.Errorf("reached[%s] = %t, want ordinals %v", key.SiteKey, reached[key.SiteKey], row.want)
				}
			}
		})
	}
	for _, function := range []string{"reassigned", "captured"} {
		line := 22
		if function == "captured" {
			line = 31
		}
		reached, _, err := consumer.Attribute(root, []storeaudit.Record{{Store: "S", Verb: register.VerbInfo, Frames: []storeaudit.Frame{native, frame(function, line)}}})
		if err != nil {
			t.Fatal(err)
		}
		first := register.SiteKey{Package: root, Function: function, Call: streamInfo, Store: "S"}
		second := first
		second.Ordinal = 1
		if !reached[first] || reached[second] {
			t.Errorf("%s omitted second invocation reached %v", function, reached)
		}
	}
}
