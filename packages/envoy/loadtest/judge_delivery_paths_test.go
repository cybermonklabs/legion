package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// liveP99ID is the judge's live delivery line of path.
func liveP99ID(path events.DeliveryPath) string { return fmt.Sprintf(measureLiveP99Format, path) }

// serverDeliveryPaths are the constants of type DeliveryPath the server's events package declares,
// by name, read from its source: each is a path its live delivery series can be observed on.
func serverDeliveryPaths(t *testing.T) map[string]events.DeliveryPath {
	t.Helper()
	dir := filepath.Join("..", "internal", "dispatch", "events")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]events.DeliveryPath{}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				if typ, ok := value.Type.(*ast.Ident); !ok || typ.Name != "DeliveryPath" {
					continue
				}
				for i, name := range value.Names {
					lit, ok := value.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("events.%s is a DeliveryPath whose value is no string literal, which this test cannot read", name.Name)
					}
					path, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					out[name.Name] = events.DeliveryPath(path)
				}
			}
		}
	}
	return out
}

// TestTheJudgeJudgesEveryLiveDeliveryPathOfTheServer: every path the server's events package
// declares is in events.DeliveryPaths, the list its live delivery series is made from, and the
// judge holds each path of that list to its own gated p99 line over that path's series alone: slow
// deliveries on one path fail its line and no other's. A path the server declares and the list
// leaves out fails by name, as does a listed path the judge gives no line.
func TestTheJudgeJudgesEveryLiveDeliveryPathOfTheServer(t *testing.T) {
	declared := serverDeliveryPaths(t)
	if len(declared) == 0 {
		t.Fatal("the events package declares no DeliveryPath")
	}
	for _, name := range sortedKeys(declared) {
		if !slices.Contains(events.DeliveryPaths, declared[name]) {
			t.Errorf("events.%s (%q) is a delivery path the server declares that events.DeliveryPaths does not list, so the judge does not judge it", name, declared[name])
		}
	}
	for _, slow := range events.DeliveryPaths {
		delta := map[string]float64{}
		for _, path := range events.DeliveryPaths {
			latency := 0.1
			if path == slow {
				latency = 5
			}
			histObs(delta, liveDeliveryMetric, map[string]string{"path": string(path)}, slices.Repeat([]float64{latency}, 100)...)
		}
		measures := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}})
		for _, path := range events.DeliveryPaths {
			id := fmt.Sprintf(measureLiveP99Format, path)
			i := slices.IndexFunc(measures, func(m measure) bool { return m.ID == id })
			if i < 0 {
				t.Errorf("the judge gives the delivery path %q no line %s", path, id)
				continue
			}
			want := measurePass
			if path == slow {
				want = measureFail
			}
			if m := measures[i]; !m.Gated || m.State != want {
				t.Errorf("with the %q deliveries slow, %s is %s (gated %t), want a gated %s", slow, id, m.State, m.Gated, want)
			}
		}
	}
}
