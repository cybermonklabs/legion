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

// namedChange is one entry of loadgen judge's -named-changes file: a change to Dispatch the run's
// build may lack, by its name and link, the commit that holds it (its merge commit, or its branch
// head before it merges), what it changes in one sentence, and the routes it touches as the report
// names them ("POST /api/v1/issues"). git decides whether the build holds it, never the file, so a
// report of a build that lacks it says so on each line whose numbers lack its cost.
type namedChange struct {
	Name    string   `json:"name"`
	Link    string   `json:"link"`
	Commit  string   `json:"commit"`
	Summary string   `json:"summary"`
	Routes  []string `json:"routes"`
}

// heldChange is a named change, the commit of the run's Dispatch build, and whether that build
// holds the change.
type heldChange struct {
	namedChange
	BuildCommit string `json:"build_commit"`
	Held        bool   `json:"held"`
}

// readNamedChanges reads a -named-changes file: a list of named changes, each with a name, a link,
// a commit, a summary and at least one route of a method and a pattern.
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

// namedChangesHeld is whether the Dispatch build of run's server commit holds each change: git
// merge-base --is-ancestor of the change's commit and that commit, run in repo ("" for the current
// directory), exits 0 where it holds the change and 1 where it does not. Any other outcome (a
// commit git does not know, a directory in no repository) or a run with no server commit is an
// error naming the change and git's words, or why the run names no server commit: a change read as
// held or lacked without git's answer would put the wrong reason on the report's lines.
func namedChangesHeld(ctx context.Context, repo string, run reportRun, changes []namedChange) ([]heldChange, error) {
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
		var stderr strings.Builder
		cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", c.Commit, build)
		cmd.Dir, cmd.Stderr = repo, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
			out = append(out, heldChange{namedChange: c, BuildCommit: build, Held: true})
		case errors.As(err, &exit) && exit.ExitCode() == 1:
			out = append(out, heldChange{namedChange: c, BuildCommit: build})
		default:
			return nil, fmt.Errorf("the named change %s: git merge-base --is-ancestor %s %s in %s: %v: %s",
				c.Name, c.Commit, build, cmp.Or(repo, "the current directory"), err, strings.TrimSpace(stderr.String()))
		}
	}
	return out, nil
}

// lacked is what each line over a route of the change says where the build lacks it.
func (c heldChange) lacked() string {
	return fmt.Sprintf("the build's commit lacks %s (%s): %s", c.Name, c.Link, c.Summary)
}

// touches is whether keep, the filter of a line's series, accepts a route of the change.
func (c heldChange) touches(keep func(map[string]string) bool) bool {
	for _, r := range c.Routes {
		method, pattern, _ := strings.Cut(r, " ")
		if keep(map[string]string{"method": method, "route": pattern}) {
			return true
		}
	}
	return false
}

// withLackedChanges is measures with the reason of each route and family line over a route of a
// change the build lacks saying so, after any reason the line gave.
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

// lineSeriesOf is the filter of the series a route or family line is over, read from its id: one
// route's (measureRouteIDFormat, resultsRouteIDFormat), a family and kind's (measureFamilyIDFormat),
// a family's (measureAgreementFormat), and the results and deploy families'; nil for a line over no
// route or over every route.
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

// renderNamedChangesMarkdown appends the named changes the run was judged against, each with its
// commit, the build's commit and whether the build holds it; nothing for a run judged against none.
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
