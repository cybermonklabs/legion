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

	"github.com/sjawhar/envoy/checknames"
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
// apps name or workflows name may be a check that Dispatch's or Legion's own
// processes post (checknames.DispatchWritten), whose run is no check's CI
// proof, as a Verification check's ci_check may not name one (docs.CICheckRule,
// spec R32).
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
// absent, and the empty Map applies to it. A version that names, where Parse refuses one, a check
// that Dispatch's or Legion's own processes post (checknames.DispatchWritten), as an importer that
// did not refuse it stored it, fails that repository's map alone: its repository is absent from the
// answer, and the error is RepositoryErrors naming the repository and the check, while every other
// repository's map is answered. Dropping that version alone would drop the apps pins of its other
// names too, and AppOf would then answer GitHub Actions for them, so a reader takes ErrorOf for each
// repository it reads. A statement, scan or decode that fails fails the whole read. No repository
// sends no statement.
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
	var refused RepositoryErrors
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
		if name, named := selfDependentName(read); named {
			if refused == nil {
				refused = RepositoryErrors{}
			}
			refused[repo] = fmt.Errorf("the CI checks map of %s names %q, a check that Dispatch's or Legion's own processes post, which Parse refuses: their own check proves no check", repo, name)
			continue
		}
		heads[repo] = read
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI checks map heads: %w", err)
	}
	if refused != nil {
		return heads, refused
	}
	return heads, nil
}

// RepositoryErrors is ReadHeads' error where only some repositories' maps fail: each such
// repository's failure, keyed as ReadHeads keys its answer.
type RepositoryErrors map[string]error

func (e RepositoryErrors) Error() string {
	failures := make([]string, 0, len(e))
	for _, repo := range slices.Sorted(maps.Keys(e)) {
		failures = append(failures, e[repo].Error())
	}
	return strings.Join(failures, "; ")
}

// ErrorOf is ReadHeads' error as it bears on repo: repo's own failure, or nil, where err is
// RepositoryErrors, and err itself otherwise.
func ErrorOf(err error, repo string) error {
	var refused RepositoryErrors
	if errors.As(err, &refused) {
		return refused[strings.ToLower(repo)]
	}
	return err
}

// WholeError is ReadHeads' error where it fails every repository of the read, and nil where it
// fails none or only some (RepositoryErrors).
func WholeError(err error) error {
	var refused RepositoryErrors
	if errors.As(err, &refused) {
		return nil
	}
	return err
}

func emptyMap() Map {
	return Map{
		Apps:      map[string]int64{},
		Checks:    map[string][]string{},
		Workflows: map[string]string{},
	}
}

func refuseSelfDependent(section, name string) error {
	if checknames.DispatchWritten(name) {
		return fmt.Errorf("%s: %s: %q is a check that Dispatch's or Legion's own processes post: their own check proves no check", Path, section, name)
	}
	return nil
}

func selfDependentName(m Map) (string, bool) {
	for name := range m.Apps {
		if checknames.DispatchWritten(name) {
			return name, true
		}
	}
	for _, targets := range m.Checks {
		if i := slices.IndexFunc(targets, checknames.DispatchWritten); i >= 0 {
			return targets[i], true
		}
	}
	for name := range m.Workflows {
		if checknames.DispatchWritten(name) {
			return name, true
		}
	}
	return "", false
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
