package specgraph

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ModelManifestPath is the path of the models manifest relative to the repository root.
const ModelManifestPath = "tests/models/manifest.json"

// manifestFromSpec is the path of the models manifest from the spec directory of a repository's
// standard layout, <root>/.dispatch/spec: the file that each problem of Options.ModelManifest
// names, so a line that joins it to the spec directory names <root>/tests/models/manifest.json.
const manifestFromSpec = "../../" + ModelManifestPath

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
		return 0, runnerSelectorError(t.Runner)
	}
	return code.Find(t)
}

// ModelCode reads the manifest at Dir, the repository root at one commit. It keeps the first
// answer for later lookups at the same commit, Find's and Validate's (Options.ModelManifest).
// Like GoCode, it is not safe for concurrent use.
type ModelCode struct {
	Dir     string
	models  []manifestModel
	readErr error
}

type manifestModel struct {
	ID         string             `json:"id"`
	Properties []manifestProperty `json:"properties"`
}

// manifestProperty is one property of a model of the manifest: its name, and line, the line of
// the manifest that holds the name, which readModelManifest sets after json.Unmarshal (0 where it
// finds none).
type manifestProperty struct {
	Name string `json:"name"`
	line int
}

// Find returns 1 for a property the manifest names, 0 if it does not name it, and an error if
// the selector or the manifest cannot be read.
func (m *ModelCode) Find(t Test) (int, error) {
	if t.Runner != "models" {
		return 0, runnerSelectorError(t.Runner)
	}
	model, property, err := ParseModelSelector(t.Selector)
	if err != nil {
		return 0, err
	}
	models, err := m.manifest()
	if err != nil {
		return 0, err
	}
	for i := range models {
		row := &models[i]
		if row.ID != model {
			continue
		}
		for _, p := range row.Properties {
			if p.Name == property {
				return 1, nil
			}
		}
	}
	return 0, nil
}

// manifest is the models that the manifest lists, from its one read, or the error of that read,
// which wraps fs.ErrNotExist where Dir holds no manifest.
func (m *ModelCode) manifest() ([]manifestModel, error) {
	if m.models == nil && m.readErr == nil {
		m.models, m.readErr = readModelManifest(m.Dir)
	}
	return m.models, m.readErr
}

func readModelManifest(dir string) ([]manifestModel, error) {
	path := filepath.Join(dir, ModelManifestPath)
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
	setPropertyLines(data, manifest.Models)
	return manifest.Models, nil
}

// setPropertyLines sets the line of each property of models, which json.Unmarshal read from data:
// the line of the value of its member "name", a string inside the manifest, its models, a model,
// its properties and the property, five levels down. It reads data as Unmarshal reads it: a member
// name in other letters counts, and of a member given two times the last counts. A property whose
// name it does not find keeps line 0, and the walk stops at the first token it cannot read.
func setPropertyLines(data []byte, models []manifestModel) {
	dec := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	line, counted := 1, 0
	for {
		token, err := dec.ReadToken()
		if err != nil {
			return
		}
		if token.Kind() != '"' || dec.StackDepth() != 5 {
			continue
		}
		if kind, n := dec.StackIndex(5); kind != '{' || n%2 == 1 {
			continue // a member's name, or an element of a list
		}
		var place [5]string
		i := 0
		for part := range dec.StackPointer().Tokens() {
			if i == len(place) {
				break
			}
			place[i] = part
			i++
		}
		model, modelErr := strconv.Atoi(place[1])
		property, propertyErr := strconv.Atoi(place[3])
		if modelErr != nil || propertyErr != nil || !strings.EqualFold(place[0], "models") ||
			!strings.EqualFold(place[2], "properties") || !strings.EqualFold(place[4], "name") ||
			model < 0 || model >= len(models) || property < 0 || property >= len(models[model].Properties) {
			continue
		}
		// A JSON string holds no line break, so the line where the value ends is its line.
		end := int(dec.InputOffset())
		line += bytes.Count(data[counted:end], []byte("\n"))
		counted = end
		models[model].Properties[property].line = line
	}
}
