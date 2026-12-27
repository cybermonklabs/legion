//go:build ignore

package main

import (
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

type extensionOf struct {
	from     goBuild
	bringers []string
}

type extendedRoots struct {
	roots      map[string]string
	only       map[string]bool
	undeclared map[string][]undeclaredNames
}

type undeclaredNames struct {
	from *listing
	dir  string
	errs []string
}

func extensible(builds map[goBuild]map[string][]string, build goBuild, dir string) bool {
	set := strings.Split(build.tags, ",")
	for other, dirs := range builds {
		if other.tags == "" || len(dirs[dir]) == 0 {
			continue
		}
		for _, tag := range strings.Split(other.tags, ",") {
			if !slices.Contains(set, tag) {
				return true
			}
		}
	}
	return false
}

func goToolSkips(mod module, file string) bool {
	rel := file
	if mod.dir != "." {
		rel = strings.TrimPrefix(file, mod.dir+"/")
	}
	return slices.ContainsFunc(strings.Split(rel, "/"), func(e string) bool {
		return e == "testdata" || e == "vendor" || strings.HasPrefix(e, ".") || strings.HasPrefix(e, "_")
	})
}

func (r *runner) extend(l *listing, roots map[string]string, only map[string]bool, selected map[string]string, unmade map[string]bool, extended map[goBuild]*extendedRoots) {
	started := time.Now()
	activity := r.activity("typecheck", l.where(), len(roots))
	defer activity.end()
	checked := 0
	for _, dir := range slices.Sorted(maps.Keys(roots)) {
		importPath := roots[dir]
		build, why, unresolved, bringers, ok := l.extension(importPath)
		checked++
		activity.advance(checked)
		if _, kept := selected[dir]; !ok && !unmade[dir] && (kept || !l.testsReadCleanly(importPath)) {
			continue
		}
		if ok {
			r.progress("extension %s: %s is read in %s, as %s", l.where(), dir, build, why)
			if extended[build] == nil {
				extended[build] = &extendedRoots{roots: map[string]string{}, only: map[string]bool{}, undeclared: map[string][]undeclaredNames{}}
			}
			extended[build].roots[dir] = importPath
			if r.extendedFrom == nil {
				r.extendedFrom = map[module]map[goBuild]map[string][]extensionOf{}
			}
			if r.extendedFrom[l.mod] == nil {
				r.extendedFrom[l.mod] = map[goBuild]map[string][]extensionOf{}
			}
			if r.extendedFrom[l.mod][build] == nil {
				r.extendedFrom[l.mod][build] = map[string][]extensionOf{}
			}
			ext := extensionOf{from: l.build}
			for _, file := range bringers {
				ext.bringers = append(ext.bringers, path.Join(dir, file))
			}
			r.extendedFrom[l.mod][build][dir] = append(r.extendedFrom[l.mod][build][dir], ext)
			if len(unresolved) > 0 {
				extended[build].undeclared[dir] = append(extended[build].undeclared[dir], undeclaredNames{from: l, dir: dir, errs: unresolved})
			}
		}
		for file := range only {
			if path.Dir(file) == dir {
				if ok {
					extended[build].only[file] = true
				}
				delete(only, file)
			}
		}
		delete(roots, dir)
		l.drop(importPath)
	}
	r.lap("type check", started)
}

func (r *runner) inventoryExtended(mod module, build goBuild, ext *extendedRoots, selected map[string]string) []testEntry {
	linked, unmade := r.linking(r.linkingRun(mod, build, "rdeps-extended", slices.Sorted(maps.Values(ext.roots))...))
	roots, only := map[string]string{}, map[string]bool{}
	var undeclared []undeclaredNames
	for _, dir := range slices.Sorted(maps.Keys(ext.roots)) {
		_, declared := selected[dir]
		_, links := linked[dir]
		if unmade[dir] || !declared && !links {
			continue
		}
		roots[dir] = ext.roots[dir]
		undeclared = append(undeclared, ext.undeclared[dir]...)
		for file := range ext.only {
			if path.Dir(file) == dir {
				only[file] = true
			}
		}
	}
	if len(roots) == 0 {
		return nil
	}
	l := r.list(r.listRun(mod, build, "deps-extended", slices.Sorted(maps.Values(roots))))
	l.undeclared = undeclared
	return r.inventoryOf(l, roots, only)
}

func inOrder[V any](builds map[goBuild]V) []goBuild {
	return slices.SortedFunc(maps.Keys(builds), func(a, b goBuild) int { return strings.Compare(a.String(), b.String()) })
}

func (r *runner) testFileBuilds() map[module]map[goBuild]map[string][]string {
	out := map[module]map[goBuild]map[string][]string{}
	for _, file := range r.tree.sources {
		mod, build, ok := r.declaredBuild(file)
		if !ok {
			continue
		}
		dir := path.Dir(file)
		if out[mod] == nil {
			out[mod] = map[goBuild]map[string][]string{}
		}
		if out[mod][build] == nil {
			out[mod][build] = map[string][]string{}
		}
		out[mod][build][dir] = append(out[mod][build][dir], file)
	}
	return out
}

func (r *runner) declaredBuild(file string) (module, goBuild, bool) {
	if !strings.HasSuffix(file, "_test.go") {
		return module{}, goBuild{}, false
	}
	mod, ok := r.moduleOf(path.Dir(file))
	if !ok || goToolSkips(mod, file) {
		return module{}, goBuild{}, false
	}
	fb, err := r.readFileBuild(mod, filepath.Join(r.headTree, filepath.FromSlash(file)), file)
	if err != nil || fb.ignore || !fb.ok || fb.build == (goBuild{}) {
		return module{}, goBuild{}, false
	}
	return mod, fb.build, true
}

func (r *runner) linkingRun(mod module, build goBuild, step string, patterns ...string) *goRun {
	return r.goListRun(mod, build, step, []string{"-deps", "-test"}, "ImportPath,Dir,Deps,Error,DepsErrors", patterns)
}

func (r *runner) goListRun(mod module, build goBuild, step string, flags []string, fields string, patterns []string) *goRun {
	run := &goRun{mod: mod, build: build, step: step, env: append([]string{r.goWork(mod)}, build.env()...), args: append([]string{"list", "-e"}, flags...)}
	if slices.Contains(strings.Split(build.tags, ","), "odatrace") {
		prepared := r.forcedOrder(mod)
		if prepared.problem != "" {
			run.problem = prepared.problem
			return run
		}
		run.env = append(run.env, prepared.env...)
		run.args = append(run.args, prepared.flags...)
	}
	if build.tags != "" {
		run.args = append(run.args, "-tags="+build.tags)
	}
	run.args = append(append(run.args, "-json="+fields), patterns...)
	return run
}

type buildRoots struct {
	build            goBuild
	linking, listing *goRun
	roots            map[string]string
	only, excluded   map[string]bool
}

type moduleRoots struct {
	linking, listing *goRun
	roots, selected  map[string]string
	builds           []*buildRoots
}

func (r *runner) planListings(fileBuilds map[module]map[goBuild]map[string][]string, changedRoots map[module]map[string]string) (map[module]*moduleRoots, func()) {
	started := time.Now()
	planned := map[module]*moduleRoots{}
	var linking, listing []*goRun
	for _, mod := range r.tree.modules {
		plan := &moduleRoots{linking: r.linkingRun(mod, goBuild{}, "rdeps", "./...")}
		planned[mod], linking = plan, append(linking, plan.linking)
		for _, build := range inOrder(fileBuilds[mod]) {
			b := &buildRoots{build: build, linking: r.linkingRun(mod, build, "rdeps", "./..."), roots: map[string]string{}, only: map[string]bool{}}
			plan.builds = append(plan.builds, b)
			if b.linking.problem == "" {
				linking = append(linking, b.linking)
			}
		}
	}
	r.lap("selection", started)
	defer r.runAhead(linking, runtime.GOMAXPROCS(0))()
	for _, mod := range r.tree.modules {
		plan := planned[mod]
		plan.roots, _ = r.linking(plan.linking)
		plan.selected = maps.Clone(plan.roots)
		maps.Copy(plan.roots, changedRoots[mod])
		if len(plan.roots) > 0 {
			plan.listing = r.listRun(mod, goBuild{}, "deps", slices.Sorted(maps.Values(plan.roots)))
			listing = append(listing, plan.listing)
		}
		for _, b := range plan.builds {
			var picked map[string]string
			picked, b.excluded = r.linking(b.linking)
			maps.Copy(plan.selected, picked)
		}
		for _, b := range plan.builds {
			for dir, files := range fileBuilds[mod][b.build] {
				if _, ok := plan.selected[dir]; !ok && !extensible(fileBuilds[mod], b.build, dir) {
					continue
				}
				b.roots[dir] = importPathOf(mod, dir)
				for _, file := range files {
					b.only[file] = true
				}
			}
			if len(b.roots) > 0 {
				b.listing = r.listRun(mod, b.build, "deps", slices.Sorted(maps.Values(b.roots)))
				if b.listing.problem == "" {
					listing = append(listing, b.listing)
				}
			}
		}
	}
	return planned, r.runAhead(listing, 1)
}

func (r *runner) linking(run *goRun) (map[string]string, map[string]bool) {
	started := time.Now()
	mod, build := run.mod, run.build
	picked, excluded := map[string]string{}, map[string]bool{}
	where := buildWhere(mod, build)
	activity := r.activity("selection", where, 0)
	defer activity.end()
	if run.problem != "" {
		r.incompleteAt(where, run.problem)
		r.progress("selection %s: not run, as its workspace is not ready, in %s", where, r.lap("selection", started))
		return picked, excluded
	}
	prefix := build.logPrefix(run.step)
	stdout, exit := r.output(run)
	if exit != 0 {
		r.incompleteAt(where, fmt.Sprintf("go list -deps -test, which selects the tests, exited %d (logs/%s)", exit, r.logName(prefix, mod, "err")))
	}
	pkgs := map[string]*listedPkg{}
	if err := readListed(stdout, func(pkg *listedPkg) { pkgs[pkg.ImportPath] = pkg }); err != nil {
		r.incompleteAt(where, fmt.Sprintf("go list wrote output that is no JSON stream (logs/%s): %v", r.logName(prefix, mod, "out"), err))
	}
	dirOf := func(id string) (string, bool) { return r.treeDir(pkgs[id]) }
	binaries := 0
	for _, id := range slices.Sorted(maps.Keys(pkgs)) {
		importPath, isBinary := strings.CutSuffix(id, ".test")
		if !isBinary || strings.Contains(id, " ") {
			continue
		}
		binaries++
		activity.advance(binaries)
		main := pkgs[id]
		if build.excludesBinary(main) {
			if dir, inTree := r.treeDir(main); inTree {
				excluded[dir] = true
			}
			continue
		}
		dir, inTree := r.treeDir(main)
		links := len(r.changedIn(main, dirOf)) > 0
		var errs []string
		if main.Error != nil {
			errs = append(errs, main.Error.Err)
		}
		for _, e := range main.DepsErrors {
			errs = append(errs, e.Err)
		}
		switch {
		case links && inTree:
			picked[dir] = importPath
		case len(errs) > 0:
			r.incompleteAt(where, fmt.Sprintf("go list cannot tell whether %s links a changed package: %s", id, strings.Join(errs, "; ")))
		}
	}
	r.progress("selection %s: %s, %d linking a changed package, in %s", where, count(binaries, "test binary", "test binaries"), len(picked), r.lap("selection", started))
	return picked, excluded
}
