package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// checkout is one architecture's warm checkout of the repository: a partial clone of the whole
// history, every commit and tree and no blob until a checkout needs it, never a shallow one, so
// the base script and the tests that read history find what a GitHub leg's history step fetches.
type checkout struct {
	dir    string
	home   string
	url    string
	access StageAccess
	path   string
}

// gitWaitDelay bounds how long a killed git may hold its output open.
const gitWaitDelay = 10 * time.Second

// git runs git in the checkout with an environment of its own: no system or global
// configuration, no prompt, and, where withRemote is set, the request's token as a header and its
// proxy, which no file of the checkout records. Without withRemote, git reads only what the clone
// holds (GIT_NO_LAZY_FETCH), so an ancestry read never fetches the commit it names.
func (c *checkout) git(ctx context.Context, withRemote bool, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "protocol.file.allow=always"}, args...)...)
	if _, err := os.Stat(filepath.Join(c.dir, ".git")); err == nil {
		cmd.Dir = c.dir
	}
	cmd.WaitDelay = gitWaitDelay
	env := []string{"PATH=" + c.path, "HOME=" + c.home, "XDG_CONFIG_HOME=" + c.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	var secrets []string
	if !withRemote {
		env = append(env, "GIT_NO_LAZY_FETCH=1")
	} else {
		if c.access.Token != "" && !strings.HasPrefix(c.url, "file://") {
			auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + c.access.Token))
			env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
			secrets = append(secrets, c.access.Token, auth)
		}
		if p := c.access.Proxy; p != nil {
			authority, err := c.proxyAuthority(p.CA)
			if err != nil {
				return nil, err
			}
			env = append(env, "HTTPS_PROXY="+p.URL, "GIT_SSL_CAINFO="+authority, "GIT_HTTP_PROXY_AUTHMETHOD=basic")
			if u, err := url.Parse(p.URL); err == nil && u.User != nil {
				password, _ := u.User.Password()
				secrets = append(secrets, password)
			}
		}
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), context.Cause(ctx)
		}
		return stdout.Bytes(), fmt.Errorf("git %s: %w: %s", args[0], err, redact(tail(stderr.Bytes()), secrets))
	}
	return stdout.Bytes(), nil
}

// proxyAuthority is the file GIT_SSL_CAINFO names for a proxy's authority, kept in the runner's
// git home under a name of its digest.
func (c *checkout) proxyAuthority(ca string) (string, error) {
	sum := sha256.Sum256([]byte(ca))
	path := filepath.Join(c.home, "proxy-authority-"+hex.EncodeToString(sum[:16])+".pem")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if err := os.MkdirAll(c.home, 0o700); err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(c.home, ".proxy-authority-*")
	if err != nil {
		return "", err
	}
	_, err = temp.WriteString(ca)
	err = errors.Join(err, temp.Close())
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return path, err
}

// fetch brings the checkout to sha, the tip of ref: a partial clone of the origin the first
// time, then the ref and main, without their blobs, into the clone's history, and a checkout of
// sha that fetches the blobs of that one tree. A checkout that is there already is kept as it is,
// a shallow one too: the base script refuses it, and the run is red rather than repaired.
func (c *checkout) fetch(ctx context.Context, ref, sha string) error {
	if _, err := os.Stat(filepath.Join(c.dir, ".git")); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(c.dir), 0o755); err != nil {
			return err
		}
		if _, err := c.git(ctx, true, "clone", "--quiet", "--filter=blob:none", "--no-checkout", "--", c.url, c.dir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if _, err := c.git(ctx, true, "fetch", "--quiet", "--no-tags", "--filter=blob:none", "origin",
		"+refs/heads/main:refs/remotes/origin/main", "+refs/heads/"+ref+":refs/remotes/origin/"+ref); err != nil {
		return err
	}
	tip, err := c.git(ctx, false, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+ref+"^{commit}")
	if err != nil {
		return fmt.Errorf("the origin holds no branch %s: %w", ref, err)
	}
	if got := strings.TrimSpace(string(tip)); got != sha {
		return fmt.Errorf("the origin's %s is %s, not %s, the commit this run tests", ref, got, sha)
	}
	if _, err := c.git(ctx, true, "checkout", "--quiet", "--force", "--detach", sha); err != nil {
		return err
	}
	// Files a run before this one left that git does not track or ignore; ignored files, the
	// installs of the checkout, stay warm.
	_, err = c.git(ctx, false, "clean", "-ffdq")
	return err
}

// isAncestor answers whether ancestor is an ancestor of commit in the clone's own history.
func (c *checkout) isAncestor(ctx context.Context, ancestor, commit string) (bool, error) {
	_, err := c.git(ctx, false, "merge-base", "--is-ancestor", ancestor, commit)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, err
}

// history brings the run's checkout to its commit and finds the run's base, as a GitHub group
// run's targets job does: the repository's own edited-migrations-base.sh, run in the checkout on
// the staging push's event and ref, prints the merge base with main. The base is held to the
// request: the request's base must be an ancestor of the commit, and the script's base that base
// or an ancestor of it. A checkout that cannot be made is the runner's own failure, so the run is
// unavailable; a refused base is the push's, `red: base`. It answers false where no later step can
// run.
func (p *pass) history(ctx context.Context) bool {
	if err := p.checkout.fetch(ctx, p.req.Ref, p.req.SHA); err != nil {
		p.unavailable("runner_setup", "the checkout of "+p.req.SHA+": "+err.Error())
		return false
	}
	p.record("route", Passed, "")
	exit, stdout, detail := p.command(ctx, "base", p.checkout.dir, nil, ".github/scripts/edited-migrations-base.sh")
	if exit != 0 {
		p.record("base", Failed, fmt.Sprintf("edited-migrations-base.sh exited %d: %s", exit, detail))
		return false
	}
	base := strings.TrimSpace(string(stdout))
	if !commitID.MatchString(base) {
		p.record("base", Failed, fmt.Sprintf("edited-migrations-base.sh printed %q, not a commit id", base))
		return false
	}
	for _, rule := range []struct{ ancestor, commit, refusal string }{
		{p.req.Base, p.req.SHA, "the request's base " + p.req.Base + " is no ancestor of " + p.req.SHA},
		{base, p.req.Base, "the script's base " + base + " is neither the request's base " + p.req.Base + " nor an ancestor of it"},
	} {
		if rule.ancestor == rule.commit {
			continue
		}
		ok, err := p.checkout.isAncestor(ctx, rule.ancestor, rule.commit)
		if err != nil {
			p.record("base", Failed, "git could not read whether "+rule.ancestor+" is an ancestor of "+rule.commit+": "+err.Error())
			return false
		}
		if !ok {
			p.record("base", Failed, rule.refusal)
			return false
		}
	}
	p.base = base
	p.record("base", Passed, base)
	return true
}

// changeSince is the change from base to head as git names it: each added, modified or deleted
// path, renames read as a deletion and an addition, as merge-bot-check untouched reads a group's
// change.
func (c *checkout) changeSince(ctx context.Context, base, head string) (added, modified, removed []string, err error) {
	out, err := c.git(ctx, false, "diff", "--no-renames", "--name-status", "-z", base, head, "--")
	if err != nil {
		return nil, nil, nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil, nil, nil
	}
	if len(fields)%2 != 0 {
		return nil, nil, nil, fmt.Errorf("git diff %s %s printed %d fields, not status and path pairs", base, head, len(fields))
	}
	for i := 0; i < len(fields); i += 2 {
		switch status, path := fields[i], fields[i+1]; status {
		case "A":
			added = append(added, path)
		case "M", "T":
			modified = append(modified, path)
		case "D":
			removed = append(removed, path)
		default:
			return nil, nil, nil, fmt.Errorf("git diff %s %s: status %q of %s is none of A, M, T or D", base, head, status, path)
		}
	}
	return added, modified, removed, nil
}

// tail is the last 2 KiB of a command's output, where its reason is.
func tail(b []byte) string {
	b = bytes.TrimSpace(b)
	if len(b) > 2048 {
		b = b[len(b)-2048:]
	}
	return string(b)
}

func redact(s string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, redacted)
		}
	}
	return s
}
