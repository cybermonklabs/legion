package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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

func remedyOf(set []pgmigrate.Migration, held []int, ran []ranBy, of func(version int) bool) string {
	refused := false
	var lacking, behind, waiting []string
	for _, r := range ran {
		refused = refused || len(r.refused) > 0
		gone := r.firstLacking(set, func(version int) bool { return of(version) && !slices.Contains(held, version) })
		file := cmp.Or(gone, r.firstLacking(set, of))
		switch {
		case file == "":
		case len(r.refused) > 0:
			lacking = append(lacking, fmt.Sprintf("%s did not run %s. No deploy runs it there before the row is repaired, because the server refuses the whole table", r.name, file))
		default:
			lacking = append(lacking, fmt.Sprintf("%s did not run %s", r.name, file))
			if gone != "" {
				behind = append(behind, r.name)
			} else {
				waiting = append(waiting, r.name)
			}
		}
	}
	var text strings.Builder
	for _, line := range lacking {
		text.WriteString("\n  " + line)
	}
	if refused {
		text.WriteString("\nFor each row that a file does not accept, read the table again. If the row is the same, repair it first.")
	}
	if len(behind) > 0 {
		_, _ = fmt.Fprintf(&text, "\nmain no longer holds some files that %s did not run, so no later deploy runs them there. First deploy on %s %s that still holds them.", strings.Join(behind, " and "), strings.Join(behind, " and on "), store.ReleasesWithCoveredFiles)
	}
	if len(waiting) > 0 {
		_, _ = fmt.Fprintf(&text, "\nWait for a deploy on %s that runs the missing files.", strings.Join(waiting, " and on "))
	}
	if len(behind)+len(waiting) > 0 {
		text.WriteString(" Then read the table of each database again.")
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
	history, err := historyOf(ctx, repo, main)
	if err != nil {
		return sourceChoice{}, err
	}
	held, _, err := history.versionsAt(ctx, main)
	if err != nil {
		return sourceChoice{}, err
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
		return sourceChoice{refused: refused}, noCut{"a new baseline must cover each file that the newest baseline " + newest.Name + " covers." + remedyOf(set, held, ran, func(version int) bool { return covered[version] })}
	}
	gainsNothing := nothingGained(set, held, newest, ran)
	changes, err := gitLines(ctx, repo, "log", "--first-parent", "--format=%H %P", main, "--", migrationsPath)
	if err != nil {
		return sourceChoice{}, err
	}
	commit := main
	for _, change := range changes {
		commits := strings.Fields(change)
		heldThen, coveredThen, err := history.versionsAt(ctx, commits[0])
		if err != nil {
			return sourceChoice{}, err
		}
		versions := slices.Concat(heldThen, coveredThen)
		slices.Sort(versions)
		versions = slices.Compact(versions)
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

func nothingGained(set []pgmigrate.Migration, held []int, newest pgmigrate.Migration, ran []ranBy) noCut {
	remedy := remedyOf(set, held, ran, func(int) bool { return true })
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

type setHistory struct {
	repo      string
	baselines []string
	headers   map[string]*pgmigrate.Baseline
}

func historyOf(ctx context.Context, repo, main string) (*setHistory, error) {
	marker, _, _ := strings.Cut(pgmigrate.Baseline{}.Header(), "\n")
	files, err := gitLines(ctx, repo, "log", "--first-parent", "--no-renames", "--format=", "--name-only", "-S"+marker, main, "--", migrationsPath)
	if err != nil {
		return nil, err
	}
	h := &setHistory{repo: repo, headers: map[string]*pgmigrate.Baseline{}}
	for _, file := range files {
		h.baselines = append(h.baselines, path.Base(file))
	}
	return h, nil
}

func (h *setHistory) versionsAt(ctx context.Context, commit string) (held, covered []int, err error) {
	entries, err := gitLines(ctx, h.repo, "ls-tree", commit+":"+migrationsPath)
	if err != nil {
		return nil, nil, err
	}
	newest := 0
	for _, entry := range entries {
		object, name, _ := strings.Cut(entry, "\t")
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		version, ok := versionOf(name)
		if !ok {
			return nil, nil, fmt.Errorf("%s at %s has no version", name, commit)
		}
		var header *pgmigrate.Baseline
		if slices.Contains(h.baselines, name) {
			if header, err = h.header(ctx, object[strings.LastIndex(object, " ")+1:], name); err != nil {
				return nil, nil, err
			}
		}
		switch {
		case header == nil:
			held = append(held, version)
		case version > newest:
			newest, covered = version, coveredVersions(pgmigrate.Migration{Baseline: header})
		}
	}
	return held, covered, nil
}

func (h *setHistory) header(ctx context.Context, blob, name string) (*pgmigrate.Baseline, error) {
	if header, read := h.headers[blob]; read {
		return header, nil
	}
	text, err := gitText(ctx, h.repo, "cat-file", "blob", blob)
	if err != nil {
		return nil, err
	}
	header, err := pgmigrate.ReadBaseline(name, text)
	h.headers[blob] = header
	return header, err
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
