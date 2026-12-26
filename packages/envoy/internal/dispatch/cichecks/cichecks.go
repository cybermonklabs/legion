package cichecks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

const (
	FileName = "ci-checks.yaml"
	Path     = ".dispatch/" + FileName
)

const GitHubActionsAppID int64 = 15368

const (
	MaxFileSize = notes.MaxFileSize

	MaxApps = 100

	MaxChecks = 1000

	MaxMappedNames = 100

	MaxWorkflows = 1000

	MaxWorkflowPathBytes = 1000
)

type Map struct {
	AppID         *int64              `yaml:"app_id"`
	Apps          map[string]int64    `yaml:"apps"`
	Checks        map[string][]string `yaml:"checks"`
	Workflows     map[string]string   `yaml:"workflows"`
	StatusCreator *StatusCreator      `yaml:"status_creator"`
}

type StatusCreator struct {
	Login string `yaml:"login"`
	ID    int64  `yaml:"id"`
}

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

	if creator := raw.StatusCreator; creator != nil {
		if creator.Login == "" {
			return Map{}, fmt.Errorf("%s: status_creator: login must not be empty", Path)
		}
		if creator.ID <= 0 {
			return Map{}, fmt.Errorf("%s: status_creator: id must be a positive integer, got %d", Path, creator.ID)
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

func (m Map) AppOf(name string) int64 {
	if id, ok := m.Apps[name]; ok {
		return id
	}
	if m.AppID != nil {
		return *m.AppID
	}
	return GitHubActionsAppID
}

type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func ReadHeads(ctx context.Context, q Querier, repos []string) (map[string]Map, error) {
	heads := map[string]Map{}
	if len(repos) == 0 {
		return heads, nil
	}
	keys := make([]string, len(repos))
	for i, repo := range repos {
		keys[i] = strings.ToLower(repo)
	}
	rows, err := q.Query(ctx, `
		select h.repo, m.app_id, m.apps, m.entries, m.workflows, m.status_creator_login, m.status_creator_id
		from ci_check_map_heads h
		join ci_check_maps m on m.id = h.map_id
		where h.repo = any($1)
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the CI checks maps of %d repositories: %w", len(keys), err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			repo                     string
			appID                    *int64
			apps, entries, workflows []byte
			creatorLogin             *string
			creatorID                *int64
		)
		if err := rows.Scan(&repo, &appID, &apps, &entries, &workflows, &creatorLogin, &creatorID); err != nil {
			return nil, fmt.Errorf("scan the CI checks map heads: %w", err)
		}
		read, err := Decode(appID, apps, entries, workflows)
		if err != nil {
			return nil, fmt.Errorf("the CI checks map of %s: %w", repo, err)
		}
		if creatorLogin != nil && creatorID != nil {
			read.StatusCreator = &StatusCreator{Login: *creatorLogin, ID: *creatorID}
		}
		heads[repo] = read
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI checks map heads: %w", err)
	}
	return heads, nil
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
