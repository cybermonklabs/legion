package runnerserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// history brings the run's checkout to its commit and finds the run's base, as a GitHub group
// run's targets job does: the repository's own edited-migrations-base.sh, run as the staging user
// in the checkout on the push's event and ref, prints the merge base with main (the first parent,
// for a push to main). The base is held to the request: the request's base must be an ancestor of
// the commit, and the script's base that base or an ancestor of it. Then, before the staging's
// code runs, the checkout gets every file a check reads from history: those of the base, of each
// first-parent commit from the base to the commit, of main and of each release tag, so a check's
// own read of origin finds nothing to fetch. A checkout that cannot be made is the runner's own
// failure, so the run is unavailable; a refused base is the push's, `red: base`. It answers false
// where no later step can run.
func (p *pass) history(ctx context.Context) bool {
	mirror, release := p.r.holdMirror(p.recordRun)
	defer release()
	if err := p.fetch(ctx, mirror); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, "the checkout of "+p.req.SHA+": "+err.Error())
		return false
	}
	p.record("route", runner.Passed, "")
	exit, stdout, detail := p.command(ctx, "base", p.checkout.dir, nil, ".github/scripts/edited-migrations-base.sh")
	if exit != 0 {
		p.record("base", runner.Failed, fmt.Sprintf("edited-migrations-base.sh exited %d: %s", exit, detail))
		return false
	}
	base := strings.TrimSpace(string(stdout))
	if !commitID.MatchString(base) {
		p.record("base", runner.Failed, fmt.Sprintf("edited-migrations-base.sh printed %q, not a commit id", base))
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
			p.record("base", runner.Failed, "git could not read whether "+rule.ancestor+" is an ancestor of "+rule.commit+": "+err.Error())
			return false
		}
		if !ok {
			p.record("base", runner.Failed, rule.refusal)
			return false
		}
	}
	if err := p.fetchHistoryFiles(ctx, mirror, base); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, "the files of the history from "+base+" to "+p.req.SHA+": "+err.Error())
		return false
	}
	p.base = base
	p.record("base", runner.Passed, base)
	return true
}

// holdMirror holds the mirror for a run's history: a staging's always, waiting for a record run's
// fetch to end; a record run's only while no staging is in flight and no other run holds it, since
// a staging's checks read the mirror's refs as its history step left them. It answers whether the
// run fetches through the mirror, and the release of its hold.
func (r *Runner) holdMirror(record bool) (bool, func()) {
	if !record {
		r.mirror.Lock()
		return true, r.mirror.Unlock
	}
	r.mu.Lock()
	staging := r.activeStaging != nil
	r.mu.Unlock()
	if staging || !r.mirror.TryLock() {
		return false, func() {}
	}
	return true, r.mirror.Unlock
}

// fetch brings the checkout to the run's commit: the mirror's history first, where the run fetches
// through it, then the checkout's, the files of the commit's tree and of main's, which leaveMain
// may put back, and the checkout reset to the commit. A staging tests the tip of its ref; a record
// run a commit of main's history.
func (p *pass) fetch(ctx context.Context, mirror bool) error {
	c := p.checkout
	if mirror {
		if err := c.syncMirror(ctx, p.req.Ref); err != nil {
			return err
		}
	}
	if err := c.syncCheckout(ctx, p.req.Ref, !mirror); err != nil {
		return err
	}
	tips := map[string]string{}
	for _, ref := range []string{p.req.Ref, "main"} {
		tip, err := c.git(ctx, c.dir, false, nil, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+ref+"^{commit}")
		if err != nil {
			return fmt.Errorf("the origin holds no branch %s: %w", ref, err)
		}
		tips[ref] = strings.TrimSpace(string(tip))
	}
	if p.recordRun {
		if ok, err := c.isAncestor(ctx, p.req.SHA, tips["main"]); err != nil || !ok {
			return fmt.Errorf("the origin's main %s does not hold %s, the commit this run records: %v", tips["main"], p.req.SHA, err)
		}
	} else if tips[p.req.Ref] != p.req.SHA {
		return fmt.Errorf("the origin's %s is %s, not %s, the commit this run tests", p.req.Ref, tips[p.req.Ref], p.req.SHA)
	}
	if err := p.fetchFiles(ctx, mirror, []string{p.req.SHA, tips["main"]}); err != nil {
		return err
	}
	return c.reset(ctx, p.req.SHA)
}

// fetchHistoryFiles fetches every file of the base, of each first-parent commit from the base to
// the run's commit, of main and of each release tag.
func (p *pass) fetchHistoryFiles(ctx context.Context, mirror bool, base string) error {
	c := p.checkout
	line, err := c.git(ctx, c.dir, false, nil, "rev-list", "--first-parent", p.req.SHA, "^"+base)
	if err != nil {
		return err
	}
	refs, err := c.git(ctx, c.dir, false, nil, "for-each-ref", "--format=%(objectname)", "refs/remotes/origin/main", releaseTags)
	if err != nil {
		return err
	}
	commits := append(append([]string{base}, strings.Fields(string(line))...), strings.Fields(string(refs))...)
	return p.fetchFiles(ctx, mirror, commits)
}

// fetchFiles fetches every file of commits into the mirror, where the run fetches through it, and
// then into the checkout from its origin; or, where it does not, into the checkout from the
// repository itself.
func (p *pass) fetchFiles(ctx context.Context, mirror bool, commits []string) error {
	c := p.checkout
	if !mirror {
		return c.fetchFiles(ctx, c.dir, upstream, true, commits)
	}
	if err := c.fetchFiles(ctx, c.mirror, "origin", true, commits); err != nil {
		return err
	}
	return c.fetchFiles(ctx, c.dir, "origin", false, commits)
}

// isAncestor answers whether ancestor is an ancestor of commit in the checkout's own history.
func (c *checkout) isAncestor(ctx context.Context, ancestor, commit string) (bool, error) {
	_, err := c.git(ctx, c.dir, false, nil, "merge-base", "--is-ancestor", ancestor, commit)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, err
}

// changeSince is the change from base to head as git names it: each added, modified or deleted
// path, renames read as a deletion and an addition, as merge-bot-check untouched reads a group's
// change.
func (c *checkout) changeSince(ctx context.Context, base, head string) (added, modified, removed []string, err error) {
	out, err := c.git(ctx, c.dir, false, nil, "diff", "--no-renames", "--name-status", "-z", base, head, "--")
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
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}
