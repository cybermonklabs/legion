// Package cichecks holds a repository's .dispatch/ci-checks.yaml: its schema and rules (Parse), the
// App that proves a check-run name (Map.AppOf), the check-run names that prove an old name now
// (Map.Checks), the workflow file whose run proves a name (Map.Workflows), and the read of the
// version each repository's head row names (ReadHeads). The architecture importer stores the
// versions.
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

// FileName is the file name inside .dispatch/ and Path is its repo-relative path.
const (
	FileName = "ci-checks.yaml"
	Path     = ".dispatch/" + FileName
)

// GitHubActionsAppID is the numeric id of the GitHub App that GitHub Actions
// runs as (15368), the same on every repository.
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
// names no default CI App, and StatusCreator nil when it names no status
// creator, which Dispatch stores and decides nothing by. Apps, Checks and
// Workflows are always non-nil after Parse, Decode or ReadHeads, and each slice
// in Checks keeps the mapped names in the file's order. Workflows maps a
// check-run name to the path of the workflow file whose run proves it.
type Map struct {
	AppID         *int64              `yaml:"app_id"`
	Apps          map[string]int64    `yaml:"apps"`
	Checks        map[string][]string `yaml:"checks"`
	Workflows     map[string]string   `yaml:"workflows"`
	StatusCreator *StatusCreator      `yaml:"status_creator"`
}

// StatusCreator is the GitHub account whose commit statuses count as CI's: its login and its
// numeric account id, which GitHub never reuses as it may a freed login.
type StatusCreator struct {
	Login string `yaml:"login"`
	ID    int64  `yaml:"id"`
}

// Parse validates and decodes a .dispatch/ci-checks.yaml file. An empty file
// or a file holding only comments is a valid empty Map. Any rule violation is
// returned as an error naming the rule and the offending name. No mapped name,
// apps name or workflows name may be the window's or the bot's own check
// (contracts.SelfDependentCheck), whose run is no check's CI proof, as a
// Verification check's ci_check may not name either (docs.CICheckRule).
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
		if err := refuseSelfDependent("apps", name); err != nil {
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
			if err := refuseSelfDependent(fmt.Sprintf("checks[%q]", oldName), target); err != nil {
				return Map{}, err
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
		if err := refuseSelfDependent("workflows", name); err != nil {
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

// Querier is the one method ReadHeads needs, which the store's pool and a transaction both have.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ReadHeads reads, in one statement, the version that each repository's head row names
// (ci_check_map_heads joined to ci_check_maps), its renames and workflows included, keyed by the
// lower-cased owner/name; a repository with no head row, or whose head row the importer retired, is
// absent, and the empty Map applies to it. So is a repository whose version names the window's or
// the bot's own check where Parse refuses one, as an importer that did not refuse it stored it. No
// repository sends no statement.
func ReadHeads(ctx context.Context, q Querier, repos []string) (map[string]Map, error) {
	if len(repos) == 0 {
		return map[string]Map{}, nil
	}
	keys := make([]string, len(repos))
	for i, repo := range repos {
		keys[i] = strings.ToLower(repo)
	}
	rows, err := q.Query(ctx, `select `+HeadsSQL("$1::text[]"), keys)
	if err != nil {
		return nil, fmt.Errorf("read the CI checks maps of %d repositories: %w", len(keys), err)
	}
	raw, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, fmt.Errorf("read the CI checks map heads: %w", err)
	}
	return DecodeHeads(raw)
}

// HeadsSQL is a scalar jsonb expression of the rows ReadHeads reads for the lower-cased
// repositories of repos, an SQL text[] expression, for a caller that reads them in its own
// statement; DecodeHeads reads its value.
func HeadsSQL(repos string) string {
	return `(select coalesce(jsonb_agg(jsonb_build_object('repo', h.repo, 'app_id', m.app_id, 'apps', m.apps,
			'entries', m.entries, 'workflows', m.workflows,
			'creator_login', m.status_creator_login, 'creator_id', m.status_creator_id)), '[]'::jsonb)
		from ci_check_map_heads h
		join ci_check_maps m on m.id = h.map_id
		where h.repo = any(` + repos + `))`
}

// DecodeHeads is ReadHeads' answer from a value of HeadsSQL.
func DecodeHeads(raw []byte) (map[string]Map, error) {
	return DecodeHeadsFor(raw, nil)
}

// DecodeHeadsFor decodes only the requested repositories from a captured HeadsSQL value.
// A nil selection decodes every repository, as DecodeHeads does.
func DecodeHeadsFor(raw []byte, repos []string) (map[string]Map, error) {
	var rows []struct {
		Repo         string          `json:"repo"`
		AppID        *int64          `json:"app_id"`
		Apps         json.RawMessage `json:"apps"`
		Entries      json.RawMessage `json:"entries"`
		Workflows    json.RawMessage `json:"workflows"`
		CreatorLogin *string         `json:"creator_login"`
		CreatorID    *int64          `json:"creator_id"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("scan the CI checks map heads: %w", err)
	}
	heads := make(map[string]Map, len(rows))
	for _, row := range rows {
		if repos != nil && !slices.ContainsFunc(repos, func(repo string) bool { return strings.EqualFold(repo, row.Repo) }) {
			continue
		}
		read, err := Decode(row.AppID, nullJSON(row.Apps), nullJSON(row.Entries), nullJSON(row.Workflows))
		if err != nil {
			return nil, fmt.Errorf("the CI checks map of %s: %w", row.Repo, err)
		}
		if row.CreatorLogin != nil && row.CreatorID != nil {
			read.StatusCreator = &StatusCreator{Login: *row.CreatorLogin, ID: *row.CreatorID}
		}
		if namesSelfDependent(read) {
			continue
		}
		heads[row.Repo] = read
	}
	return heads, nil
}

func nullJSON(raw json.RawMessage) []byte {
	if bytes.Equal(raw, []byte("null")) {
		return nil
	}
	return raw
}

func emptyMap() Map {
	return Map{
		Apps:      map[string]int64{},
		Checks:    map[string][]string{},
		Workflows: map[string]string{},
	}
}

func refuseSelfDependent(section, name string) error {
	if contracts.SelfDependentCheck(name) {
		return fmt.Errorf("%s: %s: %q is the merge window's or the merge bot's own check, which proves no check", Path, section, name)
	}
	return nil
}

func namesSelfDependent(m Map) bool {
	for name := range m.Apps {
		if contracts.SelfDependentCheck(name) {
			return true
		}
	}
	for _, targets := range m.Checks {
		if slices.ContainsFunc(targets, contracts.SelfDependentCheck) {
			return true
		}
	}
	for name := range m.Workflows {
		if contracts.SelfDependentCheck(name) {
			return true
		}
	}
	return false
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
