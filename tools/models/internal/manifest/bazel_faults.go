package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// BazelFaults is what a model's Bazel test macro writes of its planted faults: the fault name of
// each Go and Lean fault target it declares.
type BazelFaults struct {
	Model  string   `json:"model"`
	Faults []string `json:"faults"`
}

// CheckBazelFaults refuses a model whose Bazel fault targets, as each file lists them, are not
// exactly the faults the manifest gives it.
func (m Manifest) CheckBazelFaults(paths []string) error {
	models := m.Models()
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
			return &Error{fmt.Sprintf("manifest: %s lists the Bazel fault targets of %q, a model the manifest does not hold", path, listed.Model)}
		}
		var want []string
		for _, f := range models[i].Faults {
			want = append(want, f.Name)
		}
		got := slices.Clone(listed.Faults)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			return &Error{fmt.Sprintf("manifest: models[%d] (%s).faults: its Bazel fault targets are [%s] and the manifest's faults are [%s]; give each manifest fault one target and no other",
				i, listed.Model, strings.Join(got, ", "), strings.Join(want, ", "))}
		}
	}
	return nil
}
