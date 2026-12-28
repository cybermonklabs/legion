package app_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc/humadoctest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestZZEachDeclaredOperation holds every operation that this test binary has declared to the
// repaired comparison. No commit that lands holds it.
func TestZZEachDeclaredOperation(t *testing.T) {
	_ = scratchModule()
	_ = refusingModule(nil)
	seen := map[string]bool{}
	types, faulty := 0, 0
	for _, facts := range routing.Declared {
		for _, value := range humadoctest.JSONValues(facts) {
			if value == nil {
				continue
			}
			of := reflect.TypeOf(value).String()
			if seen[of] {
				continue
			}
			seen[of] = true
			types++
			single := facts
			single.Body, single.Answers = routing.RequestBody{}, routing.AnswerSet{Response: value}
			for _, version := range []int{1, 2} {
				if _, served := single.Registration(version); !served {
					continue
				}
				registry := routing.NewRegistry(nil)
				registry.Schema(reflect.TypeOf(value), true, "")
				routing.FinishSchemas(registry, version, routing.SchemaSets{})
				schemas := map[string]json.RawMessage{}
				for name, schema := range registry.Map() {
					schemas[name], _ = json.Marshal(schema)
				}
				faults, left := humadoctest.MemberFaults(version, []routing.OperationFacts{single}, schemas, nil)
				for _, fault := range faults {
					faulty++
					fmt.Printf("K-FAULT app v%d %s\n", version, fault)
				}
				for _, each := range left {
					fmt.Printf("K-LEFT app v%d %s\n", version, each)
				}
			}
		}
	}
	fmt.Printf("K-TOTAL app %d operations, %d JSON types, %d faults\n", len(routing.Declared), types, faulty)
}
