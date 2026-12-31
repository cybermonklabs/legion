package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/gosource"
)

func liveP99ID(path events.DeliveryPath) string { return fmt.Sprintf(measureLiveP99Format, path) }

func serverDeliveryPaths(t *testing.T) map[string]events.DeliveryPath {
	t.Helper()
	dir := filepath.Join("..", "internal", "dispatch", "events")
	files, err := gosource.ParseDir(token.NewFileSet(), dir, gosource.AllNonTest)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]events.DeliveryPath{}
	for _, file := range files {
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
// judge holds each path of that list to its own reported p99 line over that path's series alone:
// slow deliveries on one path fail its line and no other's. A path the server declares and the
// list leaves out fails by name, as does a listed path the judge gives no line.
func TestTheJudgeJudgesEveryLiveDeliveryPathOfTheServer(t *testing.T) {
	t.Parallel()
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
			if m := measures[i]; m.Gated || m.State != want {
				t.Errorf("with the %q deliveries slow, %s is %s (gated %t), want a reported %s", slow, id, m.State, m.Gated, want)
			}
		}
	}
}

// TestTheJudgeTimesLiveDeliveriesABuildDoesNotExport: with no live delivery series in the window's
// scrapes, each path is judged on what the run itself timed, by its p99 and with the counts it was
// decided on, and its line says so; an event still unpublished at the run's end is over the limit.
// Where the scrapes hold the series, it decides and the run's own times do not.
func TestTheJudgeTimesLiveDeliveriesABuildDoesNotExport(t *testing.T) {
	t.Parallel()
	own := &liveDeliveries{
		Socket: &deliveryTimes{Count: 1000, WithinLimit: 995, P99S: new(0.6)},
		Bus:    &deliveryTimes{Count: 1000, WithinLimit: 980, Unpublished: 20},
	}
	ms := runJudgeMeasures(judgeInput{LiveDeliveries: own})
	if m := measureByID(t, ms, liveP99ID(events.DeliveredSocket)); m.State != measurePass || m.Gated || m.Value == nil || *m.Value != 0.6 ||
		m.Basis == nil || *m.Basis != (measureBasis{AtOrBelow: 995, Total: 1000}) || !strings.Contains(m.Reason, liveDeliveryMetric) {
		t.Errorf("the driver's own sockets give %+v, want a reported pass at 0.6 s on 995 of 1,000 that names the missing series", m)
	}
	if m := measureByID(t, ms, liveP99ID(events.DeliveredBus)); m.State != measureFail || m.Value != nil || !strings.Contains(m.Reason, "20 of them were not published") {
		t.Errorf("the events' rows give %+v, want a fail that names the 20 unpublished", m)
	}
	for name, given := range map[string]*liveDeliveries{"no own times": nil, "a failed read": {Bus: &deliveryTimes{Unmeasured: "the read failed"}}} {
		if m := measureByID(t, runJudgeMeasures(judgeInput{LiveDeliveries: given}), liveP99ID(events.DeliveredBus)); m.State != measureUnmeasured || m.Gated || m.Reason == "" {
			t.Errorf("with %s the bus path is %+v, want it reported unmeasured with a reason", name, m)
		}
	}
	delta := map[string]float64{}
	histObs(delta, liveDeliveryMetric, map[string]string{"path": string(events.DeliveredSocket)}, slices.Repeat([]float64{5}, 100)...)
	exported := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, LiveDeliveries: own})
	if m := measureByID(t, exported, liveP99ID(events.DeliveredSocket)); m.State != measureFail || m.Basis == nil || m.Basis.Total != 100 {
		t.Errorf("a build that exports the series gives %+v, want its own 100 slow deliveries to fail", m)
	}
}
