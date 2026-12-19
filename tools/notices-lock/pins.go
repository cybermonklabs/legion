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

	"github.com/bazelbuild/buildtools/build"
	"gopkg.in/yaml.v3"
)

// The checkout's files that hold the pins, from its root: each tool's one home.
const (
	ciToolsPath          = ".github/ci-tools.yaml"
	bazelPinPath         = ".bazelversion"
	bunPinPath           = ".bun-version"
	goWorkPath           = "go.work"
	ompPinPath           = ".omp-pin"
	imageModulePath      = "packages/daemon/image/image.MODULE.bazel"
	goplsModulePath      = "tools/pinned/gopls/go.mod"
	codegraphPackagePath = "packages/daemon/docker/codegraph/package.json"
	codegraphPackage     = "@colbymchenry/codegraph"
	goplsModule          = "golang.org/x/tools/gopls"
)

// source is a release of a GitHub repository: the repository, as <owner>/<name>, the tag the
// release is published at, and the pin the tag was read from, which a refusal names.
type source struct{ repo, tag, pin string }

// request is one file the notices read: the file at path, from the repository's root, of a source.
type request struct {
	source
	path string
}

// githubPin is a release of a GitHub repository: repo is <owner>/<repo>.
type githubPin struct{ repo, version string }

// pins are the versions the notices read, each as its home writes it.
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
	jq           string
	agentBrowser string
	golang       string
	gopls        string
	bazelisk     string
	bazel        string
	codegraph    string
}

// partShape is the shape each part of a pin must have to stand in an address: one or more of
// [A-Za-z0-9._-]. With no "..", as validPart adds, no part can be a path of its own or climb out of
// the address it stands in, and none can hold a space, a tab or a newline.
var partShape = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validPart(s string) bool { return partShape.MatchString(s) && !strings.Contains(s, "..") }

// releaseAsset is a row's primary when it is a GitHub release asset: its <owner>/<repo>.
var releaseAsset = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/]+)/releases/download/`)

// readPins reads the pins from the checkout at root. It names every pin it cannot read: a file that
// is missing, a row or a line its home does not hold, and a value of another shape than an address
// takes.
func readPins(root string) (pins, error) {
	var p pins
	var r pinReader
	if text, ok := r.file(filepath.Join(root, ciToolsPath)); ok {
		rows := r.ciToolsRows(text)
		p.gh = r.rowVersion(rows, "gh")
		p.mise = r.rowVersion(rows, "mise")
		p.uv = r.rowVersion(rows, "uv")
		p.yq = r.rowVersion(rows, "yq")
		p.jq = r.rowVersion(rows, "jq")
		p.agentBrowser = r.rowVersion(rows, "agent-browser")
		p.bazelisk = r.rowVersion(rows, "bazelisk")
		p.jj = r.rowRelease(rows, "jj")
		p.ghStack = r.rowRelease(rows, "gh-stack")
	}
	// Each pin file holds its version on one line, which the tools that read it trim.
	if text, ok := r.file(filepath.Join(root, bazelPinPath)); ok {
		p.bazel = r.part(bazelPinPath, strings.TrimSpace(text))
	}
	if text, ok := r.file(filepath.Join(root, bunPinPath)); ok {
		p.bun = r.part(bunPinPath, strings.TrimSpace(text))
	}
	if text, ok := r.file(filepath.Join(root, ompPinPath)); ok {
		p.omp = r.github(ompPinPath, strings.TrimSuffix(text, "\n"))
	}
	if text, ok := r.file(filepath.Join(root, goWorkPath)); ok {
		p.golang = r.lineWord(goWorkPath, text, "go")
	}
	if text, ok := r.file(filepath.Join(root, goplsModulePath)); ok {
		version := r.lineWord(goplsModulePath, text, goplsModule)
		if v, ok := strings.CutPrefix(version, "v"); ok {
			p.gopls = v
		} else if version != "" {
			r.refuse("%s requires %s %s, which is no v<version>", goplsModulePath, goplsModule, version)
		}
	}
	if text, ok := r.file(filepath.Join(root, imageModulePath)); ok {
		p.kubectl, p.awsCLI = r.imageRows(text)
	}
	if text, ok := r.file(filepath.Join(root, codegraphPackagePath)); ok {
		p.codegraph = r.codegraph(text)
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

// ciToolsRow is what a pin of the notices reads of a row of .github/ci-tools.yaml.
type ciToolsRow struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	Primary string `yaml:"primary"`
}

func (r *pinReader) ciToolsRows(text string) map[string]ciToolsRow {
	var manifest struct {
		Tools []ciToolsRow `yaml:"tools"`
	}
	if err := yaml.Unmarshal([]byte(text), &manifest); err != nil {
		r.refuse("%s: %v", ciToolsPath, err)
		return nil
	}
	rows := map[string]ciToolsRow{}
	for _, row := range manifest.Tools {
		rows[row.Name] = row
	}
	return rows
}

// rowVersion is the version of the row name of .github/ci-tools.yaml.
func (r *pinReader) rowVersion(rows map[string]ciToolsRow, name string) string {
	row, ok := rows[name]
	if !ok {
		if rows != nil {
			r.refuse("%s holds no row %s", ciToolsPath, name)
		}
		return ""
	}
	return r.part(fmt.Sprintf("the %s row's version in %s", name, ciToolsPath), row.Version)
}

// rowRelease is the repository and version of the row name, whose primary is a release asset of
// its tool's own repository: a fork's, which no constant here could name.
func (r *pinReader) rowRelease(rows map[string]ciToolsRow, name string) githubPin {
	version := r.rowVersion(rows, name)
	row, ok := rows[name]
	if !ok {
		return githubPin{}
	}
	m := releaseAsset.FindStringSubmatch(row.Primary)
	if m == nil || !validPart(m[1]) || !validPart(m[2]) {
		r.refuse("the %s row's primary in %s is %q, which is no release asset of a GitHub repository of [A-Za-z0-9._-] parts", name, ciToolsPath, row.Primary)
		return githubPin{}
	}
	return githubPin{repo: m[1] + "/" + m[2], version: version}
}

// lineWord is the word after the first word of path's one line that begins with word and a space:
// go.work's `go <version>`, or go.mod's `<module> <version>` of a require.
func (r *pinReader) lineWord(path, text, word string) string {
	var values []string
	for line := range strings.Lines(text) {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == word {
			values = append(values, fields[1])
		}
	}
	if len(values) != 1 {
		r.refuse("%s holds %d lines %s <version>, where a pin holds one", path, len(values), word)
		return ""
	}
	return r.part(path+"'s "+word, values[0])
}

// The address a version sits in of the AWS CLI's row: the versioned zip of awscli.amazonaws.com.
var awsCLIZip = regexp.MustCompile(`/awscli-exe-linux-x86_64-([^/]+)\.zip$`)

// imageRows reads kubectl's and the AWS CLI's versions from their rows of image.MODULE.bazel: the
// kubectl http_file's downloaded_file_path, <version>/kubectl, and the version in the address of
// the AWS CLI's zip.
func (r *pinReader) imageRows(text string) (kubectl, awsCLI string) {
	file, err := build.ParseModule(imageModulePath, []byte(text))
	if err != nil {
		r.refuse("%s: %v", imageModulePath, err)
		return "", ""
	}
	calls := map[string]*build.CallExpr{}
	for _, stmt := range file.Stmt {
		if call, ok := stmt.(*build.CallExpr); ok {
			if name := stringAttr(call, "name"); name != "" {
				calls[name] = call
			}
		}
	}
	if call, ok := calls["kubectl_linux_amd64"]; ok {
		version, file, _ := strings.Cut(stringAttr(call, "downloaded_file_path"), "/")
		if file != "kubectl" {
			r.refuse("%s's kubectl_linux_amd64 row's downloaded_file_path is no <version>/kubectl", imageModulePath)
		} else {
			kubectl = r.part(imageModulePath+"'s kubectl_linux_amd64 row", version)
		}
	} else {
		r.refuse("%s holds no kubectl_linux_amd64 row", imageModulePath)
	}
	if call, ok := calls["aws_cli_linux_amd64"]; ok {
		urls := stringsAttr(call, "urls")
		if m := awsCLIZip.FindStringSubmatch(strings.Join(urls, " ")); len(urls) == 1 && m != nil {
			awsCLI = r.part(imageModulePath+"'s aws_cli_linux_amd64 row", m[1])
		} else {
			r.refuse("%s's aws_cli_linux_amd64 row's urls are %q, where its one address names awscli-exe-linux-x86_64-<version>.zip", imageModulePath, urls)
		}
	} else {
		r.refuse("%s holds no aws_cli_linux_amd64 row", imageModulePath)
	}
	return kubectl, awsCLI
}

// stringAttr is the string a call gives the keyword argument name, or "".
func stringAttr(call *build.CallExpr, name string) string {
	for _, arg := range call.List {
		if assign, ok := arg.(*build.AssignExpr); ok {
			if key, ok := assign.LHS.(*build.Ident); ok && key.Name == name {
				if value, ok := assign.RHS.(*build.StringExpr); ok {
					return value.Value
				}
			}
		}
	}
	return ""
}

// stringsAttr is the list of strings a call gives the keyword argument name, or nil.
func stringsAttr(call *build.CallExpr, name string) []string {
	for _, arg := range call.List {
		if assign, ok := arg.(*build.AssignExpr); ok {
			if key, ok := assign.LHS.(*build.Ident); ok && key.Name == name {
				list, ok := assign.RHS.(*build.ListExpr)
				if !ok {
					return nil
				}
				var values []string
				for _, item := range list.List {
					if value, ok := item.(*build.StringExpr); ok {
						values = append(values, value.Value)
					}
				}
				return values
			}
		}
	}
	return nil
}

// part is value, where it has the shape of one part of a pin; what names the pin.
func (r *pinReader) part(what, value string) string {
	if !validPart(value) {
		r.refuse("%s is %q, which is no version of [A-Za-z0-9._-] without \"..\"", what, value)
		return ""
	}
	return value
}

// github reads a github:<owner>/<repo>@<version> pin; what names the pin.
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

// rowPin names the row of .github/ci-tools.yaml a tag was read from.
func rowPin(name string) string { return fmt.Sprintf("the %s row of %s", name, ciToolsPath) }

// requests are the files the notices read from GitHub: the twenty they read for their licence
// texts, nineteen licence and notice files and agent-browser's vendored React DevTools hook, whose
// licence head the notices keep, then the twelve lockfiles and module files the paragraphs after
// them link to. They are listed in the order the notices read them and answered sorted by repo, tag
// and path, with no request twice. Each tag is spelled as each project tags its releases: `v` and
// the version for the GitHub pins, gh, gh-stack, mise, kubectl, yq, CodeGraph, agent-browser and
// bazelisk; the version as written for uv, the AWS CLI and Bazel; and `bun-v`, `go`, `gopls/v` and
// `jq-` and the version for Bun, Go, gopls and jq.
func requests(p pins) []request {
	bun := source{"oven-sh/bun", "bun-v" + p.bun, bunPinPath}
	omp := source{p.omp.repo, "v" + p.omp.version, ompPinPath}
	jj := source{p.jj.repo, "v" + p.jj.version, rowPin("jj")}
	gh := source{"cli/cli", "v" + p.gh, rowPin("gh")}
	stack := source{p.ghStack.repo, "v" + p.ghStack.version, rowPin("gh-stack")}
	mise := source{"jdx/mise", "v" + p.mise, rowPin("mise")}
	uv := source{"astral-sh/uv", p.uv, rowPin("uv")}
	aws := source{"aws/aws-cli", p.awsCLI, imageModulePath + "'s aws_cli_linux_amd64 row"}
	kubectl := source{"kubernetes/kubernetes", "v" + p.kubectl, imageModulePath + "'s kubectl_linux_amd64 row"}
	yq := source{"mikefarah/yq", "v" + p.yq, rowPin("yq")}
	jq := source{"jqlang/jq", "jq-" + p.jq, rowPin("jq")}
	codegraph := source{"colbymchenry/codegraph", "v" + p.codegraph, codegraphPackagePath}
	golang := source{"golang/go", "go" + p.golang, goWorkPath}
	gopls := source{"golang/tools", "gopls/v" + p.gopls, goplsModulePath}
	agentBrowser := source{"vercel-labs/agent-browser", "v" + p.agentBrowser, rowPin("agent-browser")}
	bazelisk := source{"bazelbuild/bazelisk", "v" + p.bazelisk, rowPin("bazelisk")}
	bazel := source{"bazelbuild/bazel", p.bazel, bazelPinPath}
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
		{jq, "COPYING"},
		{codegraph, "LICENSE"},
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
