package mergebot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchsettings"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Migrations is, by repository (owner/name, lowercase), where its numbered database migrations
// are and how their numbers read (MigrationFiles). Just before each merge of a landing in such a
// repository, the bot asks git whether the pull request adds a migration whose number main already
// holds under another name, and such a pull request leaves the landing (landingNumbers). A
// repository that it does not name has no such check. Each repository's directory and pattern are
// this setting's values: the bot's code names no repository path.
type Migrations map[string]MigrationFiles

// MigrationFiles is a repository's migration directory, Dir, relative to its root, and Number, a
// regular expression in Go's RE2 syntax whose first match in a file's whole base name, where it is
// not empty, is that migration's number, such as ^\d{14}_ for a 14-digit number and an underscore.
// Two files of one number are one migration only where they are the ".up" and ".down" files of one
// name and extension, or of one name with no other extension.
type MigrationFiles struct {
	Dir    string `json:"dir"`
	Number string `json:"number"`
}

// ParseMigrations reads raw, the migrations' setting: a JSON object whose keys are owner/name
// repositories and whose values are {"dir": ..., "number": ...}, a directory and a pattern that the
// git worker accepts (conflicts.StageNumbers.Check). Each key is trimmed and lowercased as repos,
// the window's repository list, names it; it must be one of repos and named once. A blank raw names
// none. Any other entry is refused, naming it.
func ParseMigrations(raw string, repos []string) (Migrations, error) {
	return parseMigrations(raw, repos, true)
}

// CheckMigrations checks the setting's syntax, GitHub owner/name shapes, duplicate names and each
// directory and pattern without requiring a valid repository list. It withholds only
// ParseMigrations' repository-membership check, as CheckStacks does.
func CheckMigrations(raw string) error {
	_, err := parseMigrations(raw, nil, false)
	return err
}

func parseMigrations(raw string, repos []string, listed bool) (Migrations, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	const shape = `want a JSON object of owner/name to {"dir": ..., "number": ...}`
	decoder := json.NewDecoder(strings.NewReader(raw))
	malformed := errors.New(shape)
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, malformed
	}
	migrations := Migrations{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, malformed
		}
		entry, _ := token.(string)
		files, err := decodeMigrationFiles(decoder, malformed)
		if err != nil {
			return nil, fmt.Errorf("entry %q: %w", entry, err)
		}
		repo := strings.ToLower(strings.TrimSpace(entry))
		switch {
		case repo == "":
			return nil, fmt.Errorf("entry %q: want owner/name", entry)
		case !listed && dispatchsettings.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := migrations[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		if err := (conflicts.StageNumbers{Dir: files.Dir, Pattern: files.Number}).Check(); err != nil {
			return nil, fmt.Errorf("entry %q: %w", entry, err)
		}
		migrations[repo] = files
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, malformed
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New(shape + ", and nothing after it")
	}
	return migrations, nil
}

func decodeMigrationFiles(decoder *json.Decoder, malformed error) (MigrationFiles, error) {
	var files MigrationFiles
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return files, malformed
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return files, malformed
		}
		field, _ := token.(string)
		var value *string
		switch field {
		case "dir":
			value = &files.Dir
		case "number":
			value = &files.Number
		default:
			return files, fmt.Errorf("unknown field %q: %w", field, malformed)
		}
		if seen[field] {
			return files, fmt.Errorf("field %q is named twice", field)
		}
		seen[field] = true
		if err := decoder.Decode(value); err != nil {
			return files, malformed
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return files, malformed
	}
	return files, nil
}
