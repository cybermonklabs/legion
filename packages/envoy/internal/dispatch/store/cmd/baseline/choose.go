package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

type deployed struct {
	name string
	rows []pgmigrate.Recorded
}

const releaseTags = "legion-envoy-v*"

type sourceChoice struct {
	commit      string
	cut         int
	files       int
	filesOfMain int
	refused     []string
}

type noCut struct{ why string }

func (e noCut) Error() string { return e.why }

type ranBy struct {
	name    string
	ran     map[int]bool
	refuses map[int]bool
	refused []string
}

func ranOf(set []pgmigrate.Migration, database deployed) ranBy {
	r := ranBy{name: database.name, ran: map[int]bool{}, refuses: map[int]bool{}}
	check := pgmigrate.CheckRecorded(set, database.rows)
	for _, row := range database.rows {
		r.ran[row.Version] = true
	}
	for _, err := range check.Refusals {
		var refusal *pgmigrate.Refusal
		if errors.As(err, &refusal) {
			delete(r.ran, refusal.Recorded.Version)
			r.refuses[refusal.Recorded.Version] = true
			r.refused = append(r.refused, fmt.Sprintf("%s records %s with an identity that the file does not accept. The row needs a repair before any deploy, because a server that finds it applies no file. This command counts the file as one that did not run: %s", r.name, refusal.File.Name, err))
		}
	}
	return r
}

func (r ranBy) firstLacking(set []pgmigrate.Migration, of func(version int) bool) string {
	for _, m := range set {
		if m.Baseline == nil && of(m.Version) && !r.ran[m.Version] && !r.refuses[m.Version] {
			return m.Name
		}
	}
	return ""
}

func remedyOf(set []pgmigrate.Migration, ran []ranBy, of func(version int) bool) string {
	refused := false
	var lacking, waiting []string
	for _, r := range ran {
		refused = refused || len(r.refused) > 0
		file := r.firstLacking(set, of)
		switch {
		case file == "":
		case len(r.refused) > 0:
			lacking = append(lacking, fmt.Sprintf("%s did not run %s. No deploy runs it there before the row is repaired, because the server refuses the whole table", r.name, file))
		default:
			lacking = append(lacking, fmt.Sprintf("%s did not run %s", r.name, file))
			waiting = append(waiting, r.name)
		}
	}
	var text strings.Builder
	for _, line := range lacking {
		text.WriteString("\n  " + line)
	}
	if refused {
		text.WriteString("\nFor each row that a file does not accept, read the table again. If the row is the same, repair it first.")
	}
	if len(waiting) > 0 {
		_, _ = fmt.Fprintf(&text, "\nWait for a deploy on %s that runs the missing files. Then read the table of each database again.", strings.Join(waiting, " and on "))
	}
	if text.Len() == 0 {
		return ""
	}
	return text.String() + "\nThen run this command again."
}

func chooseSource(ctx context.Context, repo, main string, set []pgmigrate.Migration, databases []deployed) (sourceChoice, error) {
	newest, _ := pgmigrate.NewestBaseline(set)
	covered := map[int]bool{}
	for _, c := range newest.Baseline.Covers {
		covered[c.Version] = true
	}
	filesOfMain := 0
	for _, m := range set {
		if m.Baseline == nil {
			filesOfMain++
		}
	}
	var ran []ranBy
	var refused []string
	lacksCovered := false
	for _, database := range databases {
		r := ranOf(set, database)
		ran = append(ran, r)
		refused = append(refused, r.refused...)
		for version := range covered {
			lacksCovered = lacksCovered || !r.ran[version]
		}
	}
	if lacksCovered {
		return sourceChoice{refused: refused}, noCut{"a new baseline must cover each file that the newest baseline " + newest.Name + " covers." + remedyOf(set, ran, func(version int) bool { return covered[version] })}
	}
	gainsNothing := nothingGained(set, newest, ran)
	changes, err := gitLines(ctx, repo, "log", "--first-parent", "--format=%H %P", main, "--", migrationsPath)
	if err != nil {
		return sourceChoice{}, err
	}
	commit, namedIn := main, map[string][]int{}
	for _, change := range changes {
		commits := strings.Fields(change)
		versions, err := ordinaryVersions(ctx, repo, commits[0], namedIn)
		if err != nil {
			return sourceChoice{}, err
		}
		if len(versions) <= len(covered) {
			break
		}
		if ranAll(ran, versions) {
			return sourceChoice{commit: commit, cut: slices.Max(versions), files: len(versions), filesOfMain: filesOfMain, refused: refused}, nil
		}
		if len(commits) < 2 {
			break
		}
		commit = commits[1]
	}
	return sourceChoice{refused: refused}, gainsNothing
}

func releaseAt(ctx context.Context, repo, commit string) (tag, release string, err error) {
	tags, err := gitLines(ctx, repo, "describe", "--tags", "--abbrev=0", "--match", releaseTags, commit)
	if err != nil {
		return "", "", err
	}
	commits, err := gitLines(ctx, repo, "rev-parse", "--verify", "refs/tags/"+tags[0]+"^{commit}")
	if err != nil {
		return "", "", err
	}
	return tags[0], commits[0], nil
}

func nothingGained(set []pgmigrate.Migration, newest pgmigrate.Migration, ran []ranBy) noCut {
	remedy := remedyOf(set, ran, func(int) bool { return true })
	if !slices.ContainsFunc(set, func(m pgmigrate.Migration) bool { return m.Baseline == nil && !ranAll(ran, []int{m.Version}) }) {
		return noCut{"each database ran each file of main, and the newest baseline " + newest.Name + " covers them all, so there is no file to add before main gets a new migration." + remedy}
	}
	return noCut{fmt.Sprintf("a cut would cover no more files than the newest baseline %s, which covers %d.%s", newest.Name, len(newest.Baseline.Covers), remedy)}
}

func ranAll(databases []ranBy, versions []int) bool {
	for _, r := range databases {
		for _, v := range versions {
			if !r.ran[v] {
				return false
			}
		}
	}
	return true
}

func ordinaryVersions(ctx context.Context, repo, commit string, namedIn map[string][]int) ([]int, error) {
	entries, err := gitLines(ctx, repo, "ls-tree", commit+":"+migrationsPath)
	if err != nil {
		return nil, err
	}
	var versions []int
	newest, baseline := 0, ""
	for _, entry := range entries {
		object, name, _ := strings.Cut(entry, "\t")
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		version, ok := versionOf(name)
		switch {
		case !ok:
			return nil, fmt.Errorf("%s at %s has no version", name, commit)
		case !baselineFile.MatchString(name):
			versions = append(versions, version)
		case version > newest:
			newest, baseline = version, object[strings.LastIndex(object, " ")+1:]
		}
	}
	if baseline == "" {
		return versions, nil
	}
	if _, read := namedIn[baseline]; !read {
		text, err := gitText(ctx, repo, "cat-file", "blob", baseline)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(text) {
			if file, ok := strings.CutPrefix(line, "-- pgmigrate:covers "); ok {
				version, _ := versionOf(file)
				namedIn[baseline] = append(namedIn[baseline], version)
			}
		}
	}
	versions = append(versions, namedIn[baseline]...)
	slices.Sort(versions)
	return slices.Compact(versions), nil
}

func gitLines(ctx context.Context, repo string, args ...string) ([]string, error) {
	out, err := gitText(ctx, repo, args...)
	if out == "" {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n"), nil
}

func gitText(ctx context.Context, repo string, args ...string) (string, error) {
	out, err := gitOutput(ctx, repo, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

func gitOutput(ctx context.Context, repo string, args ...string) (string, error) {
	var stderr strings.Builder
	command := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "-c", "core.quotePath=false"}, args...)...)
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
