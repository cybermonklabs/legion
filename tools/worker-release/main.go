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
	if len(args) == 1 && args[0] == "check" {
		return "", checkWorkflows()
	}
	if len(args) == 2 && args[0] == "source" {
		return source(args[1])
	}
	if len(args) == 2 && args[0] == "proof" {
		return proof(args[1])
	}
	if len(args) != 3 || args[0] != "changed" {
		return "", errors.New("usage: worker-release changed BASE HEAD | source REV | proof REV | check")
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
	changed, err := in.changed(base, head, nil)
	return fmt.Sprintf("changed=%t", changed), err
}

func git(args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"--no-replace-objects"}, args...)...)
	cmd.Stderr = os.Stderr
	return cmd.Output()
}

func resolve(ref string) (string, error) {
	out, err := git("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(string(out)), err
}

func blob(ref, file string) ([]byte, error) {
	return git("cat-file", "blob", ref+":"+file)
}

// proof runs in the read-only job in the writer queue. Bind the decision
// to the fetched tip; the signer independently checks that tip and the tags.
func proof(revision string) (string, error) {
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
		return "", err
	}
	if _, err := git("merge-base", "--is-ancestor", latest, revision); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "tip=superseded", nil
		}
		return "", err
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
	var workspace bool
	var links []string
	for entry := range bytes.SplitSeq(files, []byte{0}) {
		meta, name, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			continue
		}
		switch string(name) {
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
	recipe, err := blob(ref, dockerfile)
	if err != nil {
		return nil, err
	}
	var rules []byte
	if ignore != "" {
		rules, err = blob(ref, ignore)
		if err != nil {
			return nil, err
		}
	}
	in, err := parseInputs(bytes.NewReader(recipe), bytes.NewReader(rules))
	if err != nil {
		return nil, err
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
		if link == dockerfile || link == ignore || outsideContext(link) || in.paths[link] {
			return nil, fmt.Errorf("cannot resolve symbolic build input %s", link)
		}
		for input := range in.paths {
			if strings.HasPrefix(input, link+"/") {
				return nil, fmt.Errorf("symbolic parent %s of build input %s", link, input)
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
	in, err := loadInputs(head)
	if err != nil {
		return "", err
	}
	data, err := blob(head, ordered)
	if err != nil {
		return "", err
	}
	packages, err := packagePaths(data)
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

func outsideContext(name string) bool {
	if path.Base(name) == ".gitattributes" {
		return true
	}
	switch name {
	case "go.work", "go.work.sum", ".github/scripts/release-build-legion.sh",
		dockerfile, dockerfile + ".dockerignore", ".dockerignore", ".bazelversion", ".bun-version",
		"packages/pi-envoy/.changie.yaml", "packages/pi-legion/.changie.yaml",
		"bazel/bun/finalize-cyclic-bins.mjs", "bazel/bun/repositories.bzl",
		"bazel/images/worker_notice_sources.bzl", "scripts/daemon-contract-order.sh":
		return true
	}
	return inPaths(name, []string{".github/actions/worker-notice-sources/", "packages/daemon/docker/codegraph/patches/", "packages/pi-envoy/.changes/unreleased/", "packages/pi-legion/.changes/unreleased/"})
}

func inPaths(name string, paths []string) bool {
	for _, p := range paths {
		if name == p || strings.HasSuffix(p, "/") && strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func (in *inputs) changed(base, head string, packages []string) (bool, error) {
	out, err := git("diff-tree", "--no-commit-id", "--no-renames", "-r", "-z", "--name-status", base, head, "--")
	if err != nil {
		return false, err
	}
	for len(out) != 0 {
		status, rest, ok := bytes.Cut(out, []byte{0})
		entry, remaining, found := bytes.Cut(rest, []byte{0})
		if !ok || !found || len(entry) == 0 || len(status) != 1 {
			return false, errors.New("invalid git diff-tree record")
		}
		out = remaining
		name := string(entry)
		if outsideContext(name) || in.archive[name] || inPaths(name, packages) {
			return true, nil
		}
		if included, err := in.includes(name); included || err != nil {
			return included, err
		}
		if projection := configInput(name, in.codex, packages != nil); projection != nil {
			if status[0] != 'M' {
				// Added, removed or type-changed: there are not two regular
				// blobs to compare, and the existing input cannot be reused.
				return true, nil
			}
			value, err := projection(head)
			if err != nil {
				return false, fmt.Errorf("%s: %w", name, err)
			}
			old, err := projection(base)
			if err != nil || !bytes.Equal(value, old) {
				return true, nil
			}
		}
	}
	return false, nil
}
