// Command worker-release selects the inputs of a worker and checks its publication graph.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"
)

func main() {
	result, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if result != "" {
		fmt.Println(result)
	}
}

func run(args []string) (string, error) {
	if len(args) == 2 && args[0] == "source" {
		return source(args[1])
	}
	if (len(args) == 2 || len(args) == 3 && args[2] == "--release-key") && args[0] == "proof" {
		return proof(args[1], len(args) == 3)
	}
	if (len(args) != 3 && !(len(args) == 4 && args[3] == "--compared-notices")) || args[0] != "changed" {
		return "", errors.New("usage: worker-release changed BASE HEAD [--compared-notices] | source REV | proof REV [--release-key]")
	}
	base, err := resolve(args[1])
	if err != nil {
		return "", err
	}
	head, err := resolve(args[2])
	if err != nil {
		return "", err
	}
	in, err := loadInputs(head)
	if err != nil {
		return "", err
	}
	in.comparedNotices = len(args) == 4
	changed, err := in.changed(base, head, nil)
	return fmt.Sprintf("changed=%t", changed), err
}

func git(args ...string) ([]byte, error) {
	return gitInput(nil, args...)
}

func gitInput(input []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"--no-replace-objects"}, args...)...)
	cmd.Stderr = os.Stderr
	cmd.Stdin = bytes.NewReader(input)
	return cmd.Output()
}

func resolve(ref string) (string, error) {
	out, err := git("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(string(out)), err
}

func blob(ref, file string) ([]byte, error) {
	return git("cat-file", "blob", ref+":"+file)
}

// Only a failure specific to worker inputs can be isolated. A failed
// fetch, an unverified ancestor or a missing shared release profile is fatal.
type workerInputError struct{ error }

func proof(revision string, includeReleaseKey bool) (string, error) {
	if _, err := git("fetch", "--quiet", "--no-tags", "origin", "refs/heads/main"); err != nil {
		return "", err
	}
	tip, err := resolve("FETCH_HEAD")
	if err != nil {
		return "", err
	}
	if _, err := git("merge-base", "--is-ancestor", revision, tip); err != nil {
		return "", fmt.Errorf("source %s is not on main: %w", revision, err)
	}
	latest, err := source(tip)
	if err != nil {
		var invalid workerInputError
		if errors.As(err, &invalid) {
			fmt.Fprintf(os.Stderr, "::error::Cannot prove worker inputs: %q. Refusing the Legion binary and worker image.\n", err.Error())
			return "tip=unavailable", nil
		}
		return "", err
	}
	if _, err := git("merge-base", "--is-ancestor", latest, revision); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "tip=superseded", nil
		}
		return "", err
	}
	if includeReleaseKey {
		rev, err := resolve(revision)
		if err != nil {
			return "", err
		}
		key, err := lastInputChange(rev, nil, true)
		if err != nil {
			var invalid workerInputError
			if errors.As(err, &invalid) {
				fmt.Fprintf(os.Stderr, "::error::Cannot establish the worker release key: %q.\n", err.Error())
				return "tip=unavailable", nil
			}
			return "", err
		}
		return "tip=" + tip + "\nworker_release_key=" + key, nil
	}
	return "tip=" + tip, nil
}

func loadInputs(ref string) (*inputs, error) {
	// Inspect modes without fetching blob contents. Only the recipe, ignore file and
	// changed configuration inputs need to be hydrated in a filtered checkout.
	files, err := git("ls-tree", "-rz", "--full-tree", ref)
	if err != nil {
		return nil, err
	}
	var ignore string
	var workspace, hasRecipe bool
	var links []string
	for entry := range bytes.SplitSeq(files, []byte{0}) {
		meta, name, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			continue
		}
		switch string(name) {
		case dockerfile:
			hasRecipe = true
		case "go.work":
			workspace = true
		case dockerfile + ".dockerignore":
			ignore = string(name)
		case ".dockerignore":
			if ignore == "" {
				ignore = string(name)
			}
		}
		if bytes.HasPrefix(meta, []byte("120000 ")) {
			links = append(links, string(name))
		}
	}
	if !hasRecipe {
		return nil, workerInputError{fmt.Errorf("missing worker recipe %s", dockerfile)}
	}
	recipe, err := blob(ref, dockerfile)
	if err != nil {
		return nil, workerInputError{fmt.Errorf("read worker recipe %s at %s: %w", dockerfile, ref, err)}
	}
	var rules []byte
	if ignore != "" {
		rules, err = blob(ref, ignore)
		if err != nil {
			return nil, workerInputError{fmt.Errorf("read worker ignore file %s at %s: %w", ignore, ref, err)}
		}
	}
	in, err := parseInputs(bytes.NewReader(recipe), bytes.NewReader(rules))
	if err != nil {
		return nil, workerInputError{err}
	}
	if workspace {
		data, err := blob(ref, "go.work")
		if err != nil {
			return nil, err
		}
		in.archive, err = archiveModules(data)
		if err != nil {
			return nil, err
		}
	}
	for _, link := range links {
		if link == dockerfile || link == ignore || path.Base(link) == ".gitattributes" || outsideContext(link) || in.paths[link] {
			return nil, workerInputError{fmt.Errorf("cannot resolve symbolic build input %s", link)}
		}
		for input := range in.paths {
			if strings.HasPrefix(input, link+"/") {
				return nil, workerInputError{fmt.Errorf("symbolic parent %s of build input %s", link, input)}
			}
		}
	}
	return in, nil
}

// source walks first parents, not just the net diff. A change followed by a
// revert must still fence a writer that started before the change. The first
// recipe or ignore-file change ends the walk, so parse the context only once.
func source(ref string) (string, error) {
	head, err := resolve(ref)
	if err != nil {
		return "", err
	}
	data, err := blob(head, release)
	if err != nil {
		return "", err
	}
	policy, err := blob(head, versionArgs)
	if err != nil {
		return "", err
	}
	packages, err := packagePaths(head, data, policy)
	if err != nil {
		return "", err
	}
	return lastInputChange(head, packages, false)
}

func lastInputChange(head string, packages *publicationPaths, releaseNotes bool) (string, error) {
	in, err := loadInputs(head)
	if err != nil {
		return "", err
	}
	for {
		out, err := git("rev-list", "--parents", "--max-count=1", head)
		if err != nil {
			return "", err
		}
		row := strings.Fields(string(out))
		if len(row) == 0 || row[0] != head {
			return "", fmt.Errorf("missing parent information for %s", head)
		}
		if len(row) == 1 {
			return head, nil
		}
		if releaseNotes {
			notes, err := git("diff-tree", "--no-commit-id", "--name-only", "--diff-filter=A", "-r",
				row[1], head, "--", "packages/daemon/.changes/unreleased/")
			if err != nil {
				return "", err
			}
			if len(notes) != 0 {
				return head, nil
			}
		}
		changed, err := in.changed(row[1], head, packages)
		if err != nil {
			return "", err
		}
		if changed {
			return head, nil
		}
		head = row[1]
	}
}

func noticeConfiguration(name string) bool {
	switch name {
	case ".bazelrc", ".bazelversion", ".github/actions/setup-bazel/action.yml",
		".github/actions/setup-bazel/home-rc.sh", ".github/actions/setup-bazel/downloader.cfg",
		".github/actions/setup-bazel/remote-cache.sh", ".github/actions/setup-bazel/sandbox-rc.sh",
		"bazel/bun/finalize-cyclic-bins.mjs", "bazel/bun/repositories.bzl", "bazel/images/worker_notice_sources.bzl":
		return true
	}
	return declarations[name] != nil || inPaths(name, []string{".github/actions/worker-notice-sources/", "packages/daemon/docker/codegraph/patches/"})
}

func outsideContext(name string) bool {
	switch name {
	case "go.work", "go.work.sum", ".github/scripts/release-build-legion.sh",
		".github/scripts/release-push.sh", ".github/scripts/ci-tools.sh",
		dockerfile, dockerfile + ".dockerignore", ".dockerignore", ".bun-version",
		"packages/pi-envoy/.changie.yaml", "packages/pi-legion/.changie.yaml", "plugins/pi-dispatch/.changie.yaml",
		"scripts/daemon-contract-order.sh":
		return true
	}
	return noticeConfiguration(name) && name != ".bazelrc" && declarations[name] == nil ||
		inPaths(name, []string{"packages/pi-envoy/.changes/unreleased/", "packages/pi-legion/.changes/unreleased/", "plugins/pi-dispatch/.changes/unreleased/"})
}

func inPaths(name string, paths []string) bool {
	for _, p := range paths {
		if name == p || strings.HasSuffix(p, "/") && strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// Compare the attributes Git uses to turn tracked blobs into checkout bytes.
// Ask Git to resolve rules, precedence and macros for each file.
func (in *inputs) checkoutAttributesChanged(base, head string, packages *publicationPaths) (bool, error) {
	files, err := git("ls-tree", "-rz", "--full-tree", "--name-only", head)
	if err != nil {
		return false, err
	}
	var selected []byte
	for entry := range bytes.SplitSeq(files, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		name := string(entry)
		included, err := in.includes(name)
		if err != nil {
			return false, err
		}
		projected := configInput(name, in.codex, packages != nil, in.comparedNotices) != nil
		if included || in.explicitInput(name, packages) || projected && in.ownsNoticeInput(name) {
			selected = append(selected, entry...)
			selected = append(selected, 0)
		}
	}
	if packages != nil && len(packages.pathspecs) != 0 {
		empty, err := git("hash-object", "-t", "tree", "--stdin")
		if err != nil {
			return false, err
		}
		for _, specs := range packages.pathspecs {
			args := []string{"diff-tree", "-r", "-z", "--name-only", strings.TrimSpace(string(empty)), head, "--"}
			matched, err := git(append(args, specs...)...)
			if err != nil {
				return false, err
			}
			selected = append(selected, matched...)
		}
	}
	if len(selected) == 0 {
		return false, nil
	}
	check := func(ref string) ([]byte, error) {
		return gitInput(selected, "check-attr", "-z", "--stdin", "--source="+ref,
			"text", "eol", "crlf", "ident", "filter", "working-tree-encoding")
	}
	current, err := check(head)
	if err != nil {
		return false, err
	}
	previous, err := check(base)
	return !bytes.Equal(current, previous), err
}

func (in *inputs) ownsNoticeInput(name string) bool {
	return !in.comparedNotices || !noticeConfiguration(name)
}

func (in *inputs) explicitInput(name string, packages *publicationPaths) bool {
	return outsideContext(name) && in.ownsNoticeInput(name) || in.archive[name] ||
		packages != nil && inPaths(name, packages.files)
}

func (in *inputs) changed(base, head string, packages *publicationPaths) (bool, error) {
	out, err := git("diff-tree", "--no-commit-id", "--no-renames", "-r", "-z", "--name-status", base, head, "--")
	if err != nil {
		return false, err
	}
	if packages != nil && len(out) != 0 {
		for _, specs := range packages.pathspecs {
			args := []string{"diff-tree", "--no-commit-id", "--no-renames", "-r", "--name-only", base, head, "--"}
			matched, err := git(append(args, specs...)...)
			if err != nil || len(matched) != 0 {
				return len(matched) != 0, err
			}
		}
	}
	readCheckoutAttributes := false
	for len(out) != 0 {
		status, rest, ok := bytes.Cut(out, []byte{0})
		entry, remaining, found := bytes.Cut(rest, []byte{0})
		if !ok || !found || len(entry) == 0 || len(status) != 1 {
			return false, errors.New("invalid git diff-tree record")
		}
		out = remaining
		name := string(entry)
		if in.explicitInput(name, packages) {
			return true, nil
		}
		if included, err := in.includes(name); included || err != nil {
			return included, err
		}
		if path.Base(name) == ".gitattributes" && !readCheckoutAttributes {
			readCheckoutAttributes = true
			if changed, err := in.checkoutAttributesChanged(base, head, packages); changed || err != nil {
				return changed, err
			}
		}
		if projection := configInput(name, in.codex, packages != nil, in.comparedNotices); projection != nil &&
			in.ownsNoticeInput(name) {
			if status[0] != 'M' {
				return true, nil
			}
			value, err := projection(head)
			if err != nil {
				return false, fmt.Errorf("%s: %w", name, err)
			}
			old, err := projection(base)
			var unreadable projectionReadError
			if errors.As(err, &unreadable) {
				return false, fmt.Errorf("%s: %w", name, err)
			}
			if err != nil || !bytes.Equal(value, old) {
				return true, nil
			}
		}
	}
	return false, nil
}
