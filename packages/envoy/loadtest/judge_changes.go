package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type namedChange struct {
	Name    string   `json:"name"`
	Link    string   `json:"link"`
	Commit  string   `json:"commit"`
	Summary string   `json:"summary"`
	Routes  []string `json:"routes"`
}

type heldChange struct {
	namedChange
	BuildCommit string `json:"build_commit"`
	Held        bool   `json:"held"`
}

func readNamedChanges(path string) ([]namedChange, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the named changes: %w", err)
	}
	var changes []namedChange
	if err := json.Unmarshal(b, &changes); err != nil {
		return nil, fmt.Errorf("%s is not a list of named changes: %w", path, err)
	}
	for i, c := range changes {
		name := cmp.Or(c.Name, fmt.Sprintf("entry %d", i+1))
		for _, f := range []struct{ field, value string }{{"name", c.Name}, {"link", c.Link}, {"commit", c.Commit}, {"summary", c.Summary}} {
			if f.value == "" {
				return nil, fmt.Errorf("%s: the named change %s has no %s", path, name, f.field)
			}
		}
		if len(c.Routes) == 0 {
			return nil, fmt.Errorf("%s: the named change %s names no route", path, name)
		}
		for _, r := range c.Routes {
			if method, pattern, ok := strings.Cut(r, " "); !ok || method == "" || !strings.HasPrefix(pattern, "/") {
				return nil, fmt.Errorf("%s: the named change %s's route %q is not a method and a pattern, as the report names a route (POST /api/v1/issues)", path, name, r)
			}
		}
	}
	return changes, nil
}

func namedChangesHeld(ctx context.Context, repo string, run reportRun, changes []namedChange) ([]heldChange, error) {
	return heldChanges(run, changes, func(c namedChange, build string) (bool, error) {
		var stderr strings.Builder
		cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", c.Commit, build)
		cmd.Dir, cmd.Stderr = repo, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if err == nil || errors.As(err, &exit) && exit.ExitCode() == 1 {
			return err == nil, nil
		}
		return false, fmt.Errorf("the named change %s: git merge-base --is-ancestor %s %s in %s: %v: %s",
			c.Name, c.Commit, build, cmp.Or(repo, "the current directory"), err, strings.TrimSpace(stderr.String()))
	})
}

func heldChanges(run reportRun, changes []namedChange, holds func(c namedChange, build string) (bool, error)) ([]heldChange, error) {
	build := run.ServerCommit
	var out []heldChange
	for _, c := range changes {
		if build == "" {
			why := ""
			if run.ServerCommitUnread != "" {
				why = ": " + run.ServerCommitUnread
			}
			return nil, fmt.Errorf("the named change %s: the run names no Dispatch build commit (judge-input.json's run.server_commit) to read its commit %s against%s", c.Name, c.Commit, why)
		}
		held, err := holds(c, build)
		if err != nil {
			return nil, err
		}
		out = append(out, heldChange{namedChange: c, BuildCommit: build, Held: held})
	}
	return out, nil
}

func (c heldChange) lacked() string {
	return fmt.Sprintf("the build's commit lacks %s (%s): %s", c.Name, c.Link, c.Summary)
}

func (c heldChange) touches(keep func(map[string]string) bool) bool {
	for _, r := range c.Routes {
		method, pattern, _ := strings.Cut(r, " ")
		if keep(map[string]string{"method": method, "route": pattern}) {
			return true
		}
	}
	return false
}

func withLackedChanges(measures []measure, changes []heldChange) []measure {
	for i := range measures {
		keep := lineSeriesOf(measures[i].ID)
		if keep == nil {
			continue
		}
		reasons := []string{measures[i].Reason}
		for _, c := range changes {
			if !c.Held && c.touches(keep) {
				reasons = append(reasons, c.lacked())
			}
		}
		measures[i].Reason = joinReasons(reasons...)
	}
	return measures
}

func lineSeriesOf(id string) func(map[string]string) bool {
	switch id {
	case measureResultsP95, measureResultsP99, measureResults5xx, measureResultsPerRead:
		return keepResults
	case measureDeployP95, measureDeployP99:
		return keepDeploys
	}
	if rest, ok := strings.CutPrefix(id, "series.agreement."); ok {
		return keepFamily(routeFamily(strings.TrimSuffix(rest, ".p95")))
	}
	if rest, ok := strings.CutPrefix(id, "family."); ok {
		if family, rest, ok := strings.Cut(rest, "."); ok {
			kind, _, _ := strings.Cut(rest, ".")
			return keepClass(routeClass{Family: routeFamily(family), Kind: routeKind(kind)})
		}
	}
	for _, prefix := range []string{"route.", "results.route."} {
		rest, ok := strings.CutPrefix(id, prefix)
		if !ok {
			continue
		}
		if dot := strings.LastIndex(rest, "."); dot > 0 {
			if method, pattern, ok := strings.Cut(rest[:dot], " "); ok {
				return keepRoute(method, pattern)
			}
		}
	}
	return nil
}

func renderNamedChangesMarkdown(b *strings.Builder, changes []heldChange) {
	if len(changes) == 0 {
		return
	}
	fmt.Fprint(b, "Named changes, each held or lacked by git merge-base --is-ancestor of its commit and the build's:\n\n")
	for _, c := range changes {
		if c.Held {
			fmt.Fprintf(b, "- %s (%s), commit %s: the build's commit %s holds it.\n", c.Name, c.Link, c.Commit, c.BuildCommit)
			continue
		}
		fmt.Fprintf(b, "- %s (%s), commit %s: the build's commit %s lacks it, so each line of its routes (%s) and of their families says so: %s\n",
			c.Name, c.Link, c.Commit, c.BuildCommit, strings.Join(c.Routes, ", "), c.Summary)
	}
	fmt.Fprintln(b)
}
