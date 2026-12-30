package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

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
	refused map[int]string
}

func ranOf(set []pgmigrate.Migration, database deployed) ranBy {
	r := ranBy{name: database.name, ran: map[int]bool{}, refused: map[int]string{}}
	for _, row := range database.rows {
		r.ran[row.Version] = true
	}
	for _, err := range pgmigrate.CheckRecorded(set, database.rows).Refusals {
		var refusal *pgmigrate.Refusal
		if errors.As(err, &refusal) {
			delete(r.ran, refusal.Recorded.Version)
			r.refused[refusal.Recorded.Version] = err.Error()
		}
	}
	return r
}

type stop struct {
	line    string
	refused bool
}

func (r ranBy) stop(m pgmigrate.Migration) stop {
	if refusal, ok := r.refused[m.Version]; ok {
		return stop{refused: true, line: fmt.Sprintf("%s records %s with an identity that the file does not accept. A deploy does not repair that: %s", r.name, m.Name, refusal)}
	}
	return stop{line: fmt.Sprintf("%s did not run %s", r.name, m.Name)}
}

func remedyOf(stops []stop) string {
	var lines strings.Builder
	for _, s := range stops {
		_, _ = fmt.Fprintf(&lines, "\n  %s", s.line)
	}
	if slices.ContainsFunc(stops, func(s stop) bool { return !s.refused }) {
		lines.WriteString("\nWait for a deploy that runs the files that did not run. Then read the table of each database again.")
	}
	if slices.ContainsFunc(stops, func(s stop) bool { return s.refused }) {
		lines.WriteString("\nFor each row that a file does not accept, read the table again. If the row is the same, do what its line above says.")
	}
	lines.WriteString("\nThen run this command again.")
	return lines.String()
}

func chooseSource(ctx context.Context, repo, main string, set []pgmigrate.Migration, databases []deployed) (sourceChoice, error) {
	newest, _ := pgmigrate.NewestBaseline(set)
	covered := map[int]bool{}
	if newest.Baseline != nil {
		for _, c := range newest.Baseline.Covers {
			covered[c.Version] = true
		}
	}
	baselines, filesOfMain := map[int]bool{}, 0
	for _, m := range set {
		if m.Baseline != nil {
			baselines[m.Version] = true
		} else {
			filesOfMain++
		}
	}
	var ran []ranBy
	var lacking, stops []stop
	var refused []string
	for _, database := range databases {
		r := ranOf(set, database)
		ran = append(ran, r)
		stopped := false
		for _, m := range set {
			if _, ok := r.refused[m.Version]; ok {
				refused = append(refused, r.stop(m).line)
			}
			if m.Baseline != nil || r.ran[m.Version] {
				continue
			}
			if covered[m.Version] {
				lacking = append(lacking, r.stop(m))
				break
			}
			if !stopped {
				stops = append(stops, r.stop(m))
				stopped = true
			}
		}
	}
	if len(lacking) > 0 {
		return sourceChoice{}, noCut{"a new baseline must cover each file that the newest baseline " + newest.Name + " covers:" + remedyOf(lacking)}
	}
	changes, err := gitLines(ctx, repo, "log", "--first-parent", "--format=%H %P", main, "--", migrationsPath)
	if err != nil {
		return sourceChoice{}, err
	}
	commit := main
	for _, change := range changes {
		commits := strings.Fields(change)
		versions, err := ordinaryVersions(ctx, repo, commits[0], baselines)
		if err != nil {
			return sourceChoice{}, err
		}
		if len(versions) <= len(covered) {
			break
		}
		if ranAll(ran, versions) {
			held := map[int]bool{}
			for _, v := range versions {
				held[v] = true
			}
			for v := range covered {
				if !held[v] {
					return sourceChoice{}, nothingGained(newest, stops)
				}
			}
			cut := 0
			for _, v := range versions {
				cut = max(cut, v)
			}
			return sourceChoice{commit: commit, cut: cut, files: len(versions), filesOfMain: filesOfMain, refused: refused}, nil
		}
		if len(commits) < 2 {
			break
		}
		commit = commits[1]
	}
	return sourceChoice{}, nothingGained(newest, stops)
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

func nothingGained(newest pgmigrate.Migration, stops []stop) noCut {
	if len(stops) == 0 {
		return noCut{"each database ran each file of main, and the newest baseline " + newest.Name + " covers them all, so there is no file to add"}
	}
	if newest.Baseline == nil {
		return noCut{"no commit of main holds only files that every database ran:" + remedyOf(stops)}
	}
	return noCut{fmt.Sprintf("a cut would cover no more files than the newest baseline %s, which covers %d:%s",
		newest.Name, len(newest.Baseline.Covers), remedyOf(stops))}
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

func ordinaryVersions(ctx context.Context, repo, commit string, baselines map[int]bool) ([]int, error) {
	names, err := gitLines(ctx, repo, "ls-tree", "--name-only", commit+":"+migrationsPath)
	if err != nil {
		return nil, err
	}
	var versions []int
	for _, name := range names {
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		number, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(number)
		if err != nil {
			return nil, fmt.Errorf("%s at %s has no version", name, commit)
		}
		if !baselines[version] {
			versions = append(versions, version)
		}
	}
	return versions, nil
}

func gitLines(ctx context.Context, repo string, args ...string) ([]string, error) {
	out, err := gitText(ctx, repo, args...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n"), nil
}

func gitText(ctx context.Context, repo string, args ...string) (string, error) {
	var stderr strings.Builder
	command := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
