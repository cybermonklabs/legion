package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The checkout's files that hold the pins, from its root, and the package whose pin the CodeGraph
// package.json holds.
const (
	dockerfilePath       = "packages/daemon/docker/worker.Dockerfile"
	ompPinPath           = ".omp-pin"
	codegraphPackagePath = "packages/daemon/docker/codegraph/package.json"
	codegraphPackage     = "@colbymchenry/codegraph"
)

// source is a release of a GitHub repository: the repository, as <owner>/<name>, and the tag the
// release is published at.
type source struct{ repo, tag string }

// request is one file the notices stage reads: the file at path, from the repository's root, of a
// source.
type request struct {
	source
	path string
}

// githubPin is a pin of the form github:<owner>/<repo>@<version>: repo is <owner>/<repo>.
type githubPin struct{ repo, version string }

// pins are the versions the notices stage reads, each as the checkout writes it.
type pins struct {
	omp          githubPin
	jj           githubPin
	ghStack      githubPin
	gh           string
	bun          string
	mise         string
	uv           string
	awsCLI       string
	kubectl      string
	yq           string
	agentBrowser string
	golang       string
	gopls        string
	bazelisk     string
	bazel        string
	codegraph    string
	node         string
}

// partShape is the shape the tools stage of worker.Dockerfile holds each part of a pin to: one or
// more of [A-Za-z0-9._-]. With no "..", as validPart adds, no part can be a path of its own or climb
// out of the address it stands in, and none can hold a space, a tab or a newline.
var partShape = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validPart(s string) bool { return partShape.MatchString(s) && !strings.Contains(s, "..") }

// readPins reads the pins from the checkout at root and the CodeGraph Node.js version from the file
// at nodeVersion. It names every pin it cannot read: a file that is missing, an ARG that worker.Dockerfile
// gives a value on no line or on more than one, and a value of another shape than the stage reads.
func readPins(root, nodeVersion string) (pins, error) {
	var p pins
	var r pinReader
	if text, ok := r.file(filepath.Join(root, dockerfilePath)); ok {
		args := dockerfileArgs(text)
		p.bun = r.version(args, "BUN_VERSION")
		p.mise = r.version(args, "MISE_VERSION")
		p.uv = r.version(args, "UV_VERSION")
		p.awsCLI = r.version(args, "AWS_CLI_VERSION")
		p.kubectl = r.version(args, "KUBECTL_VERSION")
		p.yq = r.version(args, "YQ_VERSION")
		p.agentBrowser = r.version(args, "AGENT_BROWSER_VERSION")
		p.golang = r.version(args, "GO_VERSION")
		p.gopls = r.version(args, "GOPLS_VERSION")
		p.bazelisk = r.version(args, "BAZELISK_VERSION")
		p.bazel = r.version(args, "BAZEL_VERSION")
		if value, ok := r.arg(args, "JJ_TOOL"); ok {
			p.jj = r.github("ARG JJ_TOOL", value)
		}
		if value, ok := r.arg(args, "GH_STACK_TOOL"); ok {
			p.ghStack = r.github("ARG GH_STACK_TOOL", value)
		}
		if value, ok := r.arg(args, "GH_TOOL"); ok {
			if version, ok := strings.CutPrefix(value, "gh@"); ok && validPart(version) {
				p.gh = version
			} else {
				r.refuse("ARG GH_TOOL is %q, which is no gh@<version> pin of [A-Za-z0-9._-] without \"..\"", value)
			}
		}
	}
	// The stage reads both files with $(cat), which drops the newline that ends the file's line.
	if text, ok := r.file(filepath.Join(root, ompPinPath)); ok {
		p.omp = r.github(ompPinPath, strings.TrimSuffix(text, "\n"))
	}
	if text, ok := r.file(filepath.Join(root, codegraphPackagePath)); ok {
		p.codegraph = r.codegraph(text)
	}
	if text, ok := r.file(nodeVersion); ok {
		p.node = r.part("the CodeGraph Node.js version file "+nodeVersion, strings.TrimSuffix(text, "\n"))
	}
	return p, errors.Join(r.problems...)
}

// pinReader reads the pins and keeps a problem for each pin it cannot read, so one run names them all.
type pinReader struct{ problems []error }

func (r *pinReader) refuse(format string, args ...any) {
	r.problems = append(r.problems, fmt.Errorf(format, args...))
}

// file is the text of the file at path.
func (r *pinReader) file(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		r.problems = append(r.problems, err)
		return "", false
	}
	return string(data), true
}

// dockerfileArgs lists the value of each `ARG <name>=<value>` line of a Dockerfile by name. A stage's
// own `ARG <name>`, with no value, takes the one such a line gives, so it is not listed.
func dockerfileArgs(text string) map[string][]string {
	args := map[string][]string{}
	for line := range strings.Lines(text) {
		rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "ARG ")
		if !ok {
			continue
		}
		if name, value, ok := strings.Cut(rest, "="); ok {
			args[name] = append(args[name], value)
		}
	}
	return args
}

// arg is the value of worker.Dockerfile's one `ARG <name>=<value>` line.
func (r *pinReader) arg(args map[string][]string, name string) (string, bool) {
	values := args[name]
	if len(values) != 1 {
		r.refuse("%s holds %d lines ARG %s=<value>, where a pin holds one", dockerfilePath, len(values), name)
		return "", false
	}
	return values[0], true
}

// version is the value of ARG name, a version the stage writes into a tag.
func (r *pinReader) version(args map[string][]string, name string) string {
	value, ok := r.arg(args, name)
	if !ok {
		return ""
	}
	return r.part("ARG "+name, value)
}

// part is value, where it has the shape of one part of a pin; what names the pin.
func (r *pinReader) part(what, value string) string {
	if !validPart(value) {
		r.refuse("%s is %q, which is no version of [A-Za-z0-9._-] without \"..\"", what, value)
		return ""
	}
	return value
}

// github reads a github:<owner>/<repo>@<version> pin, as the tools stage reads it; what names the pin.
func (r *pinReader) github(what, value string) githubPin {
	rest, scheme := strings.CutPrefix(value, "github:")
	owner, after, slash := strings.Cut(rest, "/")
	repo, version, at := strings.Cut(after, "@")
	if !scheme || !slash || !at || !validPart(owner) || !validPart(repo) || !validPart(version) {
		r.refuse("%s is %q, which is no github:<owner>/<repo>@<version> pin of [A-Za-z0-9._-] parts without \"..\"", what, value)
		return githubPin{}
	}
	return githubPin{repo: owner + "/" + repo, version: version}
}

// codegraph is the version the CodeGraph package.json pins @colbymchenry/codegraph at among its
// dependencies.
func (r *pinReader) codegraph(text string) string {
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal([]byte(text), &manifest); err != nil {
		r.refuse("%s: %v", codegraphPackagePath, err)
		return ""
	}
	version, ok := manifest.Dependencies[codegraphPackage]
	if !ok {
		r.refuse("%s pins no %s among its dependencies", codegraphPackagePath, codegraphPackage)
		return ""
	}
	return r.part(codegraphPackagePath+"'s "+codegraphPackage, version)
}

// requests are the files the notices stage's RUN reads from GitHub: the twenty it reads for their
// license texts, nineteen license and notice files and agent-browser's vendored React DevTools hook,
// whose license head the notices keep, then the twelve lockfiles and module files the stubs after
// them link to. They are listed in the order the RUN reads them and answered sorted by repo, tag and
// path, with no request twice. Each tag is spelled as the stage spells it: `v` and the version for
// the github: and gh@ pins, kubectl, yq, CodeGraph, agent-browser and bazelisk; the version as
// written for mise, whose ARG holds its `v`, uv, the AWS CLI and Bazel; `bun-v`, `go` and `gopls/v`
// and the version for Bun, Go and gopls; and the CodeGraph Node.js version file's line for Node.js.
func requests(p pins) []request {
	bun := source{"oven-sh/bun", "bun-v" + p.bun}
	omp := source{p.omp.repo, "v" + p.omp.version}
	jj := source{p.jj.repo, "v" + p.jj.version}
	gh := source{"cli/cli", "v" + p.gh}
	stack := source{p.ghStack.repo, "v" + p.ghStack.version}
	mise := source{"jdx/mise", p.mise}
	uv := source{"astral-sh/uv", p.uv}
	aws := source{"aws/aws-cli", p.awsCLI}
	kubectl := source{"kubernetes/kubernetes", "v" + p.kubectl}
	yq := source{"mikefarah/yq", "v" + p.yq}
	codegraph := source{"colbymchenry/codegraph", "v" + p.codegraph}
	node := source{"nodejs/node", p.node}
	golang := source{"golang/go", "go" + p.golang}
	gopls := source{"golang/tools", "gopls/v" + p.gopls}
	agentBrowser := source{"vercel-labs/agent-browser", "v" + p.agentBrowser}
	bazelisk := source{"bazelbuild/bazelisk", "v" + p.bazelisk}
	bazel := source{"bazelbuild/bazel", p.bazel}
	reqs := []request{
		{bun, "LICENSE.md"},
		{omp, "LICENSE"},
		{omp, "packages/coding-agent/THIRD-PARTY-NOTICES.txt"},
		{omp, "packages/natives/THIRD-PARTY-NOTICES.txt"},
		{jj, "LICENSE"},
		{gh, "LICENSE"},
		{stack, "LICENSE"},
		{mise, "LICENSE"},
		{uv, "LICENSE-APACHE"},
		{uv, "LICENSE-MIT"},
		{aws, "LICENSE.txt"},
		{kubectl, "LICENSE"},
		{yq, "LICENSE"},
		{codegraph, "LICENSE"},
		{node, "LICENSE"},
		{golang, "LICENSE"},
		{gopls, "LICENSE"},
		{agentBrowser, "cli/src/native/react/installHook.js"},
		{bazelisk, "LICENSE"},
		{bazel, "LICENSE"},
		{jj, "Cargo.lock"},
		{uv, "Cargo.lock"},
		{mise, "Cargo.lock"},
		{agentBrowser, "cli/Cargo.lock"},
		{agentBrowser, "pnpm-lock.yaml"},
		{gopls, "gopls/go.mod"},
		{kubectl, "go.mod"},
		{yq, "go.mod"},
		{stack, "go.mod"},
		{bazelisk, "go.mod"},
		{bazel, "maven_install.json"},
		{bazel, "third_party/BUILD"},
	}
	slices.SortFunc(reqs, func(a, b request) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.tag, b.tag), cmp.Compare(a.path, b.path))
	})
	return slices.Compact(reqs)
}
