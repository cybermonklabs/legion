package manifest

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

const faultModuleSource = "module faults_ci {\n  val caught_no_guard = true\n}\n"

// addFaultModule gives the fixture's ci depth a fault module in place of its exhaustive bounds.
func (f *fixture) addFaultModule(source string) fields {
	f.t.Helper()
	f.write(f.model["dir"].(string)+"/faults_ci.qnt", source)
	delete(f.depth("ci"), "exhaustive")
	module := fields{"main": "faults_ci.qnt", "module": "faults_ci"}
	f.depth("ci")["faults"] = module
	return module
}

func TestListingsShowTheFaultModule(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)["steps"] = 30
	m := f.load()
	text := depth(textSettings(t, m), "ci")["faults"]
	if want := map[string]any{"main": "faults_ci.qnt", "module": "faults_ci", "steps": float64(30), "samples": float64(1)}; !reflect.DeepEqual(text, want) {
		t.Errorf("list faults = %v, want %v with the simulate samples", text, want)
	}
	var out bytes.Buffer
	if err := m.List(&out, true); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Models []struct {
			Depths map[string]map[string]any
		}
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	raw := listed.Models[0].Depths["ci"]["faults"]
	if want := map[string]any{"main": "faults_ci.qnt", "module": "faults_ci", "steps": float64(30)}; !reflect.DeepEqual(raw, want) {
		t.Errorf("list --json faults = %v, want %v without defaults", raw, want)
	}
}
