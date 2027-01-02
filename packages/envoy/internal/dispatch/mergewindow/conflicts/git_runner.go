package conflicts

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type BlobExperimentKey struct{}

type BlobExperiment struct {
	Prefetch   bool
	MergeTrace func(fetches int, err error)
}

func (g *gitRunner) traceMergeFetches(record func(int, error)) ([]string, func()) {
	file, err := os.CreateTemp(g.repo.scratch, "merge-trace-")
	if err != nil {
		record(0, err)
		return nil, func() {}
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(file.Name())
		record(0, err)
		return nil, func() {}
	}
	return []string{"GIT_TRACE2_EVENT=" + file.Name()}, func() {
		defer os.Remove(file.Name())
		fetches, err := mergeFetches(file.Name())
		record(fetches, err)
	}
}

func mergeFetches(path string) (int, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	scan := bufio.NewScanner(file)
	scan.Buffer(nil, 1<<20)
	var started bool
	var fetches int
	for scan.Scan() {
		var event struct {
			Kind string   `json:"event"`
			Args []string `json:"argv"`
		}
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil {
			return 0, errors.New("invalid Git trace event")
		}
		switch event.Kind {
		case "start":
			started = started || slices.Contains(event.Args, "merge-tree")
		case "child_start":
			if slices.Contains(event.Args, "fetch") {
				fetches++
			}
		}
	}
	if err := scan.Err(); err != nil {
		return 0, err
	}
	if !started {
		return 0, errors.New("Git trace contains no merge-tree start")
	}
	return fetches, nil
}

type gitRunner struct {
	repo      *repository
	dir       string
	via       remote
	shared    bool
	unchanged bool
}

type remote struct {
	token string
	proxy *Proxy
}

func (g *gitRunner) execute(ctx context.Context, stdin []byte, withRemote bool, args ...string) ([]byte, error) {
	return g.executeTo(ctx, stdin, nil, withRemote, args...)
}

func (g *gitRunner) executeTo(ctx context.Context, stdin []byte, stdout io.Writer, withRemote bool, args ...string) ([]byte, error) {
	config := []string{"-c", "core.hooksPath=/dev/null", "-c", "merge.renormalize=false", "-c", "core.fsmonitor=false", "-c", "protocol.allow=never", "-c", "credential.helper=", "-c", "core.attributesFile=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	if withRemote {
		config = append(config, "-c", "protocol.https.allow=always", "-c", "remote.origin.url="+g.repo.url, "-c", "remote.origin.promisor=true", "-c", "remote.origin.partialclonefilter=blob:none")
		if g.repo.fileOrigin {
			config = append(config, "-c", "protocol.file.allow=always")
		}
		if g.repo.httpOrigin {
			config = append(config, "-c", "protocol.http.allow=always")
		}
		if sub := gitSubcommand(args); sub != "fetch" && sub != "push" && g.repo.stall > 0 {
			config = append(config, "-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime="+strconv.Itoa(max(1, int(g.repo.stall/time.Second))))
		}
	}
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + g.repo.home, "XDG_CONFIG_HOME=" + g.repo.home, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(g.repo.home), "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "LC_ALL=C", "GIT_AUTHOR_NAME=CI test", "GIT_AUTHOR_EMAIL=ci-test@example.com", "GIT_COMMITTER_NAME=CI test", "GIT_COMMITTER_EMAIL=ci-test@example.com", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
	if g.shared {
		env = append(env, "GIT_OBJECT_DIRECTORY="+g.repo.store(), "GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(g.repo.dir, "objects"))
	}
	var auth string
	if withRemote && g.via.token != "" {
		auth = base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.via.token))
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
	}
	var proxyPassword string
	if withRemote && g.via.proxy != nil {
		authority, err := g.repo.proxyAuthority(g.via.proxy.CA)
		if err != nil {
			return nil, err
		}
		env = append(env, "HTTPS_PROXY="+g.via.proxy.URL, "GIT_SSL_CAINFO="+authority, "GIT_HTTP_PROXY_AUTHMETHOD=basic")
		proxyPassword = g.via.proxy.password()
	} else if withRemote && g.repo.relay != "" {
		env = append(env, "HTTPS_PROXY="+g.repo.relay)
	}
	probe, _ := ctx.Value(BlobExperimentKey{}).(*BlobExperiment)
	if probe != nil && probe.MergeTrace != nil && gitSubcommand(args) == "merge-tree" {
		trace, done := g.traceMergeFetches(probe.MergeTrace)
		defer done()
		env = append(env, trace...)
	}
	started := time.Now()
	out, err := GitCommand{Dir: g.dir, Env: env, Config: config, Stdin: stdin, Stdout: stdout}.Run(ctx, args...)
	g.repo.recordGit(gitSubcommand(args), time.Since(started))
	if failed, ok := errors.AsType[*GitError](err); ok {
		message := failed.Message
		for _, secret := range []string{g.via.token, auth, proxyPassword} {
			if secret != "" {
				message = strings.ReplaceAll(message, secret, "[redacted]")
			}
		}
		if len(message) > 2048 {
			message = message[:2048]
		}
		return out, &GitError{Cause: failed.Cause, Message: message}
	}
	return out, err
}

func (g *gitRunner) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return g.execute(ctx, stdin, true, args...)
}

func (g *gitRunner) runTo(ctx context.Context, stdin []byte, stdout io.Writer, args ...string) error {
	_, err := g.executeTo(ctx, stdin, stdout, true, args...)
	return err
}

func (g *gitRunner) local(ctx context.Context, args ...string) ([]byte, error) {
	return g.execute(ctx, nil, false, args...)
}

func (g *gitRunner) isAncestor(ctx context.Context, ancestor, commit string) (bool, error) {
	_, err := g.run(ctx, nil, "merge-base", "--is-ancestor", "--", ancestor, commit)
	if err == nil {
		return true, nil
	}
	if ExitedOne(err) {
		return false, nil
	}
	return false, err
}

func (g *gitRunner) initBare(ctx context.Context) error {
	_, err := g.local(ctx, "init", "--bare", "--quiet", "--template=", "--object-format="+g.repo.objectFormat(), "--", g.dir)
	return err
}

func (r *repository) proxyAuthority(ca string) (string, error) {
	sum := sha256.Sum256([]byte(ca))
	path := filepath.Join(r.home, "proxy-authority-"+hex.EncodeToString(sum[:16])+".pem")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	temp, err := os.CreateTemp(r.home, ".proxy-authority-*")
	if err != nil {
		return "", fmt.Errorf("write the proxy's authority: %w", err)
	}
	_, err = temp.WriteString(ca)
	err = errors.Join(err, temp.Close())
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
		return "", fmt.Errorf("write the proxy's authority: %w", err)
	}
	return path, nil
}
