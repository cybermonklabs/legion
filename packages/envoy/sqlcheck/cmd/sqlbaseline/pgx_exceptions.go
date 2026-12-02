package main

import (
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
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

func pgxExceptions(data []byte) (pgxGroups, error) {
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
	groups := pgxGroups{pgxCommon: {}, pgxPlatform: {}, pgxBaseline: {}, pgxShared: {}}
	section := pgxCommon
	for _, item := range rule.Files.Content {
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
