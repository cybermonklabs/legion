package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"gopkg.in/yaml.v3"
)

const (
	pgxCommon     = "common"
	pgxPlatform   = "platform"
	pgxBaseline   = "baseline"
	pgxShared     = "shared"
	pgxPathPrefix = "!${config-path}/"
)

type pgxGroups map[string]map[string]int

func pgxFilesNode(data []byte) (*yaml.Node, error) {
	var config struct {
		Linters struct {
			Settings struct {
				Depguard struct {
					Rules map[string]struct {
						Files yaml.Node `yaml:"files"`
					} `yaml:"rules"`
				} `yaml:"depguard"`
			} `yaml:"settings"`
		} `yaml:"linters"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	rule, ok := config.Linters.Settings.Depguard.Rules["dispatch-pgx-in-stores"]
	if !ok {
		return nil, nil
	}
	if rule.Files.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("dispatch-pgx-in-stores files must be a list")
	}
	return &rule.Files, nil
}

func pgxExceptions(data []byte) (pgxGroups, error) {
	files, err := pgxFilesNode(data)
	if err != nil || files == nil {
		return nil, err
	}
	groups := pgxGroups{pgxCommon: {}, pgxPlatform: {}, pgxBaseline: {}, pgxShared: {}}
	section := pgxCommon
	for _, item := range files.Content {
		if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" {
			return nil, fmt.Errorf("dispatch-pgx-in-stores files must be literal strings (line %d)", item.Line)
		}
		for comment := range strings.SplitSeq(item.HeadComment, "\n") {
			switch strings.TrimSpace(comment) {
			case "# platform":
				section = pgxPlatform
			case "# baseline":
				section = pgxBaseline
			case "# shared":
				section = pgxShared
			}
		}
		if strings.HasPrefix(item.Value, "!") {
			groups[section][item.Value]++
		}
	}
	return groups, nil
}

// anchoredPGXPath accepts only an exact Envoy-relative path, so a shared exemption
// cannot also match a file of the same name under a module's directory.
func anchoredPGXPath(glob string) (string, bool) {
	rel, ok := strings.CutPrefix(glob, pgxPathPrefix)
	if !ok || rel == "." || !fs.ValidPath(rel) || strings.ContainsAny(rel, `*?[]{}\$`) {
		return "", false
	}
	return path.Join("packages/envoy", rel), true
}

func pgxGlob(name string) (string, bool) {
	rel, ok := strings.CutPrefix(name, envoyPath)
	if !ok {
		return "", false
	}
	glob := pgxPathPrefix + rel
	if _, exact := anchoredPGXPath(glob); !exact {
		return "", false
	}
	return glob, true
}

func (g pgxGroups) checkShared(repo fs.FS) error {
	if len(g[pgxShared]) == 0 {
		return nil
	}
	modules, err := tables.Load(repo)
	if err != nil {
		return err
	}
	for _, glob := range slices.Sorted(maps.Keys(g[pgxShared])) {
		name, ok := anchoredPGXPath(glob)
		if !ok || !strings.HasSuffix(name, ".go") {
			return fmt.Errorf("shared dispatch-pgx-in-stores exemption %q must name one Go file relative to ${config-path}", glob)
		}
		info, err := fs.Stat(repo, name)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("shared dispatch-pgx-in-stores exemption %q is not a regular Go file", glob)
		}
		module, err := modules.ModuleOf(name)
		if err != nil {
			return err
		}
		if module != "" {
			return fmt.Errorf("shared dispatch-pgx-in-stores exemption %q is claimed by module %s", glob, module)
		}
	}
	return nil
}

func importsPGX(repo fs.FS, name string) (bool, error) {
	data, err := fs.ReadFile(repo, name)
	if err != nil {
		return false, err
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return false, err
	}
	for _, spec := range file.Imports {
		n, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return false, err
		}
		if n == "github.com/jackc/pgx/v5" || strings.HasPrefix(n, "github.com/jackc/pgx/v5/") {
			return true, nil
		}
	}
	return false, nil
}

func addPGXExceptions(root string, paths []string, out io.Writer) error {
	if len(paths) == 0 {
		return nil
	}
	repo := os.DirFS(root)
	data, err := fs.ReadFile(repo, boundariesPath)
	if err != nil {
		return err
	}
	groups, err := pgxExceptions(data)
	if err != nil || groups == nil {
		return err
	}
	slices.Sort(paths)
	var globs []string
	for _, name := range slices.Compact(paths) {
		if !isNonTestGo(name) || tables.IsStoreFile(name) || tables.IsTestSupport(path.Dir(name)) ||
			strings.HasPrefix(name, envoyPath+"internal/dispatch/platform/") {
			continue
		}
		glob, exact := pgxGlob(name)
		if !exact || groups[pgxBaseline][glob] > 0 || groups[pgxShared][glob] > 0 {
			continue
		}
		platform := false
		for g := range groups[pgxPlatform] {
			matches, err := path.Match(g, glob)
			if err != nil {
				return err
			}
			platform = platform || matches
		}
		if platform {
			continue
		}
		imports, err := importsPGX(repo, name)
		if err != nil {
			return err
		}
		if imports {
			globs = append(globs, glob)
		}
	}
	if len(globs) == 0 {
		return nil
	}
	text, err := insertPGXExceptions(data, globs)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path.Join(root, boundariesPath), []byte(text), 0o644); err != nil {
		return err
	}
	for _, glob := range globs {
		if _, err := fmt.Fprintf(out, "%s: added %s\n", boundariesPath, glob); err != nil {
			return err
		}
	}
	return nil
}

func insertPGXExceptions(data []byte, globs []string) (string, error) {
	files, err := pgxFilesNode(data)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	if files != nil && len(files.Content) > 0 {
		item := files.Content[0]
		indent := strings.Repeat(" ", item.Column-3)
		for i := item.Line - 1; i < len(lines); i++ {
			line := lines[i]
			if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, indent) {
				break
			}
			if line != indent+"# baseline" {
				continue
			}
			added := make([]string, 0, len(globs))
			for _, glob := range globs {
				added = append(added, indent+"- '"+strings.ReplaceAll(glob, "'", "''")+"'")
			}
			return strings.Join(slices.Insert(lines, i+1, added...), "\n"), nil
		}
	}
	return "", fmt.Errorf("%s: dispatch-pgx-in-stores files need a # baseline comment", boundariesPath)
}
