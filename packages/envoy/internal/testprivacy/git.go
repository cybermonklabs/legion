//go:build privacyharness

package testprivacy

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type gitRepository struct {
	mu         sync.Mutex
	repository Repository
	pullsFile  string
}

// gitEnvironment is deliberately not os.Environ: no role's GIT_DIR, credential,
// helper, proxy or configuration can affect a fixture repository or its backend.
func (p *Peer) gitEnvironment() []string {
	return []string{"PATH=" + filepath.Dir(p.config.Git) + ":/usr/bin:/bin", "HOME=" + p.config.Root, "XDG_CONFIG_HOME=" + p.config.Root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
}

func (p *Peer) git(repo *gitRepository, input string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	argv := append([]string{"--git-dir=" + repo.repository.BareDir}, args...)
	cmd := exec.CommandContext(ctx, p.config.Git, argv...)
	cmd.Dir = p.config.Root
	cmd.Env = p.gitEnvironment()
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	status := 0
	if err != nil {
		status = 1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			status = exit.ExitCode()
		}
	}
	p.record(Event{Kind: "command", Repository: repo.repository.Name, Command: append([]string{"git"}, args...), Status: status})
	// A git failure's stderr is intentionally not relayed. A revision, message
	// or hook could make it contain a credential supplied by the case.
	if err != nil {
		return "", errors.New("fixture git command failed")
	}
	return strings.TrimSpace(string(out)), nil
}

func (p *Peer) addRepository(r Repository) error {
	if r.DefaultBranch == "" {
		r.DefaultBranch = "main"
	}
	if r.BareDir == "" {
		r.BareDir = filepath.Join(p.config.Root, "repositories", r.Name+".git")
	}
	repo := &gitRepository{repository: r, pullsFile: filepath.Join(p.config.Root, strings.ReplaceAll(r.Name, "/", "-")+"-pulls.json")}
	if _, err := os.Stat(r.BareDir); errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(filepath.Dir(r.BareDir), 0700); err != nil {
			return err
		}
		if _, err = p.git(repo, "", "init", "--bare", "--quiet", "--initial-branch="+r.DefaultBranch); err != nil {
			return err
		}
		tree, err := p.git(repo, "", "mktree")
		if err != nil {
			return err
		}
		commit, err := p.git(repo, "fixture initial commit\n", "commit-tree", tree)
		if err != nil {
			return err
		}
		if _, err = p.git(repo, "", "update-ref", "refs/heads/"+r.DefaultBranch, commit); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	bare, err := p.git(repo, "", "rev-parse", "--is-bare-repository")
	if err != nil || bare != "true" {
		return errors.New("fixture origin must be bare")
	}
	if !p.validBranch(repo, r.DefaultBranch) {
		return errors.New("invalid fixture default branch")
	}
	if _, err = p.git(repo, "", "config", "http.receivepack", "true"); err != nil {
		return err
	}
	if _, err = p.git(repo, "", "config", "core.hooksPath", "/dev/null"); err != nil {
		return err
	}
	p.repositories[r.Name] = repo
	return nil
}

func (p *Peer) refs(repo *gitRepository) (map[string]string, error) {
	out, err := p.git(repo, "", "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		ref, sha, ok := strings.Cut(line, " ")
		if !ok || !objectPattern.MatchString(sha) {
			return nil, errors.New("invalid fixture ref")
		}
		refs[ref] = sha
	}
	return refs, nil
}
func (p *Peer) changed(name string, before, after map[string]string) {
	refs := map[string]bool{}
	for ref := range before {
		refs[ref] = true
	}
	for ref := range after {
		refs[ref] = true
	}
	names := make([]string, 0, len(refs))
	for ref := range refs {
		names = append(names, ref)
	}
	sort.Strings(names)
	changes := []RefChange{}
	for _, ref := range names {
		if before[ref] != after[ref] {
			changes = append(changes, RefChange{Ref: ref, Before: before[ref], After: after[ref]})
		}
	}
	if len(changes) > 0 {
		p.record(Event{Kind: "refs", Repository: name, Refs: changes})
	}
}

func (p *Peer) gitHTTP(out http.ResponseWriter, r *http.Request) {
	w := &statusWriter{ResponseWriter: out}
	var a authenticated
	defer func() {
		p.record(Event{Kind: "request", Origin: "https://github.com", Method: r.Method, Path: r.URL.EscapedPath(), Status: w.status, CredentialClass: a.class()})
	}()
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if len(parts) < 3 {
		p.unknown(w)
		return
	}
	name := strings.ToLower(parts[0] + "/" + strings.TrimSuffix(parts[1], ".git"))
	repo := p.repositories[name]
	if repo == nil {
		p.unknown(w)
		return
	}
	tail := strings.Join(parts[2:], "/")
	service := r.URL.Query().Get("service")
	allowed := (r.Method == "GET" && tail == "info/refs" && (service == "git-upload-pack" || service == "git-receive-pack")) || (r.Method == "POST" && (tail == "git-upload-pack" || tail == "git-receive-pack") && r.URL.RawQuery == "")
	if !allowed {
		p.unknown(w)
		return
	}
	user, password, ok := r.BasicAuth()
	if ok && user == "x-access-token" {
		if installation, ok := p.installationFor(password); ok && installation.owner == strings.SplitN(name, "/", 2)[0] {
			a = installation
		}
	}
	if r.Method == "POST" && tail == "git-receive-pack" && r.Header.Get("X-Privacy-Nonce") != "" {
		if a.app.Name == "" {
			if candidate, ok := p.authenticate(r); ok && !candidate.jwt && candidate.owner == strings.SplitN(name, "/", 2)[0] {
				a = candidate
			}
		}
		if a.app.Name != "" {
			if p.heldPack(w, r, a, name) {
				return
			}
			p.unknown(w)
			return
		}
	}
	if a.app.Name == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "Invalid username or token.", 401)
		return
	}
	if a.readOnly && (tail == "git-receive-pack" || service == "git-receive-pack") {
		http.Error(w, "Resource not accessible by integration", 403)
		return
	}
	var before map[string]string
	if r.Method == http.MethodPost && tail == "git-receive-pack" {
		repo.mu.Lock()
		defer repo.mu.Unlock()
		var err error
		before, err = p.refs(repo)
		if err != nil {
			p.internal(w, "read-refs")
			return
		}
	}
	backend := &cgi.Handler{Path: p.config.Git, Args: []string{"http-backend"}, Dir: p.config.Root, Env: append(p.gitEnvironment(), "GIT_PROJECT_ROOT="+filepath.Dir(repo.repository.BareDir), "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x-access-token"), Logger: log.New(io.Discard, "", 0), Stderr: io.Discard}
	// git http-backend must receive no Authorization value or process environment
	// inherited from the fixture's owner. Its CGI headers are a cloned request's.
	request := r.Clone(r.Context())
	request.Header.Del("Authorization")
	request.URL.Path = "/" + filepath.Base(repo.repository.BareDir) + "/" + tail
	if len(request.TransferEncoding) > 0 {
		// CGI requires a length. Spool a chunked real push to private disk,
		// rather than buffering a repository's pack in the peer's heap.
		body, err := os.CreateTemp(p.config.Root, "receive-pack-")
		if err != nil {
			p.internal(w, "spool-pack")
			return
		}
		defer os.Remove(body.Name())
		defer body.Close()
		size, err := io.Copy(body, request.Body)
		if err != nil {
			p.internal(w, "spool-pack")
			return
		}
		if _, err = body.Seek(0, 0); err != nil {
			p.internal(w, "spool-pack")
			return
		}
		request.Body = body
		request.ContentLength = size
		request.TransferEncoding = nil
	}
	backend.ServeHTTP(w, request)
	if before != nil {
		after, err := p.refs(repo)
		if err != nil {
			p.fail("read-refs")
			return
		}
		p.changed(name, before, after)
	}
}
