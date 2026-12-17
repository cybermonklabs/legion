// Package cichecks holds a repository's .dispatch/ci-checks.yaml: its schema and rules (Parse),
// the App that proves a check-run name (Map.AppOf), the creator whose commit statuses count as CI's
// (Map.TrustsStatusCreator), and the read of the version each repository's head row names
// (ReadHeads). The architecture importer stores the versions.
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

// FileName is the file name inside .dispatch/ and Path is its repo-relative path.
const (
	FileName = "ci-checks.yaml"
	Path     = ".dispatch/" + FileName
)

// GitHubActionsAppID is the numeric id of the GitHub App that GitHub Actions runs as, the same on
// every repository.
const GitHubActionsAppID int64 = 15368

const (
	// MaxFileSize is the bound of each file Dispatch reads of a repository.
	MaxFileSize = notes.MaxFileSize

	// MaxApps is the most check-run names that apps may name in one file.
	MaxApps = 100
)

// Map is a validated .dispatch/ci-checks.yaml. AppID is nil where the file names no CI App, and
// StatusCreator nil where it names no trusted status creator. Apps is never nil after Parse or
// ReadHeads.
type Map struct {
	AppID         *int64           `yaml:"app_id"`
	Apps          map[string]int64 `yaml:"apps"`
	StatusCreator *StatusCreator   `yaml:"status_creator"`
}

// StatusCreator is the GitHub account whose commit statuses Dispatch takes as CI's: its login and
// its numeric account id, which GitHub never reuses as it may a freed login.
type StatusCreator struct {
	Login string `yaml:"login"`
	ID    int64  `yaml:"id"`
}

// Parse validates and decodes a .dispatch/ci-checks.yaml file. An empty file, or one holding only
// comments, is a valid empty Map. A refusal names the rule and the offending member.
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
			return Map{Apps: map[string]int64{}}, nil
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
		if name == "" {
			return Map{}, fmt.Errorf("%s: apps contains an empty check-run name", Path)
		}
		if strings.ContainsFunc(name, unicode.IsControl) {
			return Map{}, fmt.Errorf("%s: apps name %q must not contain a control character", Path, name)
		}
		if id := raw.Apps[name]; id <= 0 {
			return Map{}, fmt.Errorf("%s: apps[%q]: App id must be a positive integer, got %d", Path, name, id)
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
	return raw, nil
}

// AppOf returns the numeric GitHub App id that proves check runs of name: m.Apps[name] where the
// file names one, else *m.AppID where it is set, else GitHubActionsAppID.
func (m Map) AppOf(name string) int64 {
	if id, ok := m.Apps[name]; ok {
		return id
	}
	if m.AppID != nil {
		return *m.AppID
	}
	return GitHubActionsAppID
}

// TrustsStatusCreator reports whether a commit status whose creator is login and id counts as
// CI's: m names a status creator, its id equals id, and its login equals login without regard to
// case, as GitHub compares logins. An id of 0, which a status that names no creator carries, is
// never trusted.
func (m Map) TrustsStatusCreator(login string, id int64) bool {
	return m.StatusCreator != nil && id != 0 && m.StatusCreator.ID == id &&
		strings.EqualFold(m.StatusCreator.Login, login)
}

// Querier is the one method ReadHeads needs, which the store's pool and a transaction both have.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ReadHeads reads, in one statement, the version that each repository's head row names
// (ci_check_map_heads joined to ci_check_maps), keyed by the lower-cased owner/name; a repository
// with no head row, or whose head row the importer retired, is absent, and the empty Map applies to
// it. No repository sends no statement.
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
		select h.repo, m.app_id, m.apps, m.status_creator_login, m.status_creator_id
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
			repo         string
			read         Map
			apps         []byte
			creatorLogin *string
			creatorID    *int64
		)
		if err := rows.Scan(&repo, &read.AppID, &apps, &creatorLogin, &creatorID); err != nil {
			return nil, fmt.Errorf("scan the CI checks map heads: %w", err)
		}
		if err := json.Unmarshal(apps, &read.Apps); err != nil {
			return nil, fmt.Errorf("decode the apps of the CI checks map of %s: %w", repo, err)
		}
		if read.Apps == nil {
			read.Apps = map[string]int64{}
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
