package fetch

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// repoURL is the address a GitHub repository is fetched from; a test points it at a local one.
var repoURL = func(repo string) string { return "https://github.com/" + repo }

var (
	// repoPart is one part of owner/name, as GitHub allows them.
	repoPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	// commitSHA is a full SHA-1 commit name, the only form a `uses:` pin is held to.
	commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Action returns the directory of the action repo (owner/name, such as dorny/paths-filter) at
// commit sha, as a workflow's `uses: <repo>@<sha>` runs it: the tree of that commit, which holds
// its action.yml and the dist/ it runs, with no .git. A commit with no action.yml or
// action.yaml is refused.
func (c Cache) Action(ctx context.Context, repo, sha string) (string, error) {
	return c.repoAt(ctx, repo, sha, func(dir string) error {
		for _, f := range []string{"action.yml", "action.yaml"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
				return nil
			}
		}
		return fmt.Errorf("%s at %s holds no action.yml or action.yaml, so it is no action", repo, sha)
	})
}

// repoAt returns the directory holding the tree of the GitHub repository repo at commit sha,
// exported without its .git, where check (if not nil) accepts it. git fetches that one commit by
// its SHA, and the fetched object must be that commit: git's object hashes are the check of
// every byte. The tree is exported with `git archive`, which applies the tree's export-ignore and
// export-subst attributes as GitHub's archive of a commit, the tarball the runner downloads an
// action as, does too. git runs with no system or global configuration, so neither a user's
// setting nor a credential helper reaches it.
func (c Cache) repoAt(ctx context.Context, repo, sha string, check func(string) error) (string, error) {
	owner, repoName, ok := strings.Cut(repo, "/")
	if !ok || !repoPart.MatchString(owner) || !repoPart.MatchString(repoName) ||
		owner == "." || owner == ".." || repoName == "." || repoName == ".." {
		return "", fmt.Errorf("repository %q is not owner/name", repo)
	}
	if !commitSHA.MatchString(sha) {
		return "", fmt.Errorf("%s at %q: a commit is named by its full 40-hex SHA, and no other name", repo, sha)
	}
	url := repoURL(repo)
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "file://") {
		return "", fmt.Errorf("%s is fetched from %s, and fetch reads only HTTPS", repo, url)
	}
	dir, err := c.install(path.Join("repo", repo, sha), func(tmp string) error {
		// Beside the export, under the name install sweeps when a killed fetch leaves it.
		gitDir, err := os.MkdirTemp(filepath.Dir(tmp), ".tmp-"+sha+"-git-")
		if err != nil {
			return err
		}
		defer removeAll(gitDir)
		if _, err := git(ctx, "", "init", "--quiet", "--bare", "--template=", gitDir); err != nil {
			return err
		}
		if _, err := git(ctx, gitDir, "fetch", "--quiet", "--depth=1", "--no-tags", "--", url, sha); err != nil {
			return err
		}
		got, err := git(ctx, gitDir, "rev-parse", "--verify", "--end-of-options", "FETCH_HEAD^{commit}")
		if err != nil {
			return err
		}
		if got = strings.TrimSpace(got); got != sha {
			return fmt.Errorf("fetched %s at %s, and the commit it names is %s: refused", url, sha, got)
		}
		archive := filepath.Join(gitDir, "tree.tar")
		if _, err := git(ctx, gitDir, "archive", "--format=tar", "--output="+archive, sha); err != nil {
			return err
		}
		if err := extractTree(archive, tmp); err != nil {
			return fmt.Errorf("export %s at %s: %w", repo, sha, err)
		}
		if check != nil {
			return check(tmp)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if check != nil {
		if err := check(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// extractTree extracts the tar archive, git archive's export of a tree, into dir.
func extractTree(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := applyLayer(root, f, layerOptions{}); err != nil {
		return err
	}
	return checkLinks(root)
}

// git runs git with args, against the repository gitDir where it is not "", and returns its
// standard output. A failure names the command and git's own words.
func git(ctx context.Context, gitDir string, args ...string) (string, error) {
	argv := []string{"git"}
	if gitDir != "" {
		argv = append(argv, "--git-dir="+gitDir)
	}
	argv = append(argv, args...)
	command := strings.Join(argv, " ")
	r, err := proc.RunCommand(ctx, proc.Command{ID: "fetch-git", Args: argv, Env: gitEnv(), Timeout: 10 * time.Minute})
	if err != nil {
		return "", err
	}
	if r.Incomplete != "" {
		return "", fmt.Errorf("%s: %s", command, r.Incomplete)
	}
	if r.ExitCode != 0 {
		return "", fmt.Errorf("%s exited %d: %s", command, r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	return r.Stdout, nil
}

// gitEnv is the whole environment git runs with: no system or global configuration, no prompt,
// and from this process only what finds programs and reaches the network.
func gitEnv() []string {
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
