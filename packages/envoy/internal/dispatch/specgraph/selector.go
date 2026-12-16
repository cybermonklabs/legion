package specgraph

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// ErrSelector is the refusal of a selector that picks no one test or model property.
var ErrSelector = errors.New("specgraph: selector is not <import path> <TopLevelTestName> for runner go or <model id> <property> for runner models")

// topLevelTestName is the name of a top-level Go test: Test, then nothing or an identifier that
// does not start with a lower-case letter, as go test runs it. A subtest's "/" is not part of it.
var topLevelTestName = regexp.MustCompile(`^Test(?:[A-Z0-9_][A-Za-z0-9_]*)?$`)

// ParseSelector reads the selector of a go check: a Go import path and the name of one top-level
// test in it, separated by one space. The path holds no white space, no empty element, no "." or
// ".." element, and starts with neither "/" nor ".".
func ParseSelector(selector string) (importPath, name string, err error) {
	path, test, ok := strings.Cut(selector, " ")
	if !ok || !importPathForm(path) || !topLevelTestName.MatchString(test) {
		return "", "", fmt.Errorf("%w: %q", ErrSelector, Cut(selector))
	}
	return path, test, nil
}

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

// ModelSelectors finds a models test by the shape of its selector alone: no file of the repository
// lists the models and their properties, so a selector of the form <model id> <property> picks one
// test, and the report of the check's job shows whether that test ran (MatchTests).
type ModelSelectors struct{}

// Find returns 1 for a well-formed models selector, and an error for another runner or a selector
// of another form.
func (ModelSelectors) Find(t Test) (int, error) {
	if t.Runner != "models" {
		return 0, runnerSelectorError(t.Runner)
	}
	if _, _, err := ParseModelSelector(t.Selector); err != nil {
		return 0, err
	}
	return 1, nil
}

// ModelsPackagePrefix starts the package a models check's test is of in a job's report:
// models:<model id>, as MatchTests matches a models selector.
const ModelsPackagePrefix = "models:"

// MatchTests picks report entries with the exact package and test of a go selector or the
// exact model and property of a models selector. An unknown runner or invalid selector
// gives an error wrapping ErrSelector.
func MatchTests(t Test, ran []TestOutcome) ([]TestOutcome, error) {
	var path, name string
	var err error
	switch t.Runner {
	case "go":
		path, name, err = ParseSelector(t.Selector)
	case "models":
		path, name, err = ParseModelSelector(t.Selector)
		path = ModelsPackagePrefix + path
	default:
		return nil, runnerSelectorError(t.Runner)
	}
	if err != nil {
		return nil, err
	}
	var matched []TestOutcome
	for _, o := range ran {
		if o.Package == path && o.Test == name {
			matched = append(matched, o)
		}
	}
	return matched, nil
}

func runnerSelectorError(runner string) error {
	return fmt.Errorf("%w: runner %q", ErrSelector, Cut(runner))
}

func importPathForm(path string) bool {
	if path == "" || strings.ContainsFunc(path, unicode.IsSpace) {
		return false
	}
	for _, element := range strings.Split(path, "/") {
		if element == "" || element == "." || element == ".." {
			return false
		}
	}
	return !strings.HasPrefix(path, ".")
}
