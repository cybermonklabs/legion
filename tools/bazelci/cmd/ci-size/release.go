package main

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

// The reviewed lists. A reviewer reads each entry and its reason.

var releaseWorkflows = []string{".github/workflows/release.yaml", ".github/workflows/release-envoy-infra.yaml",
	".github/workflows/release-envoy-listener.yaml"}

// releaseChecked are the files that a release workflow runs and that pull-request or merge-group
// steps run only to test release code: a purpose, which no rule over the files can read. An entry
// that is tracked and that no release workflow runs fails the count.
var releaseChecked = map[string]string{
	".github/scripts/release-push.sh": "ci-job-test.yaml runs `fold-check` and ci-job-lint.yaml `fold-orphans` on the changelog " +
		"fragments that the release folds; ci-job-claude-envoy.yaml runs `extract-built` to pack " +
		"the build as the release packs it",
	".github/scripts/release-build-legion.sh": "ci-job-lint.yaml runs check-legion-release-paths.sh, which runs its list, modules and env " +
		"modes to check the release's version paths, and go-release-notices.sh, which runs its link " +
		"mode to check that each release archive's notices can be written",
	".github/go-release-targets.json": "ci-job-envoy-go-build.yaml packs the release's archives for each target it lists",
}

// thirdPartyOwners are the owners whose actions, pinned by a full SHA, are not CI code of this
// repository; each names the variables its actions set for their own tools, under which a path
// names no file.
var thirdPartyOwners = map[string]struct {
	reason    string
	variables []string
}{
	"actions": {reason: "GitHub's own actions: checkout, setup-go, cache, upload-artifact and download-artifact"},
	"docker":  {reason: "Docker's login, setup-buildx and build-push actions of the image workflows"},
	"oven-sh": {reason: "setup-bun, the Bun installer that setup-bun's action wraps"},
	"dorny":   {reason: "paths-filter, which 6fe28d84's workflows pinned by SHA"},
	"github": {reason: "codeql-action, whose init sets CODEQL_EXTRACTOR_GO_ROOT for its Go extractor",
		variables: []string{"CODEQL_EXTRACTOR_GO_ROOT"}},
}

// sharedRunners are the scripts that the test macros give every test target: plumbing that counts
// only where a step runs it.
var sharedRunners = []string{"bazel/sh/harness.sh", "bazel/sh/checkout.sh", "bazel/sh/deadline.sh",
	"bazel/tools/with-tools.sh", ".github/scripts/with-legion-base.sh", "bazel/bun/runner.sh",
	"bazel/sh/python-unittest.sh"}

var fullSHA = regexp.MustCompile(`@[0-9a-f]{40}$`)

// otherCode reads a use of another repository's code: "" where it counts nothing (a listed
// owner's action pinned by its full SHA), else why the count cannot read it.
func otherCode(u ciruns.Use) string {
	owner, _, _ := strings.Cut(u.Ref, "/")
	if strings.HasPrefix(u.Ref, "docker://") {
		return "a container action the count cannot read"
	}
	if _, listed := thirdPartyOwners[owner]; listed && !u.Workflow && fullSHA.MatchString(u.Ref) {
		return ""
	}
	if !fullSHA.MatchString(u.Ref) {
		return "code of another repository pinned by a branch or a tag"
	}
	return "code of another repository, which the count cannot read: no fetched copy at its pinned commit"
}

func testsOf(g *ciruns.Graph, f string) []string {
	d, base := path.Dir(f), path.Base(f)
	stem, _, _ := strings.Cut(base, ".")
	var out []string
	for _, x := range g.Files {
		if path.Dir(x) == d && x != f && (strings.HasPrefix(path.Base(x), stem+".test.") || strings.HasPrefix(path.Base(x), stem+"_test.")) {
			out = append(out, x)
		}
	}
	return out
}

var runBy = regexp.MustCompile(`^run by (\S+)$`)

// releaseCode gives each release file with its clause, the files that release and pull-request
// steps share, and each tracked releaseChecked entry that no release workflow runs.
func releaseCode(g *ciruns.Graph, prRuns map[string]string, found map[string]*ciruns.Reached) (release, shared map[string]string, unchecked []string) {
	release = map[string]string{}
	for _, r := range releaseWorkflows {
		if g.Tracked[r] {
			release[r] = "(1) release workflow"
		}
	}
	relRuns := map[string]string{}
	for _, r := range releaseWorkflows {
		if !g.Tracked[r] {
			continue
		}
		for f, src := range g.Runs(r, nil) {
			if _, ok := relRuns[f]; strings.HasPrefix(f, ".github/") && !ok {
				relRuns[f] = src
			}
		}
	}
	for _, f := range sortedMap(relRuns) {
		src := relRuns[f]
		if _, ok := release[f]; ok {
			continue
		}
		_, pr := prRuns[f]
		if _, ran := found[f]; !pr && !ran {
			release[f] = "(2) " + src + " runs it, no pull-request step does"
		} else if why, ok := releaseChecked[f]; ok {
			release[f] = "(3) " + src + " runs it; pull-request steps run it only to test it: " + why
		}
	}
	for f := range releaseChecked {
		if _, ok := relRuns[f]; g.Tracked[f] && !ok {
			unchecked = append(unchecked, f)
		}
	}
	sort.Strings(unchecked)
	for changed := true; changed; {
		changed = false
		for _, f := range sortedMap(relRuns) {
			_, rel := release[f]
			_, pr := prRuns[f]
			if rel || pr || found[f] == nil {
				continue
			}
			if m := runBy.FindStringSubmatch(found[f].Reason()); m != nil {
				if _, ok := release[m[1]]; ok {
					release[f] = "(3) " + relRuns[f] + " runs it; pull-request steps reach it only through " + m[1]
					changed = true
				}
			}
		}
	}
	for _, f := range sortedMap(release) {
		for _, t := range testsOf(g, f) {
			if _, ok := release[t]; !ok {
				release[t] = "(3) test of " + f
			}
		}
	}
	shared = map[string]string{}
	for f := range relRuns {
		if _, rel := release[f]; rel {
			continue
		}
		if src, ok := prRuns[f]; ok {
			shared[f] = src
		} else if r, ok := found[f]; ok {
			shared[f] = r.Reason()
		}
	}
	return release, shared, unchecked
}

func sortedMap[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// inventory is bazel/test-inventory.sh's test-file patterns: its two include regexes, read from
// the `grep -E` literals of its go_tests= and other_tests= lines, and its EXCLUDED patterns, whose
// * crosses /.
type inventory struct {
	include  []*regexp.Regexp
	excluded []*regexp.Regexp
}

var (
	inventoryGrep = regexp.MustCompile(`(?m)^(go_tests|other_tests)=\$\(grep -E '([^']*)'`)
	excludedBlock = regexp.MustCompile(`(?ms)^EXCLUDED='\n(.*?)^'`)
)

const inventoryPath = "bazel/test-inventory.sh"

// readInventory reads the tree's test inventory; nil where the tree has none.
func readInventory(g *ciruns.Graph) (*inventory, error) {
	if !g.Tracked[inventoryPath] {
		return nil, nil
	}
	text := g.Text(inventoryPath)
	inv := &inventory{}
	names := map[string]bool{}
	for _, m := range inventoryGrep.FindAllStringSubmatch(text, -1) {
		rx, err := regexp.Compile(m[2])
		if err != nil {
			return nil, refuse("%s: the %s pattern %q does not compile: %v", inventoryPath, m[1], m[2], err)
		}
		names[m[1]] = true
		inv.include = append(inv.include, rx)
	}
	block := excludedBlock.FindStringSubmatch(text)
	if !names["go_tests"] || !names["other_tests"] || block == nil {
		return nil, refuse("%s holds no readable go_tests= and other_tests= grep -E patterns and EXCLUDED block, so the count cannot tell its tests", inventoryPath)
	}
	for _, line := range strings.Split(block[1], "\n") {
		pattern, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if pattern == "" {
			continue
		}
		var b strings.Builder
		b.WriteString("^")
		for _, c := range pattern {
			switch c {
			case '*':
				b.WriteString(".*")
			case '?':
				b.WriteString(".")
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		b.WriteString("$")
		inv.excluded = append(inv.excluded, regexp.MustCompile(b.String()))
	}
	return inv, nil
}

// test says whether a path is a test file that bazel test selects: it matches an include pattern
// and no EXCLUDED pattern.
func (inv *inventory) test(p string) bool {
	if inv == nil {
		return false
	}
	hit := false
	for _, rx := range inv.include {
		if rx.MatchString(p) {
			hit = true
		}
	}
	if !hit {
		return false
	}
	for _, rx := range inv.excluded {
		if rx.MatchString(p) {
			return false
		}
	}
	return true
}
