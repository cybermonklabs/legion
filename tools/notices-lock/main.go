// Command notices-lock writes packages/daemon/image/notices.MODULE.bazel, the http_file rows of the
// files the worker image's notices read from GitHub: each tool's licence and notice files,
// agent-browser's vendored React DevTools hook, and the lockfiles and module files the notices'
// paragraphs link to. Each row binds one file to the commit the tag of its tool's release names and
// to the SHA-256 of the file's bytes at that commit, at
// https://raw.githubusercontent.com/<repo>/<commit>/<path>. A row is named by its repository and
// path and never by its tag, and its downloaded_file_path is <tag>/<file>, so a release that moves
// changes the row's address, digest and path and no label that reads it.
//
// It reads each tool's version from that tool's one home in the checkout its first argument names:
// the rows of .github/ci-tools.yaml, .bazelversion, .bun-version, go.work's go line, .omp-pin, the
// kubectl and AWS CLI rows of packages/daemon/image/image.MODULE.bazel, the go.mod that pins gopls
// (tools/pinned/gopls/go.mod) and the CodeGraph package.json, so no version is written twice.
//
// It resolves each tag with git ls-remote of https://github.com/<repo>.git, taking the commit an
// annotated tag peels to, and reads each file by that commit, one read after another, hashing the
// bytes as they arrive. It replaces the rows file at its second argument whole, and only after every
// pin, tag and read succeeded; a failure names its source and leaves that file as it was.
//
// With --check it reads the same pins and the rows file and makes no read of the network: it fails
// naming each row whose tag is not the one its tool's home gives, each file the pins ask for that no
// row holds, and each row no pin asks for, which is how a pin moved without its rows is found.
//
// Exit codes: 0 written or checked, 1 a pin, tag, read, write or check failed, 2 a usage error.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const usage = "usage: notices-lock [--check] <checkout root> <rows file>"

// Where the notices' sources are: GitHub's git service, which answers the tags, and its raw content
// host, which serves the files.
const (
	githubGit = "https://github.com/"
	githubRaw = "https://raw.githubusercontent.com/"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	checkOnly := len(args) > 0 && args[0] == "--check"
	if checkOnly {
		args = args[1:]
	}
	if len(args) != 2 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	root, rows := args[0], args[1]
	p, err := readPins(root)
	if err == nil {
		if checkOnly {
			err = check(requests(p), rows)
		} else {
			w := &writer{gitBase: githubGit, rawBase: githubRaw, client: &http.Client{}, log: stderr}
			err = w.write(ctx, requests(p), rows)
		}
	}
	if err != nil {
		for line := range strings.Lines(err.Error()) {
			fmt.Fprintln(stderr, "notices-lock:", strings.TrimSuffix(line, "\n"))
		}
		return 1
	}
	if checkOnly {
		fmt.Fprintf(stdout, "notices-lock: each row of %s reads the release its tool's pin names\n", rows)
	}
	return 0
}
