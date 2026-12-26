package sqllint

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

// Run checks or edits the lists of a checkout, as the flags in args say.
func Run(ctx context.Context, args []string, out, stderr io.Writer) error {
	return run(args, out, stderr, func(root string) (*Census, error) { return loadCheckout(ctx, root) })
}

func run(args []string, out, stderr io.Writer, load func(root string) (*Census, error)) error {
	flags := flag.NewFlagSet("sqllint", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "../..", "the repository's root")
	check := flags.Bool("check", false, "check that the lists equal the tree")
	lower := flags.Bool("baseline", false, "lower each line to what the tree holds, and add nothing")
	rule := flags.String("baseline-init", "", "write the lines of this rule as the tree holds them")
	write := flags.Bool("baseline-write", false, "write every line as the tree holds it, for a base that holds no list")
	fileList := flags.String("baseline-add-files", "", "add the sites that the lists lack in the files that this file names, with -pull-request")
	number := flags.Int("pull-request", 0, "the pull request number that -baseline-add-files writes in each line")
	if err := flags.Parse(args); err != nil {
		return err
	}
	modes := 0
	for _, chosen := range []bool{*check, *lower, *rule != "", *write, *fileList != ""} {
		if chosen {
			modes++
		}
	}
	if modes != 1 || flags.NArg() != 0 || (*fileList != "") != (*number > 0) {
		return errors.New("choose one of -check, -baseline, -baseline-init <rule>, -baseline-write, and -baseline-add-files <file-list> -pull-request <n>")
	}
	if len(strings.Fields(*rule)) > 1 {
		return fmt.Errorf("%q is not one rule", *rule)
	}
	var files []string
	if *fileList != "" {
		data, err := os.ReadFile(*fileList)
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(data)) {
			files = append(files, path.Clean(strings.TrimSpace(line)))
		}
	}
	dir, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	census, err := load(dir)
	if err != nil {
		return err
	}
	head, err := readLists(census.Repo)
	if err != nil {
		return err
	}
	if *rule == "untyped" && head.rules[*rule] {
		return errors.New("untyped is already initialized; its baseline may only shrink")
	}
	if *write && head.rules["untyped"] {
		for file, needs := range census.Lists {
			for key, need := range needs {
				if key.Rule == "untyped" && !covers(head.files[file][key], need) {
					return errors.New("baseline-write cannot add an untyped exemption after initialization")
				}
			}
		}
	}
	if *fileList != "" && head.rules["untyped"] {
		for entry, sites := range census.Sites {
			if entry.Key.Rule == "untyped" && !covers(head.files[entry.File][entry.Key], census.Lists[entry.File][entry.Key]) &&
				slices.ContainsFunc(sites, func(site sqlsites.Site) bool { return slices.Contains(files, site.Position.Filename) }) {
				return errors.New("no pull request age admits a new untyped exemption; declare store.Statement")
			}
		}
	}
	if *check {
		refusals := judge{census: census, head: head}.refusals()
		for _, refusal := range refusals {
			fmt.Fprintln(out, refusal)
		}
		if len(refusals) > 0 {
			return fmt.Errorf("the lists differ from the tree in %d lines", len(refusals))
		}
		return nil
	}
	rules := maps.Clone(head.rules)
	if *rule != "" {
		rules[*rule] = true
	}
	return save(dir, head, rules, edit(census, head.files, func(entry Entry, line, need tables.Allowance) tables.Allowance {
		switch {
		case *write:
			if entry.Key.Rule == "untyped" && !head.rules[entry.Key.Rule] {
				return line
			}
			return need
		case *rule != "":
			if entry.Key.Rule != *rule {
				return line
			}
			if entry.Key.Rule == "untyped" {
				need.PullRequest = 0
				return need
			}
			need.PullRequest = line.PullRequest
			return need
		case *lower:
			line.Sites = min(line.Sites, need.Sites)
			line.Writes = slices.DeleteFunc(slices.Clone(line.Writes), func(table string) bool { return !slices.Contains(need.Writes, table) })
			return line
		}
		if entry.Key.Rule == "untyped" {
			return line
		}
		for _, site := range census.Sites[entry] {
			if !covers(line, need) && slices.Contains(files, site.Position.Filename) {
				need.PullRequest = *number
				return need
			}
		}
		return line
	}))
}

func edit(census *Census, head map[string]tables.Baseline, change func(entry Entry, line, need tables.Allowance) tables.Allowance) map[string]tables.Baseline {
	edited := map[string]tables.Baseline{}
	for _, files := range []map[string]tables.Baseline{head, census.Lists} {
		for file, lines := range files {
			if edited[file] == nil {
				edited[file] = tables.Baseline{}
			}
			for key := range lines {
				line := change(Entry{file, key}, head[file][key], census.Lists[file][key])
				if line.Sites > 0 && (key.Rule != "owner" || len(line.Writes) > 0) || key.Kind == "function" && len(line.Writes) > 0 {
					edited[file][key] = line
				}
			}
		}
	}
	return edited
}

func save(root string, head lists, rules map[string]bool, edited map[string]tables.Baseline) error {
	dir := filepath.Join(root, filepath.FromSlash(tables.BaselineDir))
	for file, lines := range edited {
		text := tables.FormatBaseline(lines)
		if text == tables.FormatBaseline(head.files[file]) {
			continue
		}
		name := filepath.Join(dir, filepath.FromSlash(file))
		if text == "" {
			if err := os.Remove(name); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, tables.RulesFile), []byte(strings.Join(slices.Sorted(maps.Keys(rules)), "\n")+"\n"), 0o644)
}
