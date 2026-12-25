package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const tableDir = "packages/envoy/internal/dispatch/tables"
const migrationDir = "packages/envoy/internal/dispatch/store/migrations"

type ownership struct {
	owners                                     map[string]tables.Owner
	tables, functions, views, sequences, types map[string]string
	listed                                     map[string][]string
	cutoff                                     tables.Cutoff
	// fallback owns an object that no record or owner file names; only the history run sets it.
	fallback string
}

func loadOwnership(root, baseState string, head []pgmigrate.Migration) (*ownership, error) {
	o := &ownership{owners: map[string]tables.Owner{}, tables: map[string]string{}, functions: map[string]string{}, views: map[string]string{}, sequences: map[string]string{}, types: map[string]string{}}
	var base fs.FS
	if baseState != "" {
		text, err := os.ReadFile(baseState)
		if err != nil {
			return nil, err
		}
		switch strings.TrimSpace(string(text)) {
		case "base":
			base = os.DirFS(filepath.Join(filepath.Dir(baseState), "files"))
		case "none":
		default:
			return nil, fmt.Errorf("%s: tables change base is unset; supply its staged snapshot", baseState)
		}
	}
	for index, source := range []fs.FS{base, os.DirFS(root)} {
		if source == nil {
			continue
		}
		if _, err := fs.Stat(source, tableDir+"/owners"); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		records, err := fs.Sub(source, tableDir+"/records")
		if err != nil {
			return nil, err
		}
		owners, err := fs.Sub(source, tableDir+"/owners")
		if err != nil {
			return nil, err
		}
		set, err := tables.LoadRecords(records, owners)
		if err != nil {
			return nil, err
		}
		maps.Copy(o.owners, set.Owners)
		maps.Copy(o.functions, set.FunctionOwners)
		maps.Copy(o.views, set.ViewOwners)
		maps.Copy(o.sequences, set.SequenceOwners)
		maps.Copy(o.types, set.TypeOwners)
		for table, record := range set.Records {
			o.tables[table] = record.Owner
		}
		baseline, err := fs.Sub(source, tableDir+"/baseline")
		if err != nil {
			return nil, err
		}
		if o.cutoff.Migration == 0 {
			cutoff, err := tables.ReadCutoff(baseline)
			if err != nil && !(index == 0 && errors.Is(err, fs.ErrNotExist)) {
				return nil, err
			}
			o.cutoff = cutoff
			if index == 1 {
				for _, m := range head {
					if m.Version >= cutoff.Migration {
						return nil, fmt.Errorf("%s: head cutoff migration=%d must be above every migration of the head, including %s", tables.CutoffFile, cutoff.Migration, m.Name)
					}
				}
			}
		}
		o.listed, err = tables.ReadFunctionBaseline(baseline)
		if err != nil {
			return nil, err
		}
	}
	if len(o.owners) == 0 {
		return nil, errors.New("no table owner files; supply tables/records and tables/owners")
	}
	return o, nil
}

func runNumbers() ([]int, error) {
	file := os.Getenv("DISPATCH_CHANGE_PULL_REQUESTS")
	if file == "" {
		return nil, nil
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(os.Getenv("TEST_SRCDIR"), file)
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read run pull request numbers: %w", err)
	}
	var numbers []int
	for _, value := range strings.Fields(string(text)) {
		number, err := strconv.Atoi(value)
		if err != nil || number < 1 {
			return nil, fmt.Errorf("%s: invalid pull request number %q", file, value)
		}
		numbers = append(numbers, number)
	}
	return numbers, nil
}

func ownerLine(m pgmigrate.Migration) (string, int) {
	lines := strings.SplitN(m.SQL, "\n", 3)
	line := 1
	if strings.TrimSuffix(lines[0], "\r") == "-- pgmigrate:non-transactional" {
		line = 2
	}
	if len(lines) < line {
		return "", line
	}
	owner, ok := strings.CutPrefix(strings.TrimSuffix(lines[line-1], "\r"), "-- owner: ")
	if !ok || strings.TrimSpace(owner) != owner || strings.ContainsAny(owner, " \t") {
		return "", line
	}
	return owner, line
}

func (o *ownership) checkLines(head, added []pgmigrate.Migration, numbers []int) []string {
	newNames := map[string]bool{}
	for _, m := range added {
		newNames[m.Name] = true
	}
	exempt := slices.ContainsFunc(numbers, func(number int) bool { return number < o.cutoff.PullRequest })
	var refusals []string
	for _, m := range head {
		if m.Baseline != nil {
			continue
		}
		owner, line := ownerLine(m)
		required := m.Version >= o.cutoff.Migration || newNames[m.Name] && !exempt
		if owner == "" && required {
			refusals = append(refusals, fmt.Sprintf("%s line %d: write -- owner: <owner> naming a file in tables/owners; only a run's pull request below %d and a version below %d may omit it", m.Name, line, o.cutoff.PullRequest, o.cutoff.Migration))
		} else if owner != "" {
			if _, known := o.owners[owner]; !known {
				refusals = append(refusals, fmt.Sprintf("%s line %d: unknown owner %q; name an owner in tables/owners", m.Name, line, owner))
			}
		}
	}
	return refusals
}

func addedMigrations(base *changeBase, head []pgmigrate.Migration) []pgmigrate.Migration {
	if base == nil {
		return nil
	}
	named := map[string]bool{}
	for _, name := range base.named {
		named[path.Clean(name)] = true
	}
	var added []pgmigrate.Migration
	for _, migration := range head {
		if migration.Baseline == nil && !named[path.Join(migrationDir, migration.Name)] {
			added = append(added, migration)
		}
	}
	return added
}
