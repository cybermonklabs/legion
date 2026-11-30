package specgraph

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const modelManifestPath = "tests/models/manifest.json"

var (
	modelID      = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	propertyName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ParseModelSelector reads a model id and a property name separated by one ASCII space.
func ParseModelSelector(selector string) (model, property string, err error) {
	model, property, ok := strings.Cut(selector, " ")
	if !ok || !modelID.MatchString(model) || !propertyName.MatchString(property) {
		return "", "", fmt.Errorf("%w: %q", ErrSelector, Cut(selector))
	}
	return model, property, nil
}

// RunnerCode delegates each selector to the CodeTests for its runner.
type RunnerCode map[string]CodeTests

func (r RunnerCode) Find(t Test) (int, error) {
	code := r[t.Runner]
	if code == nil {
		return 0, fmt.Errorf("%w: runner %q", ErrSelector, Cut(t.Runner))
	}
	return code.Find(t)
}

// ModelCode reads the manifest at Dir, the repository root at one commit. It keeps the first
// answer for later lookups at the same commit. Like GoCode, it is not safe for concurrent use.
type ModelCode struct {
	Dir     string
	models  []manifestModel
	readErr error
}

type manifestModel struct {
	ID         string   `json:"id"`
	Dir        string   `json:"dir"`
	Code       []string `json:"code"`
	Properties []struct {
		Name string `json:"name"`
	} `json:"properties"`
	Faults []struct {
		Patch string `json:"patch"`
	} `json:"faults"`
	Inputs []struct {
		Path string `json:"path"`
	} `json:"inputs"`
	GoTests []struct {
		Module  string `json:"module"`
		Package string `json:"package"`
	} `json:"go_tests"`
}

// Find returns 1 for a property the manifest names, 0 if it does not name it, and an error if
// the selector or the manifest cannot be read.
func (m *ModelCode) Find(t Test) (int, error) {
	model, err := m.find(t)
	if model != nil {
		return 1, nil
	}
	return 0, err
}

func (m *ModelCode) find(t Test) (*manifestModel, error) {
	if t.Runner != "models" {
		return nil, fmt.Errorf("%w: runner %q", ErrSelector, Cut(t.Runner))
	}
	model, property, err := ParseModelSelector(t.Selector)
	if err != nil {
		return nil, err
	}
	if m.models == nil && m.readErr == nil {
		m.models, m.readErr = readModelManifest(m.Dir)
	}
	if m.readErr != nil {
		return nil, m.readErr
	}
	for i := range m.models {
		row := &m.models[i]
		if row.ID != model {
			continue
		}
		for _, p := range row.Properties {
			if p.Name == property {
				return row, nil
			}
		}
	}
	return nil, nil
}

func readModelManifest(dir string) ([]manifestModel, error) {
	path := filepath.Join(dir, modelManifestPath)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("specgraph: %w", err)
	}
	var manifest struct {
		Models []manifestModel `json:"models"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("specgraph: cannot read %s: %w", path, err)
	}
	if manifest.Models == nil {
		return nil, fmt.Errorf("specgraph: %s has no models array", path)
	}
	return manifest.Models, nil
}
