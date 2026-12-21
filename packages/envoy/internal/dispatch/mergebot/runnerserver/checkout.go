package runnerserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// checkout is one fixed checkout of the repository on the volume and the server-owned mirror its
// origin names. Both are partial clones of the whole history, every commit and tree and the files
// a run needs, never a shallow one, so the base script and the checks that read history find what
// a GitHub leg's history step fetches. The server writes their git data; the staging user writes
// the working tree, reads the git data, and writes none of it but the history lock.
type checkout struct {
	dir string
	// mirror is the bare mirror the checkout's origin names, which the server updates only before
	// a staging, so every check of a staging reads the same refs.
	mirror string
	// url is the repository's, which only the server's fetches reach, with read's token.
	url  string
	read runner.ReadAccess
	path string
	user stagingUser
}

// gitWaitDelay bounds how long a killed git may hold its output open.
const gitWaitDelay = 10 * time.Second

// releaseTags are the refs a check reads beside main and the staging's own: the release tags that
// packages/envoy/scripts/dispatch-build-prepare.sh resolves, as the GitHub leg's history step
// (.github/scripts/fetch-main-history.sh) fetches them.
const releaseTags = "refs/tags/legion-envoy-v*"

// upstream is the remote of a record checkout that names the repository itself, which a record run
// fetches from while a staging holds the mirror's refs still.
const upstream = "upstream"

// historyLock is the lock packages/envoy/scripts/dispatch-build-prepare.sh takes in the checkout's
// git directory, the one file of it the staging user writes.
const historyLock = "dispatch-build-history.lock"

// git runs git in dir as the server, with an environment of its own: no system or global
// configuration, no prompt, and no hook. Where remote is set, the command reaches the repository,
// with the request's token as a header that no file records; otherwise it reads only what the
// repositories on the volume hold (GIT_NO_LAZY_FETCH), the mirror's upload-pack too, so a read
// never fetches what the server has not.
func (c *checkout) git(ctx context.Context, dir string, remote bool, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Dir = dir
	cmd.WaitDelay = gitWaitDelay
	env := []string{"PATH=" + c.path, "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	var secrets []string
	if !remote {
		env = append(env, "GIT_NO_LAZY_FETCH=1")
	} else if c.read.Token != "" && !strings.HasPrefix(c.url, "file://") {
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + c.read.Token))
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
		secrets = append(secrets, c.read.Token, auth)
	}
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := children.run(cmd); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), context.Cause(ctx)
		}
		verb := args[0]
		if verb == "-c" && len(args) > 2 {
			verb = args[2]
		}
		return stdout.Bytes(), fmt.Errorf("git %s: %w: %s", verb, err, redact(tail(stderr.Bytes()), secrets))
	}
	return stdout.Bytes(), nil
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// refspecs fetch main, the run's ref and the release tags, each branch under heads.
func refspecs(ref, heads string) []string {
	specs := []string{"+refs/heads/main:" + heads + "main"}
	if ref != "main" {
		specs = append(specs, "+refs/heads/"+ref+":"+heads+ref)
	}
	return append(specs, "+"+releaseTags+":"+releaseTags)
}

// syncMirror brings the mirror to the repository's main, ref and release tags, without their
// files: a partial clone the first time, never a shallow one.
func (c *checkout) syncMirror(ctx context.Context, ref string) error {
	if ok, err := exists(c.mirror); err != nil {
		return err
	} else if !ok {
		if _, err := c.git(ctx, "", true, nil, "clone", "--quiet", "--bare", "--filter=blob:none", "--single-branch", "--branch=main", "--no-tags",
			"--config=core.sharedRepository=0644", "--config=uploadpack.allowFilter=true", "--config=uploadpack.allowAnySHA1InWant=true", "--", c.url, c.mirror); err != nil {
			return err
		}
	}
	_, err := c.git(ctx, c.mirror, true, nil, append([]string{"fetch", "--quiet", "--no-tags", "--filter=blob:none", "origin"}, refspecs(ref, "refs/heads/")...)...)
	return err
}

// syncCheckout brings the checkout's history to the mirror's main, ref and release tags, without
// their files: a partial clone of the mirror the first time. A checkout that is there already is
// kept as it is, a shallow one too: the base script refuses it, and the run is red rather than
// repaired. fromUpstream fetches from the repository itself in place of the mirror, for a record
// run while a staging holds the mirror still.
func (c *checkout) syncCheckout(ctx context.Context, ref string, fromUpstream bool) error {
	if err := c.user.share(c.dir); err != nil {
		return err
	}
	git := filepath.Join(c.dir, ".git")
	if ok, err := exists(git); err != nil {
		return err
	} else if !ok {
		if _, err := c.git(ctx, c.dir, false, nil, "clone", "--quiet", "--filter=blob:none", "--no-checkout", "--single-branch", "--branch=main", "--no-tags",
			"--config=core.sharedRepository=0644", "--", "file://"+c.mirror, c.dir); err != nil {
			return err
		}
	}
	if _, err := c.git(ctx, c.dir, false, nil, "remote", "set-url", "origin", "file://"+c.mirror); err != nil {
		return err
	}
	if err := c.stagingLock(); err != nil {
		return err
	}
	source := "origin"
	if fromUpstream {
		if err := c.upstreamRemote(ctx); err != nil {
			return err
		}
		source = upstream
	}
	_, err := c.git(ctx, c.dir, fromUpstream, nil, append([]string{"fetch", "--quiet", "--no-tags", "--filter=blob:none", source}, refspecs(ref, "refs/remotes/origin/")...)...)
	return err
}

// upstreamRemote names the repository as the checkout's remote upstream, without its token.
func (c *checkout) upstreamRemote(ctx context.Context) error {
	if _, err := c.git(ctx, c.dir, false, nil, "config", "remote."+upstream+".url", c.url); err != nil {
		return err
	}
	_, err := c.git(ctx, c.dir, false, nil, "config", "remote."+upstream+".promisor", "true")
	return err
}

// stagingLock makes the history lock the staging user's, the one file of the git data it writes.
func (c *checkout) stagingLock() error {
	lock := filepath.Join(c.dir, ".git", historyLock)
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if c.user.other() {
		return os.Lchown(lock, c.user.uid, c.user.gid)
	}
	return nil
}

// fetchFiles fetches into repo every file of commits it lacks, from its remote source: the commits'
// whole trees, as a lazy fetch would at each read of one of their files, which the staging user's
// git cannot make, since it writes no git data.
func (c *checkout) fetchFiles(ctx context.Context, repo, source string, remote bool, commits []string) error {
	listed, err := c.git(ctx, repo, false, []byte(strings.Join(commits, "\n")+"\n"), "rev-list", "--objects", "--no-walk", "--missing=print", "--stdin")
	if err != nil {
		return err
	}
	var missing bytes.Buffer
	for line := range strings.Lines(string(listed)) {
		if oid, ok := strings.CutPrefix(strings.TrimSpace(line), "?"); ok {
			missing.WriteString(oid + "\n")
		}
	}
	if missing.Len() == 0 {
		return nil
	}
	_, err = c.git(ctx, repo, remote, missing.Bytes(), "-c", "fetch.negotiationAlgorithm=noop", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head",
		"--recurse-submodules=no", "--filter=blob:none", "--stdin", source)
	return err
}

// reset puts the checkout at sha with no untracked or ignored file, and hands its working tree to
// the staging user.
func (c *checkout) reset(ctx context.Context, sha string) error {
	if _, err := c.git(ctx, c.dir, false, nil, "checkout", "--quiet", "--force", "--detach", sha); err != nil {
		return err
	}
	if _, err := c.git(ctx, c.dir, false, nil, "clean", "-ffdxq"); err != nil {
		return err
	}
	return c.user.ownTree(c.dir, filepath.Join(c.dir, ".git"))
}
