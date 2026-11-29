package conflicts

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// maintainEvery is how many comparisons a repository runs between two maintenance passes. Each
// comparison writes its merge results into the shared object store as loose objects, and each
// blob a merge lacks arrives from the promisor remote as a pack of its own, so without a pass the
// volume and the pack count grow with the worker's uptime. A pass over a blobless clone of
// cybermonklabs/legion (155 MB, one pack) took 4.2 s on a development machine.
var maintainEvery int64 = 256

// maintainTimeout bounds one maintenance pass, which no request's deadline governs.
const maintainTimeout = 10 * time.Minute

// A repository is one owner/name's bare, blobless clone. fetch serializes fetches and
// maintenance. objects lets comparisons read and write the shared object store together, and
// gives a maintenance pass the store alone. Each comparison keeps its refs in a bare repository
// of its own under scratch, so simultaneous questions cannot move each other's change, priority
// and landed names, which also label conflict markers.
type repository struct {
	fetch       sync.Mutex
	objects     sync.RWMutex
	comparisons atomic.Int64
	dir         string
	scratch     string
	home        string
	url         string
	fileOrigin  bool
}

type gitRunner struct {
	repo       *repository
	dir, token string
	shared     bool
}

// repository answers the clone of repo, refusing a repo that is not exactly <owner>/<name>
// (parseRepo) or whose directory would leave the git root. An owner never starts with a dot, so
// the clones cannot meet the worker's own .home and .comparisons directories.
func (h *handler) repository(repo string) (*repository, error) {
	repo, err := parseRepo(repo)
	if err != nil {
		return nil, err
	}
	h.reposMu.Lock()
	defer h.reposMu.Unlock()
	if r := h.repos[repo]; r != nil {
		return r, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	dir := filepath.Join(h.gitDir, owner, name)
	if rel, err := filepath.Rel(h.gitDir, dir); err != nil || !filepath.IsLocal(rel) || rel != filepath.Join(owner, name) {
		return nil, errors.New("repo's clone directory would leave the worker's git directory")
	}
	r := &repository{
		dir:        dir,
		scratch:    filepath.Join(h.gitDir, ".comparisons"),
		home:       filepath.Join(h.gitDir, ".home"),
		url:        h.origin + "/" + repo + ".git",
		fileOrigin: strings.HasPrefix(h.origin, "file://"),
	}
	h.repos[repo] = r
	return r, nil
}

// prepare makes the clone on first use and fetches each commit it does not hold, with its history
// and no file contents.
func (r *repository) prepare(ctx context.Context, token string, shas ...string) error {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	for _, dir := range []string{r.home, r.scratch, r.dir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("prepare the worker's git directories: %w", err)
		}
	}
	g := gitRunner{repo: r, dir: r.dir, token: token}
	if _, err := os.Stat(filepath.Join(r.dir, "HEAD")); errors.Is(err, os.ErrNotExist) {
		if _, err := g.run(ctx, nil, "init", "--bare", "--quiet", "--template=", "--", r.dir); err != nil {
			return err
		}
		for _, pair := range [][2]string{{"remote.origin.url", r.url}, {"remote.origin.promisor", "true"}, {"remote.origin.partialclonefilter", "blob:none"}} {
			if _, err := g.run(ctx, nil, "config", "--", pair[0], pair[1]); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	missing := make([]string, 0, len(shas))
	seen := map[string]bool{}
	for _, sha := range shas {
		if sha == "" || seen[sha] {
			continue
		}
		seen[sha] = true
		// A probe must not let the promisor fetch before the explicit filtered fetch.
		if _, err := g.execute(ctx, nil, []string{"GIT_NO_LAZY_FETCH=1"}, "cat-file", "-e", "--", sha+"^{commit}"); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			missing = append(missing, sha)
		}
	}
	if len(missing) > 0 {
		_, err := g.run(ctx, nil, append([]string{"fetch", "--no-tags", "--filter=blob:none", "--", "origin"}, missing...)...)
		return err
	}
	return nil
}

// judge answers q in a comparison repository of its own, and after every maintainEvery
// comparisons runs a maintenance pass before it returns.
func (r *repository) judge(ctx context.Context, token, base string, q Question) (string, []string, error) {
	verdict, files, err := r.judgeShared(ctx, token, base, q)
	if r.comparisons.Add(1)%maintainEvery == 0 {
		maintainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maintainTimeout)
		defer cancel()
		if err := r.maintain(maintainCtx); err != nil {
			slog.Warn("merge window: a maintenance pass failed", "repository", r.dir, "error", err)
		}
	}
	return verdict, files, err
}

func (r *repository) judgeShared(ctx context.Context, token, base string, q Question) (string, []string, error) {
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := os.MkdirTemp(r.scratch, "comparison-")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	g := &gitRunner{repo: r, dir: dir, token: token, shared: true}
	if _, err := g.run(ctx, nil, "init", "--bare", "--quiet", "--template=", "--", dir); err != nil {
		return "", nil, err
	}
	return g.judge(ctx, base, q)
}

// maintain repacks every fetched object into one promisor pack and deletes the loose objects.
// Only comparisons write loose objects, since a fetch from a promisor remote always keeps its
// pack, so the pass deletes merge results alone. It holds the fetch lock and the store alone:
// no fetch or comparison runs meanwhile.
func (r *repository) maintain(ctx context.Context) error {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	r.objects.Lock()
	defer r.objects.Unlock()
	g := gitRunner{repo: r, dir: r.dir}
	if _, err := g.run(ctx, nil, "repack", "-a", "-d", "-q"); err != nil {
		return err
	}
	loose, err := filepath.Glob(filepath.Join(r.dir, "objects", "[0-9a-f][0-9a-f]"))
	if err != nil {
		return err
	}
	for _, dir := range loose {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

// execute is the only entry to git. No token is in argv, persisted config, or
// error output. Lazy promisor blob reads inherit the same per-request header.
// git's environment is this function's alone, none of the worker's own: no variable of the process
// (a GIT_DIR, a HOME, a locale, a proxy) changes what git reads, runs or prints, and Dispatch reads
// its environment only through cmd/dispatch's settings table (internal/textcheck). git finds its
// own helpers through its exec path, which it puts first on its children's PATH.
func (g *gitRunner) execute(ctx context.Context, stdin []byte, extraEnv []string, args ...string) ([]byte, error) {
	config := []string{"-c", "core.hooksPath=/dev/null", "-c", "merge.renormalize=false", "-c", "core.fsmonitor=false", "-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "credential.helper=", "-c", "core.attributesFile=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	if g.repo.fileOrigin {
		config = append(config, "-c", "protocol.file.allow=always")
	}
	if g.shared {
		config = append(config, "-c", "remote.origin.url="+g.repo.url, "-c", "remote.origin.promisor=true", "-c", "remote.origin.partialclonefilter=blob:none")
	}
	cmd := exec.CommandContext(ctx, "git", append(config, args...)...)
	cmd.Dir = g.dir
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + g.repo.home, "XDG_CONFIG_HOME=" + g.repo.home, "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "LC_ALL=C", "GIT_AUTHOR_NAME=CI test", "GIT_AUTHOR_EMAIL=ci-test@example.com", "GIT_COMMITTER_NAME=CI test", "GIT_COMMITTER_EMAIL=ci-test@example.com", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
	if g.shared {
		env = append(env, "GIT_OBJECT_DIRECTORY="+filepath.Join(g.repo.dir, "objects"))
	}
	if g.token != "" {
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
	}
	cmd.Env = append(env, extraEnv...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		message := strings.TrimSpace(stderr.String())
		if g.token != "" {
			message = strings.ReplaceAll(message, g.token, "[redacted]")
			message = strings.ReplaceAll(message, base64.StdEncoding.EncodeToString([]byte("x-access-token:"+g.token)), "[redacted]")
		}
		if len(message) > 2048 {
			message = message[:2048]
		}
		return stdout.Bytes(), &gitError{cause: err, message: message}
	}
	return stdout.Bytes(), nil
}

func (g *gitRunner) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return g.execute(ctx, stdin, nil, args...)
}

type gitError struct {
	cause   error
	message string
}

func (e *gitError) Error() string {
	if e.message == "" {
		return "git: " + e.cause.Error()
	}
	return "git: " + e.message
}

func (e *gitError) Unwrap() error { return e.cause }

func exitOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}
