// Package stockgit reads a repository from a stock git server: the git cache (INFRA-4651), which
// serves each repository it holds at https://HOST[:PORT][/PATH]/<owner>/<name> over git's smart
// HTTP protocol and admits a reader that sends a GitHub token that may read the repository as HTTP
// Basic auth, user x-access-token. Legion's `workspace-init provision --virtual` and lattice's
// `vwsd checkout` both read the cache through it, so both tell the cache from the repository
// cache by one rule and send it the same credential the same way. It imports the standard
// library alone, so a module that requires it requires nothing else with it.
package stockgit

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// IsGitServer reports whether store, a store's address as vwsd's --cache-store and an issue pod's
// LEGION_REPOSITORY_CACHE_URL name it, is a git server's: a git+https URL, the one form the
// cluster's admission of a virtual pod takes for one. Every other address is none: the repository
// cache's https://HOST:PORT, and every other form, which each reader of a store refuses, an https
// URL with a path among them.
func IsGitServer(store string) bool {
	return strings.HasPrefix(store, "git+https://")
}

// RepositoryURL is the address git fetches store's repository from: store with no git+ before it.
func RepositoryURL(store string) string {
	return strings.TrimPrefix(store, "git+")
}

// Remote is one repository on a git server and what reading it takes: URL, its https address
// (RepositoryURL); Token, the GitHub token the server checks with GitHub; and CAFile, the absolute
// path of the CA bundle the server's certificate chains to, "" for the system's trust.
type Remote struct {
	URL    string
	Token  string
	CAFile string
}

// Env is env with git told, for URL alone, to send Token as HTTP Basic auth of x-access-token
// (http.<URL>.extraHeader), to follow no redirect (http.<URL>.followRedirects=false), and to trust
// CAFile (http.<URL>.sslCAInfo). Each is a GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pair numbered
// after the pairs env already counts (its GIT_CONFIG_COUNT), which keep their places, and the
// count is replaced by the new one: a caller's own pairs stay in force. So the token is in no argv
// and no configuration file. git applies an http.<url> key to a request whose URL it names,
// matched by scheme, host, port and whole path segments, so a fetch from another host or another
// repository on the same host sends neither. A redirect is refused, not followed: git resolves the
// header once, for URL, and would send it on to the host a redirect names.
func (r Remote) Env(env []string) ([]string, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	count := 0
	out := make([]string, 0, len(env)+5)
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 {
				return nil, fmt.Errorf("GIT_CONFIG_COUNT is %q, not a count of configuration pairs", value)
			}
			count = parsed
			continue
		}
		out = append(out, entry)
	}
	pairs := [][2]string{
		{"http." + r.URL + ".extraHeader", "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+r.Token))},
		{"http." + r.URL + ".followRedirects", "false"},
	}
	if r.CAFile != "" {
		pairs = append(pairs, [2]string{"http." + r.URL + ".sslCAInfo", r.CAFile})
	}
	out = append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(count+len(pairs)))
	for offset, pair := range pairs {
		index := strconv.Itoa(count + offset)
		out = append(out, "GIT_CONFIG_KEY_"+index+"="+pair[0], "GIT_CONFIG_VALUE_"+index+"="+pair[1])
	}
	return out, nil
}

// FetchArgs is git's arguments for a fetch of refspecs from URL with options: `fetch <options…>
// <URL> <refspecs…>`, URL being the one Env scopes the credential to.
func (r Remote) FetchArgs(options []string, refspecs ...string) []string {
	args := append([]string{"fetch"}, options...)
	return append(append(args, r.URL), refspecs...)
}

// Fetch runs `git -C dir` with FetchArgs, in Env of env, and fails with git's stderr when git
// fails.
func (r Remote) Fetch(ctx context.Context, dir string, env []string, options []string, refspecs ...string) error {
	withCredential, err := r.Env(env)
	if err != nil {
		return err
	}
	args := r.FetchArgs(options, refspecs...)
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = withCredential
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// check refuses a Remote Env cannot scope: a URL that is not https with a host, or that carries
// user information, which git would send in place of Token; no token; and a CA file named by a
// relative path, which each git would read from its own working directory. The refusal of a URL
// does not quote it, since its user information can be a credential.
func (r Remote) check() error {
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("the git server's address must be an https:// URL with a host and no user information")
	}
	if r.Token == "" {
		return errors.New("the git server needs a GitHub token")
	}
	if r.CAFile != "" && !filepath.IsAbs(r.CAFile) {
		return fmt.Errorf("the git server's CA file must be an absolute path (got %q)", r.CAFile)
	}
	return nil
}
