// Command notices-lock writes packages/daemon/docker/notices.lock, which binds each file the worker
// image's notices stage reads from GitHub to the commit its release tag names and to the SHA-256 of
// the file's bytes at that commit. The stage (packages/daemon/docker/worker.Dockerfile,
// `FROM tools AS notices`) reads license and notice files, agent-browser's vendored React DevTools
// hook, and the lockfiles and module files its stubs link to, each from
// https://raw.githubusercontent.com/<repo>/<commit>/<path> at the commit the lock names, and checks
// each against the lock's SHA-256. The lock is a TSV file: a header line that names its columns,
// repo, tag, commit, path and sha256, then one row for each of those reads, sorted by repo, tag and
// path, with a newline after every line.
//
// It reads the pins from the checkout its first argument names, as the stage reads them: the
// `ARG <name>=<value>` lines of worker.Dockerfile, .omp-pin, and the @colbymchenry/codegraph
// dependency of packages/daemon/docker/codegraph/package.json. The tag of the Node.js release whose
// LICENSE the stage reads is the version that the Node.js inside the CodeGraph bundle prints, and no
// pin file holds it: the plugin-deps stage writes it to /out/codegraph-node-version, and the second
// argument names a copy of that file from a build of that stage. Neither the node on PATH nor ARG
// NODE_VERSION stands in for it, since the image's /opt/node is another Node.js.
//
// It resolves each tag with git ls-remote of https://github.com/<repo>.git, taking the commit an
// annotated tag peels to, and reads each file by that commit from
// https://raw.githubusercontent.com/<repo>/<commit>/<path>, one read after another, hashing the
// bytes as they arrive. It replaces the lock at the third argument whole, and only after every pin,
// tag and read succeeded; a failure names its source and leaves that file as it was.
//
// Exit codes: 0 written, 1 a pin, tag, read or write failed, 2 a usage error.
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

const usage = "usage: notices-lock <checkout root> <codegraph node version file> <lock path>"

// Where the stage's sources are: GitHub's git service, which answers the tags, and its raw content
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
	if len(args) != 3 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	root, nodeVersion, lock := args[0], args[1], args[2]
	p, err := readPins(root, nodeVersion)
	if err == nil {
		w := &writer{gitBase: githubGit, rawBase: githubRaw, client: &http.Client{}, log: stderr}
		err = w.write(ctx, requests(p), lock)
	}
	if err != nil {
		for line := range strings.Lines(err.Error()) {
			fmt.Fprintln(stderr, "notices-lock:", strings.TrimSuffix(line, "\n"))
		}
		return 1
	}
	return 0
}
