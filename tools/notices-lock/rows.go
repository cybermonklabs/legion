package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

// header opens the rows file: what it is, and the one way a row of it is written.
const header = `# The files the worker image's notices read from GitHub, each the file of the release its tool's
# pin names, at the commit that release's tag names, held to the SHA-256 of its bytes there.
# tools/notices-lock writes this file from each tool's one home, and a row is moved by moving that
# pin and running it again:
#   bazel run //tools/notices-lock -- "$PWD" packages/daemon/image/notices.MODULE.bazel
# //tools/notices-lock:notices_lock_check_test fails a row whose tag is not the one its pin gives.
# Each row is named by its repository and path, and its downloaded_file_path is <tag>/<file>.

http_file = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_file")
`

// writer reads the sources of the rows: each tag from the git repository at gitBase+<repo>.git and
// each file from rawBase+<repo>/<commit>/<path> through client. It writes each answer to log.
type writer struct {
	gitBase string
	rawBase string
	client  *http.Client
	log     io.Writer
}

// row is one http_file of the rows file: a request, the commit its tag names, and the SHA-256 of
// the file's bytes at that commit, in hex.
type row struct {
	request
	commit string
	digest string
}

// rowName is the name of the row that reads req: its repository and path, each character that a
// repository name cannot hold made `_`, so a release that moves changes no label.
func rowName(req request) string {
	var b strings.Builder
	b.WriteString("notices_")
	for _, c := range strings.ToLower(req.repo + "/" + req.path) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}

// bazelFileNames are the names Bazel reads as a package's or a repository's own file. Inside an
// http_file's file/, a file of one of these names is a package boundary that cuts the file off
// from the row's //file target, so a row downloads such a file with .txt after its name.
var bazelFileNames = []string{"BUILD", "BUILD.bazel", "MODULE.bazel", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel"}

// downloadedName is the name a row downloads the file at p as.
func downloadedName(p string) string {
	name := path.Base(p)
	if slices.Contains(bazelFileNames, name) {
		return name + ".txt"
	}
	return name
}

// downloadedPath is the row's downloaded_file_path: the tag, then the file's downloaded name, from
// which the image derives the release a notice names.
func downloadedPath(req request) string { return req.tag + "/" + downloadedName(req.path) }

// write reads the source of every request and replaces the rows file at path with their rows.
// Where a tag or a file could not be read, it names each one that failed and leaves path as it was.
func (w *writer) write(ctx context.Context, reqs []request, path string) error {
	if err := distinctNames(reqs); err != nil {
		return err
	}
	rows, err := w.rows(ctx, reqs)
	if err != nil {
		return err
	}
	return publish(ctx, path, w.render(rows))
}

// distinctNames refuses two requests whose rows would take one name.
func distinctNames(reqs []request) error {
	named := map[string]request{}
	var problems []error
	for _, req := range reqs {
		name := rowName(req)
		if other, ok := named[name]; ok && (other.repo != req.repo || other.path != req.path) {
			problems = append(problems, fmt.Errorf("%s %s and %s %s would both be the row %s", other.repo, other.path, req.repo, req.path, name))
		}
		named[name] = req
	}
	return errors.Join(problems...)
}

// rows resolves the tag of each request's source, once for each source, and hashes the request's
// file at that commit, one read after another. A failure does not stop the reads of the other
// sources, so one run names every source that failed; a source whose tag failed reads none of its
// files. A cancelled context stops the reads at once.
func (w *writer) rows(ctx context.Context, reqs []request) ([]row, error) {
	commits := map[source]string{}
	unresolved := map[source]bool{}
	var problems []error
	rows := make([]row, 0, len(reqs))
	for _, req := range reqs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if unresolved[req.source] {
			continue
		}
		commit, ok := commits[req.source]
		if !ok {
			var err error
			if commit, err = w.resolve(ctx, req.source); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				unresolved[req.source] = true
				problems = append(problems, fmt.Errorf("%s %s: %w", req.repo, req.tag, err))
				continue
			}
			commits[req.source] = commit
		}
		digest, err := w.digest(ctx, req, commit)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			problems = append(problems, fmt.Errorf("%s %s %s: %w", req.repo, req.tag, req.path, err))
			continue
		}
		rows = append(rows, row{req, commit, digest})
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return rows, nil
}

// digest reads the file of req at commit and answers the SHA-256 of the file's bytes, in hex, with
// no change of their line ends or their encoding.
func (w *writer) digest(ctx context.Context, req request, commit string) (string, error) {
	url := w.rawBase + req.repo + "/" + commit + "/" + req.path
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := w.client.Do(get)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s answered %s", url, resp.Status)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, resp.Body)
	if err != nil {
		return "", fmt.Errorf("GET %s: the body broke off after %d bytes: %w", url, n, err)
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	fmt.Fprintf(w.log, "notices-lock: %s: %d bytes, sha256 %s\n", url, n, sum)
	return sum, nil
}

// render writes the rows file: the header, then one http_file for each row, in the order of the
// rows, its attributes in the order buildifier keeps. The address is GitHub's raw content host
// whatever host the rows were read from, since that address is what Bazel fetches. No value holds
// a quote or a backslash: repositories and tags are made of pin parts, commits and digests are hex,
// and the paths are the notices' own.
func (w *writer) render(rows []row) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	for _, r := range rows {
		fmt.Fprintf(&b, "\nhttp_file(\n    name = %q,\n    downloaded_file_path = %q,\n    sha256 = %q,\n    urls = [%q],\n)\n",
			rowName(r.request), downloadedPath(r.request), r.digest, githubRaw+r.repo+"/"+r.commit+"/"+r.path)
	}
	return b.Bytes()
}

// publish replaces the file at path with data whole. It writes a new file beside path and renames
// it over path, so a reader finds the earlier file or the new one and never a part of either, and a
// failed write removes the new file and leaves the earlier one as it was.
func publish(ctx context.Context, path string, data []byte) (err error) {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(file.Name()))
		}
	}()
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Chmod(0o644), file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("write %s: %w", file.Name(), err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// rawAddress is a row's one address: GitHub's raw content host, a repository, a 40-hex commit and a
// path in the repository.
var rawAddress = regexp.MustCompile(`^` + regexp.QuoteMeta(githubRaw) + `([^/]+/[^/]+)/([0-9a-f]{40})/(.+)$`)

// written is what a row of the rows file reads: its file, from its address, and the tag its
// downloaded_file_path names, with the line it starts on.
type written struct {
	repo, path, tag string
	line            int
}

// check reads the rows file at rowsPath and holds it to reqs, the files the pins ask for: each
// request has the row its repository and path name, reading that file of that repository at the
// tag its pin gives, and each row is a request's. It reads nothing from the network, so it says
// nothing of the commit a tag names or of the bytes there, which the writer read when it wrote the
// row; it says whether each row is of the release its tool's home names today.
func check(reqs []request, rowsPath string) error {
	data, err := os.ReadFile(rowsPath)
	if err != nil {
		return err
	}
	file, err := build.ParseModule(rowsPath, data)
	if err != nil {
		return err
	}
	var problems []error
	rows := map[string]written{}
	for _, stmt := range file.Stmt {
		call, ok := stmt.(*build.CallExpr)
		if !ok {
			continue
		}
		if callee, ok := call.X.(*build.Ident); !ok || callee.Name != "http_file" {
			continue
		}
		line, _ := call.Span()
		name := stringAttr(call, "name")
		urls := stringsAttr(call, "urls")
		var m []string
		if len(urls) == 1 {
			m = rawAddress.FindStringSubmatch(urls[0])
		}
		downloaded := stringAttr(call, "downloaded_file_path")
		tag, ok, file := "", false, "<file>"
		if m != nil {
			file = downloadedName(m[3])
			tag, ok = strings.CutSuffix(downloaded, "/"+file)
		}
		if m == nil || !ok || tag == "" {
			problems = append(problems, fmt.Errorf("%s:%d: the row %s reads %q at %q, where a row reads one %s<repo>/<commit>/<path> at <tag>/%s", rowsPath, line.Line, name, urls, downloaded, githubRaw, file))
			continue
		}
		rows[name] = written{repo: m[1], path: m[3], tag: tag, line: line.Line}
	}
	asked := map[string]bool{}
	for _, req := range reqs {
		name := rowName(req)
		asked[name] = true
		row, ok := rows[name]
		switch {
		case !ok:
			problems = append(problems, fmt.Errorf("%s holds no row %s, the file %s of %s at %s, which %s gives: run notices-lock", rowsPath, name, req.path, req.repo, req.tag, req.pin))
		case row.repo != req.repo || row.path != req.path:
			problems = append(problems, fmt.Errorf("%s:%d: the row %s reads %s of %s, and its name is that of %s of %s", rowsPath, row.line, name, row.path, row.repo, req.path, req.repo))
		case row.tag != req.tag:
			problems = append(problems, fmt.Errorf("%s:%d: the row %s reads %s of %s at %s, and %s gives %s: run notices-lock", rowsPath, row.line, name, req.path, req.repo, row.tag, req.pin, req.tag))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		row := rows[name]
		if !asked[name] {
			problems = append(problems, fmt.Errorf("%s:%d: the row %s reads %s of %s, which no pin asks for: run notices-lock", rowsPath, row.line, name, row.path, row.repo))
		}
	}
	return errors.Join(problems...)
}
