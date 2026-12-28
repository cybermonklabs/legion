package mergebot_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

// Each tester's staging refs against the repository's own ci.yaml: a push under the GitHub tester's
// prefix starts a run of ci.yaml, and a push under the build service's or the shadow's starts none.
// The case ci_widened is the control: the same reading of a ci.yaml whose push trigger takes every
// automation/ branch starts a run on the build service's refs.
func TestMergeBotStagingRefOfEachTesterAndCI(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", ".github", "workflows", "ci.yaml"))
	if err != nil {
		t.Fatalf("read the repository's ci.yaml (the test's data names //:workflows): %v", err)
	}
	widened := strings.Replace(string(text), "branches: ['automation/merge-bot/**']", "branches: ['automation/**']", 1)
	if widened == string(text) {
		t.Fatal("the repository's ci.yaml holds no push trigger branches: ['automation/merge-bot/**'] to widen")
	}
	staging := uuid.Must(uuid.NewV7()).String()
	for _, tc := range []struct {
		name, workflow, prefix string
		runs                   bool
	}{
		{"github_starts_ci", string(text), conflicts.GitHubStagingRefs, true},
		{"build_starts_no_ci", string(text), conflicts.BuildStagingRefs, false},
		{"shadow_starts_no_ci", string(text), conflicts.ShadowStagingRefs, false},
		{"ci_widened", widened, conflicts.BuildStagingRefs, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for n := 1; n <= 2; n++ {
				ref := conflicts.StagingRef(tc.prefix, staging, n)
				runs, err := pushStartsRun(tc.workflow, ref)
				if err != nil || runs != tc.runs {
					t.Fatalf("a push to %s starts a run of ci.yaml: %t, %v; want %t", ref, runs, err, tc.runs)
				}
			}
		})
	}
}

// Every workflow of the repository against each tester's refs and the shadow's: a push to the
// build service's or the shadow's prefix starts none of them, and a push to the GitHub tester's
// prefix starts ci.yaml alone, which also shows the walk read the workflows it judged.
func TestMergeBotStagingRefOfEachTesterAndEveryWorkflow(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "..", "..", "..", ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list the repository's workflows (the test's data names //:workflows): %v", err)
	}
	staging := uuid.Must(uuid.NewV7()).String()
	var read, startedByGitHub []string
	for _, entry := range entries {
		name := entry.Name()
		if ext := filepath.Ext(name); ext != ".yaml" && ext != ".yml" {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, name)
		for _, prefix := range []string{conflicts.BuildStagingRefs, conflicts.ShadowStagingRefs} {
			ref := conflicts.StagingRef(prefix, staging, 1)
			if runs, err := pushStartsRun(string(text), ref); err != nil || runs {
				t.Errorf("%s: a push to %s starts a run: %t, %v; want no run", name, ref, runs, err)
			}
		}
		runs, err := pushStartsRun(string(text), conflicts.StagingRef(conflicts.GitHubStagingRefs, staging, 1))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if runs {
			startedByGitHub = append(startedByGitHub, name)
		}
	}
	if !slices.Contains(read, "ci.yaml") {
		t.Fatalf("read workflows %v; want ci.yaml among them", read)
	}
	if !slices.Equal(startedByGitHub, []string{"ci.yaml"}) {
		t.Fatalf("workflows a push of the GitHub tester starts = %v, want [ci.yaml] (read %d: %v)", startedByGitHub, len(read), read)
	}
}

// pushStartsRun is the reading above: whether a push to branch starts a run of the workflow, by
// GitHub's push filters (docs.github.com, "Workflow syntax for GitHub Actions",
// on.push.<branches|tags|branches-ignore|tags-ignore> and "Filter pattern cheat sheet"). A filter it
// cannot judge is an error, never an answer.
func TestMergeBotStagingRefPushFilterReadsAsGitHub(t *testing.T) {
	t.Parallel()
	const build = "automation/merge-bot-build/019b0420-1234-7123-8123-123456789abc/1"
	on := func(push string) string { return "on:\n  pull_request:\n  push:\n" + push + "jobs: {}\n" }
	for _, tc := range []struct {
		name, workflow string
		runs           bool
		fault          string
	}{
		{"every_push", "on: push\n", true, ""},
		{"push_in_a_list", "on: [pull_request, push]\n", true, ""},
		{"push_with_no_filter", on(""), true, ""},
		{"every_automation_branch", on("    branches: ['automation/**']\n"), true, ""},
		{"a_star_takes_the_dash", on("    branches: ['automation/merge-bot*/**']\n"), true, ""},
		{"staging_branches", on("    branches: ['automation/merge-bot/**']\n"), false, ""},
		{"negated_last", on("    branches: ['automation/**', '!automation/merge-bot-build/**']\n"), false, ""},
		{"negated_then_included", on("    branches: ['!automation/merge-bot-build/**', 'automation/**']\n"), true, ""},
		{"ignoring_main", on("    branches-ignore: [main]\n"), true, ""},
		{"ignoring_the_build_service", on("    branches-ignore: ['automation/merge-bot-build/**']\n"), false, ""},
		{"tags_alone", on("    tags: ['v*']\n"), false, ""},
		{"no_push", "on: [pull_request]\n", false, ""},
		{"path_filter", on("    paths: ['docs/**']\n"), false, "depends on the files"},
		{"path_filter_on_main_only", on("    branches: [main]\n    paths: ['docs/**']\n"), false, ""},
		{"path_filter_on_every_branch", on("    branches: ['**']\n    paths: ['docs/**']\n"), false, "depends on the files"},
		{"push_by_anchor", "x-push: &push {branches: ['automation/**']}\non:\n  push: *push\n", true, ""},
		{"unjudged_pattern", on("    branches: ['automation/merge-bot?/**']\n"), false, "does not judge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs, err := pushStartsRun(tc.workflow, build)
			if tc.fault != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fault) {
					t.Fatalf("pushStartsRun = %t, %v; want an error naming %q", runs, err, tc.fault)
				}
				return
			}
			if err != nil || runs != tc.runs {
				t.Fatalf("pushStartsRun = %t, %v; want %t", runs, err, tc.runs)
			}
		})
	}
}

func pushStartsRun(workflow, branch string) (bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(workflow), &doc); err != nil {
		return false, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return false, errors.New("the workflow is not a mapping")
	}
	on, ok := mappingValue(doc.Content[0], "on")
	if !ok {
		return false, errors.New("the workflow has no on:")
	}
	if on.Kind == yaml.AliasNode {
		on = on.Alias
	}
	var push *yaml.Node
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == "push", nil
	case yaml.SequenceNode:
		for _, event := range on.Content {
			if event.Value == "push" {
				return true, nil
			}
		}
		return false, nil
	case yaml.MappingNode:
		if push, ok = mappingValue(on, "push"); !ok {
			return false, nil
		}
	default:
		return false, fmt.Errorf("on: is of YAML kind %d", on.Kind)
	}
	if push.Kind == yaml.AliasNode {
		push = push.Alias
	}
	if push.Kind == yaml.ScalarNode && push.Tag == "!!null" {
		return true, nil
	}
	if push.Kind != yaml.MappingNode {
		return false, fmt.Errorf("on.push is of YAML kind %d", push.Kind)
	}
	filters := map[string][]string{}
	var paths string
	for i := 0; i+1 < len(push.Content); i += 2 {
		switch key := push.Content[i].Value; key {
		case "branches", "branches-ignore", "tags", "tags-ignore":
			var patterns []string
			if err := push.Content[i+1].Decode(&patterns); err != nil {
				return false, fmt.Errorf("on.push.%s: %w", key, err)
			}
			filters[key] = patterns
		case "paths", "paths-ignore":
			paths = key
		default:
			return false, fmt.Errorf("on.push.%s is a filter that this reading does not judge", key)
		}
	}
	runs, err := branchFilterRuns(filters, branch)
	if err != nil || !runs {
		return false, err
	}
	if paths != "" {
		return false, fmt.Errorf("on.push.%s: whether a push runs depends on the files that it changes", paths)
	}
	return true, nil
}

func branchFilterRuns(filters map[string][]string, branch string) (bool, error) {
	branches, include := filters["branches"]
	ignore, exclude := filters["branches-ignore"]
	_, tags := filters["tags"]
	_, ignoreTags := filters["tags-ignore"]
	switch {
	case include && exclude:
		return false, errors.New("on.push holds both branches and branches-ignore, which GitHub refuses")
	case include:
		return filterMatches(branches, branch)
	case exclude:
		matched, err := filterMatches(ignore, branch)
		return !matched, err
	default:
		return !tags && !ignoreTags, nil
	}
}

// The rows of GitHub's "Filter pattern cheat sheet" (docs.github.com, "Workflow syntax for GitHub
// Actions"), branch and path tables, with each example match it lists. A name the row's text says
// it does not match is a non-match. A row that uses a character this reading does not model is
// refused, never judged.
func TestMergeBotStagingRefFilterPatternReadsGitHubsExamples(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern        string
		match, nomatch []string
	}{
		{"feature/*", []string{"feature/my-branch", "feature/your-branch"}, []string{"feature/mona/the/octocat"}},
		{"feature/**", []string{"feature/beta-a/my-branch", "feature/your-branch", "feature/mona/the/octocat"}, []string{"features/x"}},
		{"main", []string{"main"}, []string{"main/x", "mains"}},
		{"releases/mona-the-octocat", []string{"releases/mona-the-octocat"}, nil},
		{"*", []string{"main", "releases", "README.md", "server.rb"}, []string{"releases/10"}},
		{"**", []string{"all/the/branches", "every/tag", "all/the/files.md"}, nil},
		{"*feature", []string{"mona-feature", "feature", "ver-10-feature"}, []string{"a/feature"}},
		{"v2*", []string{"v2", "v2.0", "v2.9"}, []string{"v1.0"}},
		{"*.js", []string{"app.js", "index.js"}, []string{"js/index.js"}},
		{"**.js", []string{"index.js", "js/index.js", "src/js/app.js"}, nil},
		{"docs/*", []string{"docs/README.md", "docs/file.txt"}, []string{"docs/mona/octocat.txt"}},
		{"docs/**", []string{"docs/README.md", "docs/mona/octocat.txt"}, nil},
		{"docs/**/*.md", []string{"docs/README.md", "docs/mona/hello-world.md", "docs/a/markdown/file.md"}, []string{"docs/a/file.txt"}},
		{"**/docs/**", []string{"docs/hello.md", "dir/docs/my-file.txt", "space/docs/plan/space.doc"}, []string{"mydocs/x"}},
		{"**/README.md", []string{"README.md", "js/README.md"}, []string{"js/NOTREADME.md"}},
		{"**/*src/**", []string{"a/src/app.js", "my-src/code/js/app.js"}, nil},
		{"**/*-post.md", []string{"my-post.md", "path/their-post.md"}, nil},
		{"**/migrate-*.sql", []string{"migrate-10909.sql", "db/migrate-v1.0.sql", "db/sept/migrate-v1.sql"}, nil},
		{"releases/**-alpha", []string{"releases/beta/3-alpha", "releases/10-alpha"}, []string{"releases/10"}},
		{"automation/merge-bot/**", []string{"automation/merge-bot/x/1"}, []string{"automation/merge-bot-build/x/1", "automation/merge-bot-shadow/x/1", "automation/merge-bot"}},
	} {
		rule, err := filterPattern(tc.pattern)
		if err != nil {
			t.Fatalf("filterPattern(%q): %v", tc.pattern, err)
		}
		for _, name := range tc.match {
			if !rule.MatchString(name) {
				t.Errorf("pattern %q does not match %q (%s), and GitHub's cheat sheet says it does", tc.pattern, name, rule)
			}
		}
		for _, name := range tc.nomatch {
			if rule.MatchString(name) {
				t.Errorf("pattern %q matches %q (%s)", tc.pattern, name, rule)
			}
		}
	}
	for _, pattern := range []string{"v[12].[0-9]+.[0-9]+", "*.jsx?", "release/v[0-9].[0-9]"} {
		if rule, err := filterPattern(pattern); err == nil || !strings.Contains(err.Error(), "does not judge") {
			t.Errorf("filterPattern(%q) = %v, %v; want the reading to refuse it", pattern, rule, err)
		}
	}
}

func filterMatches(patterns []string, branch string) (bool, error) {
	matched := false
	for _, pattern := range patterns {
		negated := strings.HasPrefix(pattern, "!")
		rule, err := filterPattern(strings.TrimPrefix(pattern, "!"))
		if err != nil {
			return false, err
		}
		if rule.MatchString(branch) {
			matched = !negated
		}
	}
	return matched, nil
}

func filterPattern(pattern string) (*regexp.Regexp, error) {
	var rule strings.Builder
	rule.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			switch {
			case strings.HasPrefix(pattern[i:], "**/"):
				rule.WriteString("(?:.*/)?")
				i += 2
			case strings.HasPrefix(pattern[i:], "**"):
				rule.WriteString(".*")
				i++
			default:
				rule.WriteString("[^/]*")
			}
		case '?', '+', '[', ']', '!', '\\':
			return nil, fmt.Errorf("pattern %q holds %q, which this reading does not judge", pattern, c)
		default:
			rule.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	rule.WriteString("$")
	return regexp.Compile(rule.String())
}

func mappingValue(mapping *yaml.Node, key string) (*yaml.Node, bool) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1], true
		}
	}
	return nil, false
}
