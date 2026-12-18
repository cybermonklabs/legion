// Package cichecks holds the schema and validation rules for a repository's
// .dispatch/ci-checks.yaml file. That file names the repository's CI GitHub
// App, any check-run names produced by another App, the mapping from old
// check-run names to the check runs that prove them now, and the workflow file
// whose run proves a check-run name. The package is pure Go with no database
// and no GitHub client code.
package cichecks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

// FileName is the file name inside .dispatch/ and Path is its repo-relative path.
const (
	FileName = "ci-checks.yaml"
	Path     = ".dispatch/" + FileName
)

// GitHubActionsAppID is the numeric id of the GitHub App that GitHub Actions
// runs as (15368), the same on every repository. internal/cistore's
// githubActionsAppID names the same GitHub Actions App.
const GitHubActionsAppID int64 = 15368

// Limits on one .dispatch/ci-checks.yaml file.
const (
	// MaxFileSize is 1 MiB (notes.MaxFileSize), the bound of each file that
	// Dispatch reads of a repository.
	MaxFileSize = notes.MaxFileSize

	// MaxApps is the most check-run names that apps may override in one file.
	MaxApps = 100

	// MaxChecks is the most old check-run names in one file: twenty times the
	// about 50 jobs a CI is expected to fold into one, so the names of a whole
	// CI fit.
	MaxChecks = 1000

	// MaxMappedNames is the most check-run names one old name may map to: twice
	// the about 50 jobs of that fold, so one old name can map to each job of
	// the fold.
	MaxMappedNames = 100

	// MaxWorkflows is the most check-run names workflows may name a workflow
	// file for in one file, the bound of old names.
	MaxWorkflows = 1000

	// MaxWorkflowPathBytes is the most bytes of one workflow file's path in
	// workflows.
	MaxWorkflowPathBytes = 1000
)

// Map is a validated .dispatch/ci-checks.yaml file. AppID is nil when the file
// names no default CI App. Apps, Checks and Workflows are always non-nil after
// Parse or Decode, and each slice in Checks keeps the mapped names in the
// file's order. Workflows maps a check-run name to the path of the workflow
// file whose run proves it.
type Map struct {
	AppID     *int64              `yaml:"app_id"`
	Apps      map[string]int64    `yaml:"apps"`
	Checks    map[string][]string `yaml:"checks"`
	Workflows map[string]string   `yaml:"workflows"`
}

// Parse validates and decodes a .dispatch/ci-checks.yaml file. An empty file
// or a file holding only comments is a valid empty Map. Any rule violation is
// returned as an error naming the rule and the offending name.
func Parse(content []byte) (Map, error) {
	if err := notes.CheckSize(Path, int64(len(content))); err != nil {
		return Map{}, err
	}
	if !utf8.Valid(content) {
		return Map{}, fmt.Errorf("%s: file must be valid UTF-8 text", Path)
	}

	decoder := yaml.NewDecoder(bytes.NewReader(content))
	decoder.KnownFields(true)
	var raw Map
	if err := decoder.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return emptyMap(), nil
		}
		return Map{}, fmt.Errorf("%s: %w", Path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Map{}, fmt.Errorf("%s: file must hold a single YAML document", Path)
		}
		return Map{}, fmt.Errorf("%s: %w", Path, err)
	}

	if raw.AppID != nil && *raw.AppID <= 0 {
		return Map{}, fmt.Errorf("%s: app_id must be a positive integer, got %d", Path, *raw.AppID)
	}

	if len(raw.Apps) > MaxApps {
		return Map{}, fmt.Errorf("%s: apps holds %d names (limit %d)", Path, len(raw.Apps), MaxApps)
	}
	for _, name := range slices.Sorted(maps.Keys(raw.Apps)) {
		if err := checkName("apps", name); err != nil {
			return Map{}, err
		}
		if id := raw.Apps[name]; id <= 0 {
			return Map{}, fmt.Errorf("%s: apps[%q]: App id must be a positive integer, got %d", Path, name, id)
		}
	}

	if len(raw.Checks) > MaxChecks {
		return Map{}, fmt.Errorf("%s: checks holds %d old names (limit %d)", Path, len(raw.Checks), MaxChecks)
	}
	for _, oldName := range slices.Sorted(maps.Keys(raw.Checks)) {
		if err := checkName("checks", oldName); err != nil {
			return Map{}, err
		}
		targets := raw.Checks[oldName]
		if len(targets) == 0 || len(targets) > MaxMappedNames {
			return Map{}, fmt.Errorf("%s: checks[%q]: must map to 1 to %d names, got %d", Path, oldName, MaxMappedNames, len(targets))
		}
		for _, target := range targets {
			if err := checkMappedName(oldName, target); err != nil {
				return Map{}, err
			}
			if target == oldName {
				return Map{}, fmt.Errorf("%s: checks[%q]: old name must not map to itself", Path, oldName)
			}
			if _, alsoOld := raw.Checks[target]; alsoOld {
				return Map{}, fmt.Errorf("%s: checks[%q]: mapped name %q is also an old name", Path, oldName, target)
			}
		}
	}

	if len(raw.Workflows) > MaxWorkflows {
		return Map{}, fmt.Errorf("%s: workflows holds %d names (limit %d)", Path, len(raw.Workflows), MaxWorkflows)
	}
	for _, name := range slices.Sorted(maps.Keys(raw.Workflows)) {
		if err := checkName("workflows", name); err != nil {
			return Map{}, err
		}
		workflow := raw.Workflows[name]
		if len(workflow) == 0 || len(workflow) > MaxWorkflowPathBytes {
			return Map{}, fmt.Errorf("%s: workflows[%q]: workflow file must be 1 to %d bytes, got %d", Path, name, MaxWorkflowPathBytes, len(workflow))
		}
		if !utf8.ValidString(workflow) {
			return Map{}, fmt.Errorf("%s: workflows[%q]: workflow file %q must be valid UTF-8", Path, name, workflow)
		}
		if strings.ContainsFunc(workflow, unicode.IsControl) {
			return Map{}, fmt.Errorf("%s: workflows[%q]: workflow file %q must not contain a control character", Path, name, workflow)
		}
	}

	if raw.Apps == nil {
		raw.Apps = map[string]int64{}
	}
	if raw.Checks == nil {
		raw.Checks = map[string][]string{}
	}
	if raw.Workflows == nil {
		raw.Workflows = map[string]string{}
	}
	return raw, nil
}

// Decode decodes the stored columns of a ci_check_maps row into a Map whose
// Apps, Checks and Workflows maps are never nil.
func Decode(appID *int64, appsJSON, entriesJSON, workflowsJSON []byte) (Map, error) {
	result := emptyMap()
	if appID != nil {
		id := *appID
		result.AppID = &id
	}
	if len(appsJSON) > 0 {
		if err := json.Unmarshal(appsJSON, &result.Apps); err != nil {
			return Map{}, fmt.Errorf("decode ci_check_maps apps: %w", err)
		}
		if result.Apps == nil {
			result.Apps = map[string]int64{}
		}
	}
	if len(entriesJSON) > 0 {
		if err := json.Unmarshal(entriesJSON, &result.Checks); err != nil {
			return Map{}, fmt.Errorf("decode ci_check_maps entries: %w", err)
		}
		if result.Checks == nil {
			result.Checks = map[string][]string{}
		}
	}
	if len(workflowsJSON) > 0 {
		if err := json.Unmarshal(workflowsJSON, &result.Workflows); err != nil {
			return Map{}, fmt.Errorf("decode ci_check_maps workflows: %w", err)
		}
		if result.Workflows == nil {
			result.Workflows = map[string]string{}
		}
	}
	return result, nil
}

// AppOf returns the numeric GitHub App id that proves check runs of name:
// m.Apps[name] when present, else *m.AppID when set, else GitHubActionsAppID.
func (m Map) AppOf(name string) int64 {
	if id, ok := m.Apps[name]; ok {
		return id
	}
	if m.AppID != nil {
		return *m.AppID
	}
	return GitHubActionsAppID
}

func emptyMap() Map {
	return Map{
		Apps:      map[string]int64{},
		Checks:    map[string][]string{},
		Workflows: map[string]string{},
	}
}

func checkName(section, name string) error {
	if name == "" {
		return fmt.Errorf("%s: %s contains an empty check-run name", Path, section)
	}
	if !utf8.ValidString(name) {
		return fmt.Errorf("%s: %s name %q must be valid UTF-8", Path, section, name)
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%s: %s name %q must not contain a control character", Path, section, name)
	}
	return nil
}

func checkMappedName(oldName, target string) error {
	if target == "" {
		return fmt.Errorf("%s: checks[%q]: mapped check-run name must not be empty", Path, oldName)
	}
	if !utf8.ValidString(target) {
		return fmt.Errorf("%s: checks[%q]: mapped name %q must be valid UTF-8", Path, oldName, target)
	}
	if strings.ContainsFunc(target, unicode.IsControl) {
		return fmt.Errorf("%s: checks[%q]: mapped name %q must not contain a control character", Path, oldName, target)
	}
	return nil
}
