package manifest

import (
	"slices"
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

func TestValidationInputsCoverTheFaultModule(t *testing.T) {
	f := newFixture(t)
	dir := "packages/example/model"
	f.model["dir"] = dir
	f.write(dir+"/README.md", "")
	f.write(dir+"/fixture.qnt", fixtureSource)
	f.addFaultModule(faultModuleSource)
	f.save()
	var checked []string
	if _, err := load(t.Context(), f.root, func(path string) { checked = append(checked, path) }); err != nil {
		t.Fatal(err)
	}
	module := dir + "/faults_ci.qnt"
	if !slices.Contains(checked, module) {
		t.Fatalf("validation did not read %s: %v", module, checked)
	}
	if inputs := validationInputs(t, f.root); !slices.Contains(inputs, dir) {
		t.Fatalf("no input covers %s: %v", module, inputs)
	}
}
