package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// BazelFaults is what a model's Bazel test macro writes of its targets: the legs it makes a test
// for, and the fault name of each Lean and each Go fault target, by kind.
type BazelFaults struct {
	Model      string   `json:"model"`
	Legs       []string `json:"legs"`
	LeanFaults []string `json:"lean_faults"`
	GoFaults   []string `json:"go_faults"`
}

// CheckBazelFaults refuses a model whose Bazel targets, as each file lists them, are not exactly
// the legs and the faults the manifest gives it. With every, a Lean model whose ci depth declares
// legs must have exactly one file: a model BUILD declares nothing for passes without it.
func (m Manifest) CheckBazelFaults(paths []string, every bool) error {
	models := m.Models()
	seen := map[string]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		var listed BazelFaults
		if err := decoder.Decode(&listed); err != nil {
			return &Error{fmt.Sprintf("manifest: %s: %v", path, err)}
		}
		i := slices.IndexFunc(models, func(model Model) bool { return model.ID == listed.Model })
		if i < 0 {
			return &Error{fmt.Sprintf("manifest: %s lists the Bazel targets of %q, a model the manifest does not hold", path, listed.Model)}
		}
		if before, ok := seen[listed.Model]; ok {
			return &Error{fmt.Sprintf("manifest: %s and %s both list the Bazel targets of %q; give each model one list", before, path, listed.Model)}
		}
		seen[listed.Model] = path
		model := models[i]
		if err := differ(listed.Model, i, "legs", legNames(model), listed.Legs); err != nil {
			return err
		}
		lean, goFaults := faultNames(model)
		if len(lean)+len(goFaults) != len(model.Faults) {
			return &Error{fmt.Sprintf("manifest: models[%d] (%s): a planted fault violates a property that neither a theorem nor a Go test holds, so no Bazel target can build it", i, listed.Model)}
		}
		if err := differ(listed.Model, i, "Lean faults", lean, listed.LeanFaults); err != nil {
			return err
		}
		if err := differ(listed.Model, i, "Go faults", goFaults, listed.GoFaults); err != nil {
			return err
		}
	}
	if !every {
		return nil
	}
	for i, model := range models {
		if model.Kind != "lean" || len(legNames(model)) == 0 || seen[model.ID] != "" {
			continue
		}
		return &Error{fmt.Sprintf("manifest: models[%d] (%s) divides its ci depth into legs, and no Bazel list names it; give its BUILD a lean_model_tests whose list the validation reads", i, model.ID)}
	}
	return nil
}

func differ(id string, i int, what string, want, got []string) error {
	want, got = slices.Sorted(slices.Values(want)), slices.Sorted(slices.Values(got))
	if slices.Equal(want, got) {
		return nil
	}
	return &Error{fmt.Sprintf("manifest: models[%d] (%s): its Bazel %s are [%s] and the manifest's are [%s]; give each one target and no other",
		i, id, what, strings.Join(got, ", "), strings.Join(want, ", "))}
}

func legNames(model Model) []string {
	var names []string
	for _, leg := range model.Depths["ci"].Legs {
		names = append(names, leg.Name)
	}
	return names
}

func faultNames(model Model) (lean, goTests []string) {
	for _, fault := range model.Faults {
		i := slices.IndexFunc(model.Properties, func(p Property) bool { return p.Name == fault.Violates })
		switch {
		case i >= 0 && model.Properties[i].Theorem != "":
			lean = append(lean, fault.Name)
		case i >= 0 && model.Properties[i].GoTest != "":
			goTests = append(goTests, fault.Name)
		}
	}
	return lean, goTests
}
